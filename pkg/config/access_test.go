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
	"testing"

	"github.com/stretchr/testify/require"
	authorizationv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apiserver/pkg/authentication/user"
	"k8s.io/apiserver/pkg/endpoints/request"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	featuregatetesting "k8s.io/component-base/featuregate/testing"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"time"

	configv1alpha1 "github.com/oam-dev/kubevela/apis/config.oam.dev/v1alpha1"
	apitypes "github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/accessrules"
	"github.com/oam-dev/kubevela/pkg/features"
	"github.com/oam-dev/kubevela/pkg/oam/renderscope"
	"github.com/oam-dev/kubevela/pkg/utils/common"
)

func TestAccessToConfig(t *testing.T) {
	sys := apitypes.DefaultKubeVelaNS
	for _, c := range []struct {
		name                  string
		verb, namespace, from string
		shared, wantReview    bool
	}{
		{"own namespace", "get", "team-a", "team-a", false, false},
		{"own namespace write", "delete", "team-a", "team-a", false, false},
		{"another tenant", "get", "team-b", "team-a", false, true},
		{"a shared system config is read from anywhere", "get", sys, "team-a", true, false},
		{"a shared system config is listed from anywhere", "list", sys, "team-a", true, false},
		{"a system config that is not shared", "get", sys, "team-a", false, true},
		{"a shared system config is not written from elsewhere", "create", sys, "team-a", true, true},
		{"a shared system config is not deleted from elsewhere", "delete", sys, "team-a", true, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			access := AccessToConfig(c.verb, c.namespace, "db", c.from, c.shared)
			require.Equal(t, c.wantReview, access.Review != nil)
			if c.wantReview {
				require.Equal(t, c.verb, access.Review.Verb)
				require.Equal(t, c.namespace, access.Review.Namespace)
				require.NotEmpty(t, access.Reason)
			}
		})
	}
}

func TestSharedSystemConfig(t *testing.T) {
	sys := apitypes.DefaultKubeVelaNS
	template := func(name string, scope configv1alpha1.ConfigTemplateScope) client.Object {
		return &configv1alpha1.ConfigTemplate{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: sys},
			Spec:       configv1alpha1.ConfigTemplateSpec{Scope: scope, Template: "template: parameter: {}"},
		}
	}
	cfg := func(name, tmpl string) client.Object {
		return &configv1alpha1.Config{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: sys},
			Spec:       configv1alpha1.ConfigSpec{TemplateRef: &configv1alpha1.ConfigTemplateReference{Name: tmpl}},
		}
	}
	legacy := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "legacy-registry", Namespace: sys,
		Labels: map[string]string{apitypes.LabelConfigCatalog: apitypes.VelaCoreConfig, apitypes.LabelConfigType: "registry"}}}
	cli := fake.NewClientBuilder().WithScheme(common.Scheme).WithObjects(
		template("registry", configv1alpha1.ConfigTemplateScopeSystem),
		template("tenant-db", configv1alpha1.ConfigTemplateScopeNamespace),
		cfg("registry", "registry"), cfg("tenant-db", "tenant-db"), legacy,
	).Build()

	for name, want := range map[string]bool{
		"registry":        true,
		"tenant-db":       false,
		"legacy-registry": true,
		"missing":         false,
	} {
		got, err := SharedSystemConfig(context.Background(), cli, name)
		require.NoError(t, err, name)
		require.Equal(t, want, got, name)
	}
}

func TestAllowConfigAccessAsksAboutWhatHoldsTheConfig(t *testing.T) {
	featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultMutableFeatureGate, features.AuthenticateApplication, true)
	asAlice := request.WithUser(context.Background(), &user.DefaultInfo{Name: "alice"})
	reviewed := func(scheme *runtime.Scheme, mapper meta.RESTMapper) authorizationv1.ResourceAttributes {
		var got authorizationv1.ResourceAttributes
		cli := fake.NewClientBuilder().WithScheme(scheme).WithRESTMapper(mapper).WithInterceptorFuncs(interceptor.Funcs{
			Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
				if sar, ok := obj.(*authorizationv1.SubjectAccessReview); ok {
					got = *sar.Spec.ResourceAttributes
					sar.Status.Allowed = true
					return nil
				}
				return c.Create(ctx, obj, opts...)
			},
		}).Build()
		require.NoError(t, AllowConfigAccess(asAlice, cli, "create", "team-b", "db", "", "team-a"))
		return got
	}

	withConfig := meta.NewDefaultRESTMapper(nil)
	withConfig.Add(configv1alpha1.ConfigGroupVersionKind, meta.RESTScopeNamespace)
	served := reviewed(common.Scheme, withConfig)
	require.Equal(t, "config.oam.dev", served.Group)
	require.Equal(t, "configs", served.Resource)

	legacy := runtime.NewScheme()
	require.NoError(t, clientgoscheme.AddToScheme(legacy))
	unserved := reviewed(legacy, meta.NewDefaultRESTMapper(nil))
	require.Equal(t, authorizationv1.ResourceAttributes{Verb: "create", Version: "v1", Resource: "secrets", Namespace: "team-b", Name: "db"}, unserved)
}

// With the gate off the controller acts as itself and the user is only the Application's own
// annotation, so a read outside its namespace is refused rather than reviewed for that name.
func TestAllowConfigAccessIgnoresTheUserWithTheGateOff(t *testing.T) {
	featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultMutableFeatureGate, features.AuthenticateApplication, false)
	asAlice := request.WithUser(context.Background(), &user.DefaultInfo{Name: "alice"})
	cli := fake.NewClientBuilder().WithScheme(common.Scheme).WithInterceptorFuncs(interceptor.Funcs{
		Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			t.Fatalf("no review is asked for with the gate off")
			return nil
		},
	}).Build()
	require.ErrorContains(t, AllowConfigAccess(asAlice, cli, "get", "team-b", "db", "", "team-a"), "feature gate is off")
}

// A namespace-sharing Config lets named namespaces read its namespace's Configs, legacy
// Secrets and Config CRs alike, with no user to ask. Sensitive templates, and Configs whose
// properties come from a Secret, are never shared, and writes never are.
func TestAllowConfigAccessThroughSharing(t *testing.T) {
	featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultMutableFeatureGate, features.AuthenticateApplication, false)
	ctx := context.Background()
	template := func(name string, sensitive bool) *configv1alpha1.ConfigTemplate {
		return &configv1alpha1.ConfigTemplate{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "vela-system"},
			Spec: configv1alpha1.ConfigTemplateSpec{Sensitive: sensitive, Scope: configv1alpha1.ConfigTemplateScopeSystem}}
	}
	cfg := func(name, tmpl string) *configv1alpha1.Config {
		return &configv1alpha1.Config{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "team-b"},
			Spec: configv1alpha1.ConfigSpec{TemplateRef: &configv1alpha1.ConfigTemplateReference{Name: tmpl},
				Properties: &runtime.RawExtension{Raw: []byte(`{}`)}}}
	}
	fromSecret := cfg("from-secret", "image-registry")
	fromSecret.Spec.Properties = nil
	fromSecret.Spec.PropertiesFrom = &configv1alpha1.PropertiesReference{SecretRef: configv1alpha1.SecretKeySelector{Name: "s"}}
	sharing := cfg("sharing", accessrules.TemplateNamespaceSharing)
	sharing.Spec.Properties = &runtime.RawExtension{Raw: []byte(`{"readableBy":{"namespaces":{"names":["team-a"]}},
		"configs":[{"namespaces":{"names":["team-a"]},"templates":["image-registry","creds","dns"]}]}`)}
	cli := fake.NewClientBuilder().WithScheme(common.Scheme).WithObjects(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "team-a"}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "team-b"}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "team-c"}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "platform-config", Labels: map[string]string{"platform": "true"}}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "locked", Annotations: map[string]string{accessrules.AnnotationIsolated: "true"}}},
		template("image-registry", false), template("creds", true), template("dns", false),
		cfg("registry", "image-registry"), cfg("token", "creds"), fromSecret, sharing,
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "legacy-dns", Namespace: "team-b",
			Labels: map[string]string{apitypes.LabelConfigCatalog: apitypes.VelaCoreConfig, apitypes.LabelConfigType: "dns"}}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "legacy-local-registry", Namespace: "team-b",
			Labels:      map[string]string{apitypes.LabelConfigCatalog: apitypes.VelaCoreConfig, apitypes.LabelConfigType: "image-registry"},
			Annotations: map[string]string{apitypes.AnnotationConfigTemplateNamespace: "team-b"}}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "typed-only", Namespace: "team-b",
			Labels: map[string]string{apitypes.LabelConfigType: "dns"}}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "legacy-sensitive-dns", Namespace: "team-b",
			Labels:      map[string]string{apitypes.LabelConfigCatalog: apitypes.VelaCoreConfig, apitypes.LabelConfigType: "dns"},
			Annotations: map[string]string{apitypes.AnnotationConfigSensitive: SensitiveAnnotationValue}}},
		inNamespace(cfg("registry", "image-registry"), "locked"),
		&configv1alpha1.ConfigTemplate{ObjectMeta: metav1.ObjectMeta{Name: "image-registry", Namespace: "team-b"}},
		&configv1alpha1.Config{ObjectMeta: metav1.ObjectMeta{Name: "local-registry", Namespace: "team-b"},
			Spec: configv1alpha1.ConfigSpec{TemplateRef: &configv1alpha1.ConfigTemplateReference{Name: "image-registry", Namespace: "team-b"},
				Properties: &runtime.RawExtension{Raw: []byte(`{}`)}}},
		inNamespace(cfg("sharing", accessrules.TemplateNamespaceSharing), "locked", `{"configs":[{"namespaces":{"names":["team-a"]},"templates":["image-registry"]}]}`),
		inNamespace(cfg("platform", accessrules.TemplateNamespaceAccess), "vela-system", `{"configs":{"rules":[{"name":"registry",
			"namespaces":{"names":["team-b"]},"readableFrom":{"matchLabels":{"platform":"true"}},"templates":["image-registry"]}]}}`),
	).Build()
	prevRules, prevGrants := accessrules.Default, renderscope.DefaultGrants
	accessrules.Default = accessrules.NewStore(func() client.Reader { return cli }, time.Second, nil)
	renderscope.DefaultGrants = renderscope.NewGrants(func() client.Reader { return cli }, time.Second)
	t.Cleanup(func() { accessrules.Default, renderscope.DefaultGrants = prevRules, prevGrants })

	require.NoError(t, AllowConfigAccess(ctx, cli, "get", "team-b", "registry", "", "team-a"))
	require.NoError(t, AllowConfigAccess(ctx, cli, "list", "team-b", "", "image-registry", "team-a"))
	require.NoError(t, AllowConfigAccess(ctx, cli, "get", "team-b", "legacy-dns", "", "team-a"), "a legacy config Secret")
	require.Error(t, AllowConfigAccess(ctx, cli, "get", "team-b", "token", "", "team-a"), "a sensitive template")
	require.Error(t, AllowConfigAccess(ctx, cli, "list", "team-b", "", "creds", "team-a"), "a sensitive template")
	require.Error(t, AllowConfigAccess(ctx, cli, "get", "team-b", "from-secret", "", "team-a"), "properties from a Secret")
	require.Error(t, AllowConfigAccess(ctx, cli, "get", "team-b", "registry", "", "team-c"), "not named")
	require.Error(t, AllowConfigAccess(ctx, cli, "get", "team-b", "missing", "", "team-a"))
	require.Error(t, AllowConfigAccess(ctx, cli, "create", "team-b", "registry", "", "team-a"), "never a write")
	require.Error(t, AllowConfigAccess(ctx, cli, "get", "team-b", "legacy-sensitive-dns", "", "team-a"), "a legacy Secret marked sensitive")
	require.Error(t, AllowConfigAccess(ctx, cli, "get", "team-b", "local-registry", "", "team-a"),
		"a rule's templates are vela-system's: a template of the same name in another namespace is not one of them")
	require.Error(t, AllowConfigAccess(ctx, cli, "get", "team-b", "legacy-local-registry", "", "team-a"),
		"a legacy config made from team-b's own image-registry template")
	require.Error(t, AllowConfigAccess(ctx, cli, "get", "team-b", "typed-only", "", "team-a"),
		"a Secret with a config type label but not the config catalog label is not a config")
	require.Error(t, AllowConfigAccess(ctx, cli, "list", "team-b", "", "team-b/image-registry", "team-a"))

	require.NoError(t, AllowConfigAccess(ctx, cli, "get", "team-b", "registry", "", "platform-config"), "an admin's namespace-access configs rule")
	require.NoError(t, AllowConfigAccess(ctx, cli, "list", "team-b", "", "image-registry", "platform-config"))
	require.Error(t, AllowConfigAccess(ctx, cli, "get", "team-b", "legacy-dns", "", "platform-config"), "the rule names image-registry only")

	err := AllowConfigAccess(ctx, cli, "get", "locked", "registry", "", "team-a")
	require.Error(t, err, "an isolated namespace shares nothing, its own sharing Config included")

	// A list shared by template holds each config to what a read of it is.
	require.Equal(t, []string{"registry"}, ReadableConfigs(ctx, cli, "team-b", "team-a",
		[]string{"registry", "from-secret", "local-registry", "legacy-local-registry", "legacy-sensitive-dns"}))
	require.Equal(t, []string{"a", "b"}, ReadableConfigs(ctx, cli, "team-a", "team-a", []string{"a", "b"}), "its own namespace")
}

// inNamespace moves cfg into namespace, with props when given.
func inNamespace(cfg *configv1alpha1.Config, namespace string, props ...string) *configv1alpha1.Config {
	cfg.Namespace = namespace
	if len(props) > 0 {
		cfg.Spec.Properties = &runtime.RawExtension{Raw: []byte(props[0])}
	}
	return cfg
}
