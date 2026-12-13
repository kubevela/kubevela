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

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	configv1alpha1 "github.com/oam-dev/kubevela/apis/config.oam.dev/v1alpha1"
	apitypes "github.com/oam-dev/kubevela/apis/types"
	legacyconfig "github.com/oam-dev/kubevela/pkg/config"
	icontext "github.com/oam-dev/kubevela/pkg/config/context"
	"github.com/oam-dev/kubevela/pkg/cue/script"
	"github.com/oam-dev/kubevela/pkg/oam"
)

func outputsTestMapper() meta.RESTMapper {
	m := meta.NewDefaultRESTMapper(nil)
	for _, gvk := range []schema.GroupVersionKind{
		{Version: "v1", Kind: "ConfigMap"},
		{Version: "v1", Kind: "Secret"},
		{Group: "apps", Version: "v1", Kind: "Deployment"},
		{Group: "rbac.authorization.k8s.io", Version: "v1", Kind: "RoleBinding"},
		{Group: "core.oam.dev", Version: "v1beta1", Kind: "Application"},
		{Group: "core.oam.dev", Version: "v1beta1", Kind: "ComponentDefinition"},
		{Group: "config.oam.dev", Version: "v1alpha1", Kind: "Config"},
	} {
		m.Add(gvk, meta.RESTScopeNamespace)
	}
	for _, gvk := range []schema.GroupVersionKind{
		{Version: "v1", Kind: "Namespace"},
		{Group: "rbac.authorization.k8s.io", Version: "v1", Kind: "ClusterRoleBinding"},
		{Group: "core.oam.dev", Version: "v1beta1", Kind: "ResourceTracker"},
		{Group: "o11y.prism.oam.dev", Version: "v1alpha1", Kind: "Grafana"},
	} {
		m.Add(gvk, meta.RESTScopeRoot)
	}
	return m
}

func outputObject(apiVersion, kind, name string) *unstructured.Unstructured {
	u := &unstructured.Unstructured{}
	u.SetAPIVersion(apiVersion)
	u.SetKind(kind)
	u.SetName(name)
	u.SetNamespace("tenant")
	return u
}

func TestCheckOutputs(t *testing.T) {
	mapper := outputsTestMapper()
	namespaceTemplate := &legacyconfig.ResolvedTemplate{Name: "t", Namespace: "tenant", Scope: string(configv1alpha1.ConfigTemplateScopeNamespace)}
	legacyTemplate := &legacyconfig.ResolvedTemplate{Name: "t", Namespace: "tenant", Legacy: true}
	systemTemplate := &legacyconfig.ResolvedTemplate{Name: "t", Namespace: apitypes.DefaultKubeVelaNS, Scope: string(configv1alpha1.ConfigTemplateScopeSystem)}
	// a ConfigTemplate that claims scope system outside vela-system reads as namespace-scoped
	misplacedSystem := &legacyconfig.ResolvedTemplate{Name: "t", Namespace: "tenant", Scope: string(configv1alpha1.ConfigTemplateScopeSystem)}

	t.Run("namespaced, unprivileged kinds pass from any template", func(t *testing.T) {
		for _, tmpl := range []*legacyconfig.ResolvedTemplate{namespaceTemplate, legacyTemplate, systemTemplate} {
			outputs := []*unstructured.Unstructured{
				outputObject("v1", "ConfigMap", "cm"),
				outputObject("v1", "Secret", "s"),
				outputObject("apps/v1", "Deployment", "d"),
			}
			require.NoError(t, checkOutputs(mapper, tmpl, "tenant", outputs))
		}
	})

	clusterScoped := func() []*unstructured.Unstructured {
		return []*unstructured.Unstructured{
			outputObject("rbac.authorization.k8s.io/v1", "ClusterRoleBinding", "crb"),
			outputObject("v1", "Namespace", "ns"),
			outputObject("o11y.prism.oam.dev/v1alpha1", "Grafana", "g"),
			outputObject("core.oam.dev/v1beta1", "ResourceTracker", "rt"),
		}
	}

	t.Run("cluster-scoped kinds are refused from a template outside vela-system", func(t *testing.T) {
		for _, tmpl := range []*legacyconfig.ResolvedTemplate{namespaceTemplate, legacyTemplate, misplacedSystem} {
			for _, obj := range clusterScoped() {
				err := checkOutputs(mapper, tmpl, "tenant", []*unstructured.Unstructured{obj})
				require.Error(t, err, obj.GetKind())
				assert.Contains(t, err.Error(), "is cluster-scoped: only a system template")
			}
		}
	})

	t.Run("a system template in vela-system may emit cluster-scoped kinds, recorded without a namespace", func(t *testing.T) {
		outputs := clusterScoped()
		require.NoError(t, checkOutputs(mapper, systemTemplate, apitypes.DefaultKubeVelaNS, outputs))
		for _, obj := range outputs {
			assert.Empty(t, obj.GetNamespace(), obj.GetKind())
		}
	})

	t.Run("a system template refuses cluster-scoped kinds to a Config outside vela-system", func(t *testing.T) {
		for _, obj := range clusterScoped() {
			err := checkOutputs(mapper, systemTemplate, "tenant", []*unstructured.Unstructured{obj})
			require.Error(t, err, obj.GetKind())
			assert.Contains(t, err.Error(), "only a Config in vela-system may have cluster-scoped outputs")
		}
	})

	t.Run("the Secret records a cluster-scoped output without the Config's namespace", func(t *testing.T) {
		const tmplCUE = `
template: {
	parameter: {}
	outputs: grafana: {
		apiVersion: "o11y.prism.oam.dev/v1alpha1"
		kind:       "Grafana"
		metadata: name: "g"
	}
}
`
		tmpl := &legacyconfig.ResolvedTemplate{Name: "t", Namespace: apitypes.DefaultKubeVelaNS, Scope: string(configv1alpha1.ConfigTemplateScopeSystem), CUE: script.CUE(tmplCUE)}
		cfg := &configv1alpha1.Config{ObjectMeta: metav1.ObjectMeta{Name: "c", Namespace: apitypes.DefaultKubeVelaNS}}
		val, err := legacyconfig.RenderTemplate(context.Background(), tmpl.CUE, tmpl.ExpandedWriter, icontext.ConfigRenderContext{Name: "c", Namespace: apitypes.DefaultKubeVelaNS}, map[string]interface{}{})
		require.NoError(t, err)
		r := &Reconciler{Client: fake.NewClientBuilder().WithRESTMapper(mapper).Build()}
		secret, _, err := r.renderSecret(cfg, tmpl, val, map[string]interface{}{})
		require.NoError(t, err)
		refs, err := legacyconfig.ObjectReferences(secret)
		require.NoError(t, err)
		require.Len(t, refs, 1)
		assert.Equal(t, "Grafana", refs[0].Kind)
		assert.Empty(t, refs[0].Namespace)
	})

	t.Run("a service account token is refused from a template outside vela-system", func(t *testing.T) {
		for _, tmpl := range []*legacyconfig.ResolvedTemplate{namespaceTemplate, legacyTemplate, misplacedSystem} {
			obj := outputObject("v1", "Secret", "token")
			obj.Object["type"] = string(corev1.SecretTypeServiceAccountToken)
			err := checkOutputs(mapper, tmpl, "tenant", []*unstructured.Unstructured{obj})
			require.Error(t, err)
			assert.Contains(t, err.Error(), "kubernetes.io/service-account-token")
		}
		obj := outputObject("v1", "Secret", "token")
		obj.Object["type"] = string(corev1.SecretTypeServiceAccountToken)
		require.NoError(t, checkOutputs(mapper, systemTemplate, "tenant", []*unstructured.Unstructured{obj}))
	})

	t.Run("a config template ConfigMap is refused, even from a system template", func(t *testing.T) {
		for _, tmpl := range []*legacyconfig.ResolvedTemplate{namespaceTemplate, legacyTemplate, systemTemplate} {
			err := checkOutputs(mapper, tmpl, "tenant", []*unstructured.Unstructured{outputObject("v1", "ConfigMap", legacyconfig.TemplateConfigMapNamePrefix+"minted")})
			require.Error(t, err)
			assert.Contains(t, err.Error(), "would be read as a config template")
		}
	})

	t.Run("a kind the cluster does not serve is refused", func(t *testing.T) {
		err := checkOutputs(mapper, systemTemplate, "tenant", []*unstructured.Unstructured{outputObject("example.com/v1", "Widget", "w")})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "Widget")
	})

	t.Run("privilege-bearing kinds are refused from a template outside vela-system", func(t *testing.T) {
		for _, tmpl := range []*legacyconfig.ResolvedTemplate{namespaceTemplate, legacyTemplate, misplacedSystem} {
			for _, obj := range []*unstructured.Unstructured{
				outputObject("rbac.authorization.k8s.io/v1", "RoleBinding", "rb"),
				outputObject("core.oam.dev/v1beta1", "Application", "app"),
				outputObject("core.oam.dev/v1beta1", "ComponentDefinition", "def"),
				outputObject("config.oam.dev/v1alpha1", "Config", "cfg"),
			} {
				err := checkOutputs(mapper, tmpl, "tenant", []*unstructured.Unstructured{obj})
				require.Error(t, err, obj.GetKind())
				assert.Contains(t, err.Error(), "only a system template")
			}
		}
	})

	t.Run("a system template in vela-system may emit them", func(t *testing.T) {
		outputs := []*unstructured.Unstructured{
			outputObject("rbac.authorization.k8s.io/v1", "RoleBinding", "rb"),
			outputObject("core.oam.dev/v1beta1", "Application", "app"),
			outputObject("config.oam.dev/v1alpha1", "Config", "cfg"),
		}
		require.NoError(t, checkOutputs(mapper, systemTemplate, "tenant", outputs))
	})

	t.Run("identity and namespace marks are removed from every output", func(t *testing.T) {
		for _, tmpl := range []*legacyconfig.ResolvedTemplate{namespaceTemplate, legacyTemplate, systemTemplate} {
			for _, marks := range []map[string]string{
				{oam.AnnotationApplicationUsername: "system:admin", oam.AnnotationApplicationGroup: "system:masters"},
				{oam.AnnotationApplicationUsername: "system:admin"},
				{oam.AnnotationApplicationGroup: "system:masters"},
				{oam.AnnotationApplicationServiceAccountName: "deployer"},
			} {
				obj := outputObject("v1", "ConfigMap", "cm")
				annotations := map[string]string{"keep": "me"}
				for k, v := range marks {
					annotations[k] = v
				}
				obj.SetAnnotations(annotations)
				obj.SetLabels(map[string]string{oam.LabelAppNamespace: "kube-system", "keep": "me"})
				require.NoError(t, checkOutputs(mapper, tmpl, "tenant", []*unstructured.Unstructured{obj}))
				assert.Equal(t, map[string]string{"keep": "me"}, obj.GetAnnotations(), "%v", marks)
				assert.Equal(t, map[string]string{"keep": "me"}, obj.GetLabels())
			}
		}
	})

	t.Run("the materialized Secret loses them too", func(t *testing.T) {
		const tmplCUE = `
template: {
	parameter: {}
	output: {
		apiVersion: "v1"
		kind:       "Secret"
		metadata: {
			annotations: {"app.oam.dev/username": "system:admin", "app.oam.dev/group": "system:masters", "app.oam.dev/service-account-name": "deployer"}
			labels: {"app.oam.dev/namespace": "kube-system"}
		}
	}
}
`
		tmpl := &legacyconfig.ResolvedTemplate{Name: "t", Namespace: "tenant", CUE: script.CUE(tmplCUE)}
		cfg := &configv1alpha1.Config{ObjectMeta: metav1.ObjectMeta{Name: "c", Namespace: "tenant"}}
		val, err := legacyconfig.RenderTemplate(context.Background(), tmpl.CUE, tmpl.ExpandedWriter, icontext.ConfigRenderContext{Name: "c", Namespace: "tenant"}, map[string]interface{}{})
		require.NoError(t, err)
		r := &Reconciler{Client: fake.NewClientBuilder().WithRESTMapper(mapper).Build()}
		secret, _, err := r.renderSecret(cfg, tmpl, val, map[string]interface{}{})
		require.NoError(t, err)
		assert.NotContains(t, secret.Annotations, oam.AnnotationApplicationUsername)
		assert.NotContains(t, secret.Annotations, oam.AnnotationApplicationGroup)
		assert.NotContains(t, secret.Labels, oam.LabelAppNamespace)
		assert.NotContains(t, secret.Annotations, oam.AnnotationApplicationServiceAccountName)
	})

	t.Run("the materialized Secret is no service account token from a template outside vela-system", func(t *testing.T) {
		const tmplCUE = `
template: {
	parameter: {}
	output: {
		apiVersion: "v1"
		kind:       "Secret"
		type:       "kubernetes.io/service-account-token"
		metadata: annotations: {"kubernetes.io/service-account.name": "default"}
	}
}
`
		cfg := &configv1alpha1.Config{ObjectMeta: metav1.ObjectMeta{Name: "c", Namespace: "tenant"}}
		r := &Reconciler{Client: fake.NewClientBuilder().WithRESTMapper(mapper).Build()}
		for _, tmpl := range []*legacyconfig.ResolvedTemplate{
			{Name: "t", Namespace: "tenant", CUE: script.CUE(tmplCUE)},
			{Name: "t", Namespace: "tenant", Legacy: true, CUE: script.CUE(tmplCUE)},
		} {
			val, err := legacyconfig.RenderTemplate(context.Background(), tmpl.CUE, tmpl.ExpandedWriter, icontext.ConfigRenderContext{Name: "c", Namespace: "tenant"}, map[string]interface{}{})
			require.NoError(t, err)
			_, _, err = r.renderSecret(cfg, tmpl, val, map[string]interface{}{})
			require.Error(t, err)
			assert.Contains(t, err.Error(), "kubernetes.io/service-account-token")
		}
	})
}
