/*
Copyright 2026 The KubeVela Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package config

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	admissionv1 "k8s.io/api/admission/v1"
	authenticationv1 "k8s.io/api/authentication/v1"
	authorizationv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	configv1alpha1 "github.com/oam-dev/kubevela/apis/config.oam.dev/v1alpha1"
	"github.com/oam-dev/kubevela/pkg/accessrules"
	"github.com/oam-dev/kubevela/pkg/oam"
)

func accessRuleConfig(namespace, template, props string) *configv1alpha1.Config {
	return &configv1alpha1.Config{
		ObjectMeta: metav1.ObjectMeta{Name: "rules", Namespace: namespace},
		Spec: configv1alpha1.ConfigSpec{
			TemplateRef: &configv1alpha1.ConfigTemplateReference{Name: template},
			Properties:  &runtime.RawExtension{Raw: []byte(props)},
		},
	}
}

// chartTemplate is the ConfigTemplate the chart ships for name.
func chartTemplate(t *testing.T, name string, scope configv1alpha1.ConfigTemplateScope) *configv1alpha1.ConfigTemplate {
	t.Helper()
	cue, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "..", "charts", "vela-core", "config-templates", name+".cue"))
	require.NoError(t, err)
	return &configv1alpha1.ConfigTemplate{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: oam.SystemDefinitionNamespace},
		Spec:       configv1alpha1.ConfigTemplateSpec{Template: string(cue), Scope: scope},
		Status:     configv1alpha1.ConfigTemplateStatus{Phase: configv1alpha1.ConfigTemplatePhaseAvailable},
	}
}

func TestHandle_AccessRules(t *testing.T) {
	const controller = "system:serviceaccount:vela-system:kubevela-vela-core"
	gvr := metav1.GroupVersionResource(configGVR)
	namespaces := []client.Object{
		chartTemplate(t, accessrules.TemplateNamespaceAccess, configv1alpha1.ConfigTemplateScopeNamespace),
		chartTemplate(t, accessrules.TemplateClusterScopedAccess, configv1alpha1.ConfigTemplateScopeNamespace),
		chartTemplate(t, accessrules.TemplateNamespaceSharing, configv1alpha1.ConfigTemplateScopeSystem),
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "team-a"}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "locked", Annotations: map[string]string{accessrules.AnnotationIsolated: "true"}}},
	}
	handle := func(allowed bool, req admission.Request) (admission.Response, []authorizationv1.ResourceAttributes) {
		var reviews []authorizationv1.ResourceAttributes
		h := newInterceptedHandler(reviewing(allowed, &reviews), namespaces...)
		h.ControllerUser = controller
		return h.Handle(context.TODO(), req), reviews
	}
	create := func(cfg *configv1alpha1.Config, user string) admission.Request {
		return createdBy(newRequest(t, admissionv1.Create, gvr, cfg), user)
	}
	sharing := `{"readableBy":{"namespaces":{"names":["team-b"]}}}`
	updateNamespace := authorizationv1.ResourceAttributes{Verb: "update", Resource: "namespaces", Name: "team-a"}

	t.Run("an admin template outside vela-system is refused", func(t *testing.T) {
		resp, _ := handle(true, create(accessRuleConfig("team-a", accessrules.TemplateClusterScopedAccess, `{}`), "alice"))
		assert.False(t, resp.Allowed)
		assert.Contains(t, resp.Result.Message, "honoured only in namespace "+oam.SystemDefinitionNamespace)
	})
	t.Run("an admin template in vela-system is checked", func(t *testing.T) {
		resp, _ := handle(true, create(accessRuleConfig("vela-system", accessrules.TemplateClusterScopedAccess,
			`{"rules":[{"name":"r","namespaces":{"names":["*"]},"read":["Namespace.v1"]}]}`), "admin"))
		assert.False(t, resp.Allowed)
		assert.Contains(t, resp.Result.Message, "matches every namespace")
	})
	t.Run("a valid admin Config is admitted", func(t *testing.T) {
		resp, reviews := handle(true, create(accessRuleConfig("vela-system", accessrules.TemplateClusterScopedAccess,
			`{"rules":[{"name":"r","namespaces":{"names":["team-*"]},"read":["Namespace.v1"]}]}`), "admin"))
		assert.True(t, resp.Allowed, resp.Result)
		assert.Empty(t, reviews, "writing Configs in vela-system is the RBAC check")
	})
	t.Run("propertiesFrom is refused", func(t *testing.T) {
		cfg := accessRuleConfig("vela-system", accessrules.TemplateNamespaceAccess, `{}`)
		cfg.Spec.Properties = nil
		cfg.Spec.PropertiesFrom = &configv1alpha1.PropertiesReference{SecretRef: configv1alpha1.SecretKeySelector{Name: "s"}}
		resp, _ := handle(true, create(cfg, "admin"))
		assert.False(t, resp.Allowed)
		assert.Contains(t, resp.Result.Message, "spec.properties")
	})
	t.Run("sharing needs update on the Namespace", func(t *testing.T) {
		resp, reviews := handle(false, create(accessRuleConfig("team-a", accessrules.TemplateNamespaceSharing, sharing), "dev"))
		assert.False(t, resp.Allowed)
		assert.Contains(t, resp.Result.Message, "dev may not update Namespace team-a")
		assert.Equal(t, []authorizationv1.ResourceAttributes{updateNamespace}, reviews)

		resp, _ = handle(true, create(accessRuleConfig("team-a", accessrules.TemplateNamespaceSharing, sharing), "ns-admin"))
		assert.True(t, resp.Allowed, resp.Result)
	})
	t.Run("sharing is checked on update too", func(t *testing.T) {
		old := accessRuleConfig("team-a", accessrules.TemplateNamespaceSharing, `{}`)
		req := newRequest(t, admissionv1.Update, gvr, accessRuleConfig("team-a", accessrules.TemplateNamespaceSharing, sharing))
		req.OldObject = newRequest(t, admissionv1.Update, gvr, old).Object
		resp, _ := handle(false, createdBy(req, "dev"))
		assert.False(t, resp.Allowed)
	})
	t.Run("an isolated namespace cannot share", func(t *testing.T) {
		resp, _ := handle(true, create(accessRuleConfig("locked", accessrules.TemplateNamespaceSharing, sharing), "ns-admin"))
		assert.False(t, resp.Allowed)
		assert.Contains(t, resp.Result.Message, accessrules.AnnotationIsolated)
	})
	t.Run("the controller writes sharing only for vela-system Applications", func(t *testing.T) {
		cfg := accessRuleConfig("team-a", accessrules.TemplateNamespaceSharing, sharing)
		cfg.Labels = map[string]string{oam.LabelAppNamespace: "team-a"}
		req := create(cfg, controller)
		req.UserInfo = authenticationv1.UserInfo{Username: controller}
		resp, _ := handle(true, req)
		assert.False(t, resp.Allowed)

		cfg.Labels = map[string]string{oam.LabelAppNamespace: "vela-system"}
		req = create(cfg, controller)
		req.UserInfo = authenticationv1.UserInfo{Username: controller}
		resp, _ = handle(false, req)
		assert.True(t, resp.Allowed, resp.Result)
	})
	t.Run("a same-named template in another namespace is not an access rule", func(t *testing.T) {
		cfg := accessRuleConfig("team-a", accessrules.TemplateClusterScopedAccess, `{"anything":true}`)
		cfg.Spec.TemplateRef.Namespace = "team-a"
		resp, _ := handle(true, create(cfg, "alice"))
		assert.True(t, resp.Allowed, resp.Result)
	})
	t.Run("an unknown field is refused", func(t *testing.T) {
		resp, _ := handle(true, create(accessRuleConfig("vela-system", accessrules.TemplateNamespaceAccess,
			`{"rules":[{"name":"r","namespaces":{"names":["team-a"]},"readbleFrom":{"namespaces":{"names":["team-b"]}}}]}`), "admin"))
		assert.False(t, resp.Allowed)
		assert.Contains(t, resp.Result.Message, "unknown field")
	})
	t.Run("an update that breaks an admin Config is refused", func(t *testing.T) {
		old := accessRuleConfig("vela-system", accessrules.TemplateClusterScopedAccess,
			`{"rules":[{"name":"r","namespaces":{"names":["team-*"]},"read":["Namespace.v1"]}]}`)
		broken := accessRuleConfig("vela-system", accessrules.TemplateClusterScopedAccess,
			`{"rules":[{"name":"r","namespaces":{"names":["*"]},"read":["Namespace.v1"]}]}`)
		resp, _ := handle(true, createdBy(newUpdateRequest(t, gvr, old, broken), "admin"))
		assert.False(t, resp.Allowed)
		assert.Contains(t, resp.Result.Message, "matches every namespace")
	})
	t.Run("a namespace administrator may update sharing", func(t *testing.T) {
		old := accessRuleConfig("team-a", accessrules.TemplateNamespaceSharing, `{}`)
		resp, reviews := handle(true, createdBy(newUpdateRequest(t, gvr, old,
			accessRuleConfig("team-a", accessrules.TemplateNamespaceSharing, sharing)), "ns-admin"))
		assert.True(t, resp.Allowed, resp.Result)
		assert.Equal(t, []authorizationv1.ResourceAttributes{updateNamespace}, reviews)
	})
	t.Run("an error reading the Namespace or asking the API server is a 500, not an admission", func(t *testing.T) {
		failing := func(onGet, onCreate bool) *ValidatingHandler {
			h := newInterceptedHandler(interceptor.Funcs{
				Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
					if _, ok := obj.(*corev1.Namespace); ok && onGet {
						return errors.New("boom")
					}
					return c.Get(ctx, key, obj, opts...)
				},
				Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
					if _, ok := obj.(*authorizationv1.SubjectAccessReview); ok && onCreate {
						return errors.New("boom")
					}
					return c.Create(ctx, obj, opts...)
				},
			}, namespaces...)
			h.ControllerUser = controller
			return h
		}
		for name, h := range map[string]*ValidatingHandler{"namespace": failing(true, false), "review": failing(false, true)} {
			resp := h.Handle(context.TODO(), create(accessRuleConfig("team-a", accessrules.TemplateNamespaceSharing, sharing), "ns-admin"))
			assert.False(t, resp.Allowed, name)
			assert.Equal(t, int32(http.StatusInternalServerError), resp.Result.Code, name)
		}
	})
	t.Run("the documented examples are admitted", func(t *testing.T) {
		for template, props := range map[string]string{
			accessrules.TemplateNamespaceAccess: `{
				"rules":[
					{"name":"monitoring-reads-tenants","namespaces":{"matchLabels":{"platform.example.com/tenant":"true"}},
					 "readableFrom":{"namespaces":{"names":["monitoring"]},"except":["ConfigMap.v1"]}},
					{"name":"ops-deploys-into-shop","namespaces":{"names":["shop-*"]},
					 "writableFrom":{"namespaces":{"names":["platform-ops"]},"except":["RoleBinding.v1.rbac.authorization.k8s.io"]},
					 "expires":"2027-03-01"}],
				"sharing":{"enabled":true,"within":{"matchLabels":{"platform.example.com/tenant":"true"}}},
				"configs":{"rules":[{"name":"registry-for-everyone","namespaces":{"matchLabels":{"platform.example.com/tenant":"true"}},
					"readableFrom":{"names":["platform-config"]},"templates":["image-registry"]}],"sharing":{"enabled":true}}}`,
			accessrules.TemplateClusterScopedAccess: `{"rules":[{"name":"crossplane-tenants",
				"namespaces":{"matchLabels":{"platform.example.com/crossplane":"true"},"names":["team-*"]},
				"write":["ClusterRole.v1.rbac.authorization.k8s.io","*.aws.upbound.io"],
				"read":["Namespace.v1","StorageClass.v1.storage.k8s.io"],
				"refObjects":["CustomResourceDefinition.v1.apiextensions.k8s.io"],"report":true}]}`,
		} {
			resp, _ := handle(true, create(accessRuleConfig("vela-system", template, props), "admin"))
			assert.True(t, resp.Allowed, "%s: %v", template, resp.Result)
		}
		resp, _ := handle(true, create(accessRuleConfig("team-a", accessrules.TemplateNamespaceSharing, `{
			"readableBy":{"namespaces":{"names":["team-b","team-c"]},"except":["ConfigMap.v1"]},
			"writableBy":{"namespaces":{"names":["team-a-preview"]},"except":["Role.v1.rbac.authorization.k8s.io"]},
			"configs":[{"namespaces":{"names":["team-b"]},"templates":["image-registry"]},
			           {"namespaces":{"names":["team-*"]},"configs":["shared-dns"]}]}`), "ns-admin"))
		assert.True(t, resp.Allowed, "%v", resp.Result)
	})
}
