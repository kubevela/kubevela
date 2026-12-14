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
	"testing"

	cuev1alpha1 "github.com/kubevela/pkg/apis/cue/v1alpha1"
	cuexruntime "github.com/kubevela/pkg/cue/cuex/runtime"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	featuregatetesting "k8s.io/component-base/featuregate/testing"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	velacuex "github.com/oam-dev/kubevela/pkg/cue/cuex"
	"github.com/oam-dev/kubevela/pkg/features"
	"github.com/oam-dev/kubevela/pkg/oam"
)

func TestRenderApplicationPolicyAppliesItsOutput(t *testing.T) {
	app := &v1beta1.Application{
		ObjectMeta: metav1.ObjectMeta{Name: "shop", Namespace: "team-a", Labels: map[string]string{"team": "payments"}},
		Spec:       v1beta1.ApplicationSpec{Components: []common.ApplicationComponent{{Name: "web", Type: "webservice"}}},
	}
	def := &v1beta1.PolicyDefinition{
		ObjectMeta: metav1.ObjectMeta{Name: "tagger"},
		Spec: v1beta1.PolicyDefinitionSpec{Scope: v1beta1.ApplicationScope, Schematic: &common.Schematic{CUE: &common.CUE{Template: `
parameter: owner: string
output: {
	labels: "platform.io/owner": parameter.owner
	components: [for c in context.appComponents {c & {properties: owner: parameter.owner}}]
}
`}}},
	}
	out, result, err := RenderApplicationPolicy(context.Background(), nil, ApplicationPolicyRender{
		App:        app,
		Policy:     v1beta1.AppPolicy{Name: "tag", Type: "tagger", Properties: &runtime.RawExtension{Raw: []byte(`{"owner":"payments"}`)}},
		Definition: def,
	})
	require.NoError(t, err)
	require.True(t, result.Enabled)
	require.Equal(t, map[string]string{"team": "payments", "platform.io/owner": "payments"}, out.Labels, "labels merge")
	require.JSONEq(t, `{"owner":"payments"}`, string(out.Spec.Components[0].Properties.Raw), "components are replaced")
	require.Nil(t, app.Spec.Components[0].Properties, "the Application given is left as it was")
}

func TestRenderApplicationPolicyLeavesExpressionsLiteralWhenDisabled(t *testing.T) {
	featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultFeatureGate, features.EnableCelExpressions, false)

	app := &v1beta1.Application{
		ObjectMeta: metav1.ObjectMeta{Name: "shop", Namespace: "team-a"},
	}
	def := &v1beta1.PolicyDefinition{
		ObjectMeta: metav1.ObjectMeta{Name: "annotator"},
		Spec: v1beta1.PolicyDefinitionSpec{Scope: v1beta1.ApplicationScope, Schematic: &common.Schematic{CUE: &common.CUE{Template: `
parameter: value: string
output: annotations: "example.com/runtime-name": parameter.value
`}}},
	}

	out, _, err := RenderApplicationPolicy(context.Background(), nil, ApplicationPolicyRender{
		App:        app,
		Policy:     v1beta1.AppPolicy{Name: "runtime-name", Type: "annotator", Properties: &runtime.RawExtension{Raw: []byte(`{"value":"$(POD_NAME)"}`)}},
		Definition: def,
	})
	require.NoError(t, err)
	require.Equal(t, "$(POD_NAME)", out.Annotations["example.com/runtime-name"])
}

func TestRenderApplicationPolicyLeavesExpressionsLiteralWithoutOptIn(t *testing.T) {
	featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultFeatureGate, features.EnableCelExpressions, true)
	featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultFeatureGate, features.RequireCelExpressionOptIn, true)

	app := &v1beta1.Application{
		ObjectMeta: metav1.ObjectMeta{Name: "shop", Namespace: "team-a"},
	}
	def := &v1beta1.PolicyDefinition{
		ObjectMeta: metav1.ObjectMeta{Name: "annotator"},
		Spec: v1beta1.PolicyDefinitionSpec{Scope: v1beta1.ApplicationScope, Schematic: &common.Schematic{CUE: &common.CUE{Template: `
parameter: value: string
output: annotations: "example.com/app-name": parameter.value
`}}},
	}

	out, _, err := RenderApplicationPolicy(context.Background(), nil, ApplicationPolicyRender{
		App:        app,
		Policy:     v1beta1.AppPolicy{Name: "app-name", Type: "annotator", Properties: &runtime.RawExtension{Raw: []byte(`{"value":"$(context.appName)"}`)}},
		Definition: def,
	})
	require.NoError(t, err)
	require.Equal(t, "$(context.appName)", out.Annotations["example.com/app-name"])
}

func TestRenderApplicationPolicyEvaluatesExpressionsWhenEnabled(t *testing.T) {
	featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultFeatureGate, features.EnableCelExpressions, true)
	featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultFeatureGate, features.RequireCelExpressionOptIn, true)

	app := &v1beta1.Application{
		ObjectMeta: metav1.ObjectMeta{
			Name:        "shop",
			Namespace:   "team-a",
			Annotations: map[string]string{oam.AnnotationCelExpressions: "true"},
		},
	}
	def := &v1beta1.PolicyDefinition{
		ObjectMeta: metav1.ObjectMeta{Name: "annotator"},
		Spec: v1beta1.PolicyDefinitionSpec{Scope: v1beta1.ApplicationScope, Schematic: &common.Schematic{CUE: &common.CUE{Template: `
parameter: value: string
output: annotations: "example.com/app-name": parameter.value
`}}},
	}

	out, _, err := RenderApplicationPolicy(context.Background(), nil, ApplicationPolicyRender{
		App:        app,
		Policy:     v1beta1.AppPolicy{Name: "app-name", Type: "annotator", Properties: &runtime.RawExtension{Raw: []byte(`{"value":"$(context.appName)"}`)}},
		Definition: def,
	})
	require.NoError(t, err)
	require.Equal(t, "shop", out.Annotations["example.com/app-name"])
}

func TestRenderApplicationPolicyRecordsItsProvenance(t *testing.T) {
	def := &v1beta1.PolicyDefinition{
		ObjectMeta: metav1.ObjectMeta{Name: "noop"},
		Spec: v1beta1.PolicyDefinitionSpec{Scope: v1beta1.ApplicationScope, Schematic: &common.Schematic{CUE: &common.CUE{Template: `
parameter: {}
output: {}
`}}},
	}
	version := &v1beta1.PolicyVersionMetadata{DefinitionRevisionName: "noop-v3", Revision: 3, RevisionHash: "abc123"}
	_, result, err := RenderApplicationPolicy(context.Background(), nil, ApplicationPolicyRender{
		App:        &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "shop", Namespace: "team-a"}},
		Policy:     v1beta1.AppPolicy{Name: "n", Type: "noop"},
		Definition: def,
		Version:    version,
	})
	require.NoError(t, err)
	require.Equal(t, "noop-v3", result.DefinitionRevisionName)
	require.Equal(t, int64(3), result.Revision)
	require.Equal(t, "abc123", result.RevisionHash)
	require.Same(t, def, result.PolicyDefinitionUsed)
}

func TestRenderApplicationPolicyRequiresADefinition(t *testing.T) {
	_, _, err := RenderApplicationPolicy(context.Background(), nil, ApplicationPolicyRender{
		App:    &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "shop", Namespace: "team-a"}},
		Policy: v1beta1.AppPolicy{Name: "n", Type: "noop"},
	})
	require.EqualError(t, err, "policy definition is required")
}

func TestRenderApplicationPolicyRequiresAnApplication(t *testing.T) {
	_, _, err := RenderApplicationPolicy(context.Background(), nil, ApplicationPolicyRender{
		Policy:     v1beta1.AppPolicy{Name: "n", Type: "noop"},
		Definition: &v1beta1.PolicyDefinition{},
	})
	require.EqualError(t, err, "application is required")
}

// An Application-scoped policy in vela-system renders with the Packages in
// vela-system, as it did in 1.11. One installed in the Application's own
// namespace does not get them, and its render says why.
func TestRenderApplicationPolicyWithSystemPackage(t *testing.T) {
	ext, err := cuexruntime.NewExternalPackage(&cuev1alpha1.Package{
		ObjectMeta: metav1.ObjectMeta{Name: "strutil", Namespace: "vela-system"},
		Spec: cuev1alpha1.PackageSpec{Path: "kit/strutil", Templates: map[string]string{
			"main.cue": "package strutil\n#Greet: {in: string, out: \"hello \" + in}\n"}},
	})
	require.NoError(t, err)
	const id = "external://vela-system/strutil"
	velacuex.WorkloadCompiler.Get().Externals.Set(id, ext)
	velacuex.PlatformPolicyCompiler.Get().Externals.Set(id, ext)
	t.Cleanup(func() {
		velacuex.WorkloadCompiler.Get().Externals.Del(id)
		velacuex.PlatformPolicyCompiler.Get().Externals.Del(id)
	})

	app := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "shop", Namespace: "team-a"}}
	def := func(ns string) *v1beta1.PolicyDefinition {
		return &v1beta1.PolicyDefinition{
			ObjectMeta: metav1.ObjectMeta{Name: "greet", Namespace: ns},
			Spec: v1beta1.PolicyDefinitionSpec{Scope: v1beta1.ApplicationScope, Schematic: &common.Schematic{CUE: &common.CUE{Template: `
import "kit/strutil"
parameter: {}
_g: strutil.#Greet & {in: context.appName}
output: labels: greeting: _g.out
`}}},
		}
	}
	render := func(ns string) (*v1beta1.Application, error) {
		out, _, err := RenderApplicationPolicy(context.Background(), nil, ApplicationPolicyRender{
			App: app, Policy: v1beta1.AppPolicy{Name: "greet", Type: "greet"}, Definition: def(ns),
		})
		return out, err
	}
	out, err := render("vela-system")
	require.NoError(t, err)
	require.Equal(t, "hello shop", out.Labels["greeting"])

	_, err = render("team-a")
	require.ErrorContains(t, err, `import "kit/strutil" is Package vela-system/strutil`)
	require.NotContains(t, err.Error(), "builtin package")
}
