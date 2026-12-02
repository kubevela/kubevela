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

package application

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/oam"
	common2 "github.com/oam-dev/kubevela/pkg/utils/common"
)

// A definition an addon added is its own until the addon's workflow succeeds.
func TestAPendingDefinitionIsOnlyForItsAddon(t *testing.T) {
	pending := &v1beta1.TraitDefinition{ObjectMeta: metav1.ObjectMeta{
		Name: "gateway-route", Namespace: oam.SystemDefinitionNamespace,
		Labels: map[string]string{oam.LabelAddonPending: "addon-envoy-gateway"},
	}}
	available := &v1beta1.TraitDefinition{ObjectMeta: metav1.ObjectMeta{Name: "scaler", Namespace: oam.SystemDefinitionNamespace}}
	h := &ValidatingHandler{Client: fake.NewClientBuilder().WithScheme(common2.Scheme).WithObjects(pending, available).Build()}
	app := func(name, namespace string, traits ...string) *v1beta1.Application {
		a := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace}}
		c := common.ApplicationComponent{Name: "web", Type: "webservice"}
		for _, t := range traits {
			c.Traits = append(c.Traits, common.ApplicationTrait{Type: t})
		}
		a.Spec.Components = []common.ApplicationComponent{c}
		return a
	}

	errs := h.ValidatePendingDefinitions(context.Background(), app("shop", "team-a", "scaler", "gateway-route"))
	require.Len(t, errs, 1)
	require.Equal(t, "spec.components[0].traits[1].type", errs[0].Field)
	require.Equal(t, "trait gateway-route comes with addon envoy-gateway, which is still being enabled; it can be used once the addon's workflow succeeds", errs[0].Detail)

	require.Empty(t, h.ValidatePendingDefinitions(context.Background(), app("addon-envoy-gateway", oam.SystemDefinitionNamespace, "gateway-route")))
	require.Len(t, h.ValidatePendingDefinitions(context.Background(), app("addon-envoy-gateway", "team-a", "gateway-route")), 1,
		"an addon's Application lives in the system namespace")
	require.Empty(t, h.ValidatePendingDefinitions(context.Background(), app("shop", "team-a", "missing")),
		"a missing definition is reported elsewhere")
}

// A definition an addon upgrade left out while Applications used it keeps
// working for them; anyone else starts using it only by opting in.
func TestADeprecatedDefinitionTakesAnOptInForNewUses(t *testing.T) {
	deprecated := &v1beta1.ComponentDefinition{ObjectMeta: metav1.ObjectMeta{
		Name: "xbucket-v1", Namespace: oam.SystemDefinitionNamespace,
		Labels:      map[string]string{"custom.definition.oam.dev/deprecated": "true"},
		Annotations: map[string]string{oam.AnnotationDefinitionDeprecatedBy: "crossplane@2.0.0"},
	}}
	h := &ValidatingHandler{Client: fake.NewClientBuilder().WithScheme(common2.Scheme).WithObjects(deprecated).Build()}
	app := func(annotations map[string]string, types ...string) *v1beta1.Application {
		a := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "shop", Namespace: "team-a", Annotations: annotations}}
		for i, typ := range types {
			a.Spec.Components = append(a.Spec.Components, common.ApplicationComponent{Name: fmt.Sprint("c", i), Type: typ})
		}
		return a
	}

	errs, warnings := h.ValidateDeprecatedDefinitions(context.Background(), app(nil, "xbucket-v1"), nil)
	require.Len(t, errs, 1)
	require.Equal(t, "spec.components[0].type", errs[0].Field)
	require.Equal(t, "component type xbucket-v1 is deprecated: crossplane@2.0.0, as it is enabled now, no longer installs it; to use it anyway, list it in the app.oam.dev/allow-deprecated annotation", errs[0].Detail)
	require.Empty(t, warnings)

	errs, warnings = h.ValidateDeprecatedDefinitions(context.Background(),
		app(map[string]string{oam.AnnotationAllowDeprecated: "other, xbucket-v1"}, "xbucket-v1"), nil)
	require.Empty(t, errs)
	require.Equal(t, []string{"spec.components[0].type: component type xbucket-v1 is deprecated: crossplane@2.0.0, as it is enabled now, no longer installs it"}, warnings)

	errs, warnings = h.ValidateDeprecatedDefinitions(context.Background(), app(nil, "xbucket-v1"), app(nil, "xbucket-v1"))
	require.Empty(t, errs, "an Application already using it keeps it")
	require.Len(t, warnings, 1)
}

// A definition marked deprecated by hand takes the same opt-in; one that
// also permits deprecated usage, or carries only the older label, only
// warns; a retired one refuses every new use and keeps an existing one
// admitted.
func TestDefinitionLifecycleMarks(t *testing.T) {
	def := func(name string, labels map[string]string) *v1beta1.TraitDefinition {
		return &v1beta1.TraitDefinition{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: oam.SystemDefinitionNamespace, Labels: labels}}
	}
	h := &ValidatingHandler{Client: fake.NewClientBuilder().WithScheme(common2.Scheme).WithObjects(
		def("pvc", map[string]string{oam.LabelDefinitionDeprecated: "true"}),
		def("configmap", map[string]string{oam.LabelDefinitionDeprecatedCustom: "true"}),
		def("ingress", map[string]string{oam.LabelDefinitionDeprecated: "true", oam.LabelDefinitionPermitDeprecatedUsage: "true"}),
		def("old-route", map[string]string{oam.LabelDefinitionRetired: "true"}),
	).Build()}
	app := func(annotations map[string]string, traits ...string) *v1beta1.Application {
		c := common.ApplicationComponent{Name: "web", Type: "webservice"}
		for _, tr := range traits {
			c.Traits = append(c.Traits, common.ApplicationTrait{Type: tr})
		}
		return &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "shop", Namespace: "team-a", Annotations: annotations},
			Spec: v1beta1.ApplicationSpec{Components: []common.ApplicationComponent{c}}}
	}
	details := func(errs field.ErrorList) []string {
		var out []string
		for _, e := range errs {
			out = append(out, e.Field+": "+e.Detail)
		}
		return out
	}

	errs, warnings := h.ValidateDeprecatedDefinitions(context.Background(), app(nil, "pvc", "configmap", "ingress", "old-route"), nil)
	require.ElementsMatch(t, []string{
		"spec.components[0].traits[0].type: trait pvc is deprecated; to use it anyway, list it in the app.oam.dev/allow-deprecated annotation",
		"spec.components[0].traits[3].type: trait old-route is retired and cannot be used",
	}, details(errs))
	require.Equal(t, []string{
		"spec.components[0].traits[1].type: trait configmap is deprecated",
		"spec.components[0].traits[2].type: trait ingress is deprecated",
	}, warnings, "the older label only warns, as it always did")

	errs, _ = h.ValidateDeprecatedDefinitions(context.Background(), app(map[string]string{oam.AnnotationAllowDeprecated: "old-route"}, "old-route"), nil)
	require.Len(t, errs, 1, "no opt-in for a retired definition")

	errs, warnings = h.ValidateDeprecatedDefinitions(context.Background(), app(nil, "old-route"), app(nil, "old-route"))
	require.Empty(t, errs, "an existing use is admitted, so the Application can still be edited")
	require.Equal(t, []string{"spec.components[0].traits[0].type: trait old-route is retired: the Application does not reconcile while it uses it"}, warnings)
}

// A type an override policy sets takes the same lifecycle checks as one
// written on a component, at the policy's path.
func TestDefinitionLifecycleMarksInOverridePolicies(t *testing.T) {
	h := &ValidatingHandler{Client: fake.NewClientBuilder().WithScheme(common2.Scheme).WithObjects(
		&v1beta1.TraitDefinition{ObjectMeta: metav1.ObjectMeta{Name: "kit-retire", Namespace: oam.SystemDefinitionNamespace,
			Labels: map[string]string{oam.LabelDefinitionRetired: "true"}}},
	).Build()}
	app := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "shop", Namespace: "team-a"}, Spec: v1beta1.ApplicationSpec{
		Components: []common.ApplicationComponent{{Name: "web", Type: "webservice"}},
		Policies: []v1beta1.AppPolicy{{Name: "o", Type: "override", Properties: &runtime.RawExtension{
			Raw: []byte(`{"components":[{"name":"web","traits":[{"type":"kit-retire"}]}]}`)}}},
	}}
	errs, _ := h.ValidateDeprecatedDefinitions(context.Background(), app, nil)
	require.Len(t, errs, 1)
	require.Equal(t, "spec.policies[0].properties.components[0].traits[0].type", errs[0].Field)
	require.Contains(t, errs[0].Detail, "trait kit-retire is retired")

	errs, warnings := h.ValidateDeprecatedDefinitions(context.Background(), app, app)
	require.Empty(t, errs)
	require.Len(t, warnings, 1)
}
