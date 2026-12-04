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

package utils

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	wfv1alpha1 "github.com/kubevela/pkg/apis/oam/v1alpha1"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	featuregatetesting "k8s.io/component-base/featuregate/testing"

	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1alpha1"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/appfile"
	"github.com/oam-dev/kubevela/pkg/features"
	"github.com/oam-dev/kubevela/pkg/policy/ctxschema"
	"github.com/oam-dev/kubevela/pkg/utils/subproc"
)

func costApp(n int, props string) *v1beta1.Application {
	app := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "a", Namespace: "ns"}}
	for i := 0; i < n; i++ {
		c := common.ApplicationComponent{Name: fmt.Sprintf("c%d", i), Type: "webservice"}
		if props != "" {
			c.Properties = &runtime.RawExtension{Raw: []byte(props)}
		}
		app.Spec.Components = append(app.Spec.Components, c)
	}
	return app
}

// Every component's render context carries the Application's components and
// metadata, so what rendering costs grows with the number of components times
// their size, not with the parameters alone.
func TestApplicationRenderCost(t *testing.T) {
	t.Run("one component costs its parameters, as before", func(t *testing.T) {
		app := costApp(1, `{"image":"nginx","cmd":["`+strings.Repeat("x", 1000)+`"]}`)
		app.Annotations = map[string]string{"note": strings.Repeat("y", 10000)}
		require.Equal(t, ApplicationEvalInputSize(app), ApplicationRenderCost(app))
	})
	t.Run("a hand-written Application stays far under the threshold", func(t *testing.T) {
		app := costApp(5, `{"image":"registry.example.com/team/service:1.2.3","ports":[{"port":8080,"expose":true}],"env":[{"name":"A","value":"b"}]}`)
		require.Less(t, ApplicationRenderCost(app), DefaultApplicationEvalThreshold/8)
	})
	t.Run("more components cost more than their parameters", func(t *testing.T) {
		app := costApp(1000, `{"image":"nginx"}`)
		require.Less(t, ApplicationEvalInputSize(app), DefaultApplicationEvalThreshold)
		require.Greater(t, ApplicationRenderCost(app), DefaultApplicationEvalThreshold)
		bare := costApp(1000, "")
		require.Zero(t, ApplicationEvalInputSize(bare))
		require.Greater(t, ApplicationRenderCost(bare), DefaultApplicationEvalThreshold)
	})
	t.Run("one component's traits each carry the context", func(t *testing.T) {
		// 2000 traits without properties render in O(traits^2): about 34s
		// in-process.
		app := costApp(1, "")
		for i := 0; i < 2000; i++ {
			app.Spec.Components[0].Traits = append(app.Spec.Components[0].Traits, common.ApplicationTrait{Type: "labels"})
		}
		require.Zero(t, ApplicationEvalInputSize(app))
		require.Greater(t, ApplicationRenderCost(app), DefaultApplicationEvalThreshold)
	})
	t.Run("one trait adds a context share", func(t *testing.T) {
		app := costApp(1, `{"image":"nginx"}`)
		app.Annotations = map[string]string{"note": strings.Repeat("y", 10000)}
		app.Spec.Components[0].Traits = []common.ApplicationTrait{{Type: "labels"}}
		require.Greater(t, ApplicationRenderCost(app), ApplicationEvalInputSize(app)+10000/contextBytesPerParameterByte-1)
	})
	t.Run("metadata counts once there are several components", func(t *testing.T) {
		app := costApp(2, `{"image":"nginx"}`)
		plain := ApplicationRenderCost(app)
		app.Annotations = map[string]string{"note": strings.Repeat("y", 100000)}
		require.Greater(t, ApplicationRenderCost(app), plain+100000/contextBytesPerParameterByte-1)
	})
}

// appfileOf is the Appfile admission would parse app into, each component of
// the given category, or ref-objects.
func appfileOf(app *v1beta1.Application, kind func(i int) (types.CapabilityCategory, string)) *appfile.Appfile {
	af := &appfile.Appfile{Name: app.Name, Namespace: app.Namespace}
	for i, c := range app.Spec.Components {
		category, typ := kind(i)
		af.ParsedComponents = append(af.ParsedComponents, &appfile.Component{Name: c.Name, Type: typ,
			CapabilityCategory: category, FullTemplate: &appfile.Template{TemplateStr: okComponent}})
	}
	return af
}

// Only components the in-process render renders take from the render budget:
// a Terraform or ref-objects component costs it nothing.
func TestApplicationRenderCostForCountsRenderedComponentsOnly(t *testing.T) {
	big := `{"objects":[{"x":"` + strings.Repeat("y", 100<<10) + `"}]}`
	app := costApp(2, `{"image":"nginx"}`)
	app.Spec.Components[1].Properties = &runtime.RawExtension{Raw: []byte(big)}
	af := appfileOf(app, func(i int) (types.CapabilityCategory, string) {
		if i == 1 {
			return types.CUECategory, v1alpha1.RefObjectsComponentType
		}
		return types.CUECategory, "webservice"
	})
	require.Greater(t, ApplicationRenderCost(app), DefaultApplicationEvalThreshold)
	cost := ApplicationRenderCostFor(app, af)
	require.Less(t, cost, DefaultApplicationEvalThreshold, "the ref-objects component's properties were counted")
	require.Greater(t, cost, 0)

	terraform := appfileOf(app, func(int) (types.CapabilityCategory, string) { return types.TerraformCategory, "tf" })
	require.Zero(t, ApplicationRenderCostFor(app, terraform))
}

// An Application with nothing to render in-process is never held up, or
// refused, by a full render budget.
func TestAcquireApplicationRenderSkipsWhatDoesNotRender(t *testing.T) {
	restore := SetApplicationRenderWaitForTest(100 * time.Millisecond)
	t.Cleanup(restore)
	SetApplicationRenderBudget(DefaultApplicationRenderBudget)
	release := fillRenderBudget(t)
	defer release()
	app := costApp(3, `{"objects":[]}`)
	refObjects := appfileOf(app, func(int) (types.CapabilityCategory, string) {
		return types.CUECategory, v1alpha1.RefObjectsComponentType
	})
	r, err := AcquireApplicationRender(context.Background(), app, refObjects)
	require.NoError(t, err, "a ref-objects Application waited for the render budget")
	r()
	cue := appfileOf(app, func(int) (types.CapabilityCategory, string) { return types.CUECategory, "webservice" })
	_, err = AcquireApplicationRender(context.Background(), app, cue)
	require.ErrorIs(t, err, ErrApplicationRenderBusy)
}

// guardEveryApplication sends every Application with parameters to the child
// until the test ends.
func guardEveryApplication(t *testing.T) {
	t.Helper()
	enableGuard(t)
	prev := ApplicationEvalThreshold()
	SetApplicationEvalThreshold(0)
	t.Cleanup(func() { SetApplicationEvalThreshold(prev) })
}

// The update memo reuses the child's answer only for the very payload it
// answered: metadata the stored Application carries goes into every render,
// so an update whose spec is unchanged but whose labels or annotations differ
// is measured on its own.
func TestApplicationGuardMemoIsKeyedOnThePayload(t *testing.T) {
	guardEveryApplication(t)
	app := costApp(1, `{"image":"nginx"}`)
	// Over budget, so nothing is remembered across calls but the memo.
	build := func(annotations map[string]string) *appfile.Appfile {
		af := appfileOf(app, func(int) (types.CapabilityCategory, string) { return types.CUECategory, "webservice" })
		af.ParsedComponents[0].FullTemplate.TemplateStr = doublingString
		af.AppAnnotations = annotations
		return af
	}
	ctx := WithApplicationGuardMemo(context.Background())
	var budget *ApplicationBudgetError
	before := subproc.Spawns()
	require.ErrorAs(t, GuardApplication(ctx, app, build(nil)), &budget)
	require.Equal(t, before+1, subproc.Spawns())
	require.ErrorAs(t, GuardApplication(ctx, app, build(nil)), &budget)
	require.Equal(t, before+1, subproc.Spawns(), "the same payload again asked the child")
	require.ErrorAs(t, GuardApplication(ctx, app, build(map[string]string{"note": "more"})), &budget)
	require.Equal(t, before+2, subproc.Spawns(), "other metadata reused the memo")
}

// gatedDoubling is a component template that doubles a string only when gate
// holds: cheap unless whatever gate reads is "a".
func gatedDoubling(gate string) string {
	return "parameter: {mode: \"a\" | \"b\", x?: int}\noutput: {apiVersion: \"v1\", kind: \"ConfigMap\"}\nif " + gate + " == \"a\" {\n" + doublingString + "}\n"
}

// gatedAppfile is an Appfile of app's one component, rendering template, with
// one trait.
func gatedAppfile(app *v1beta1.Application, template string) *appfile.Appfile {
	af := appfileOf(app, func(int) (types.CapabilityCategory, string) { return types.CUECategory, "webservice" })
	wl := af.ParsedComponents[0]
	wl.FullTemplate.TemplateStr = template
	wl.Params = map[string]interface{}{"x": 1}
	wl.Traits = []*appfile.Trait{{Name: "labels", CapabilityCategory: types.CUECategory, Template: "patch: {}\nparameter: {}\n"}}
	return af
}

// A workflow step input supplies a parameter the properties leave out, and
// admission renders the component with a default for it, the enum's first
// value. So must the child, or work gated on it is never measured.
func TestGuardApplicationRendersWithSuppliedParameterDefaults(t *testing.T) {
	guardEveryApplication(t)
	app := costApp(1, `{"x":1}`)
	af := gatedAppfile(app, gatedDoubling("parameter.mode"))
	require.NoError(t, GuardApplication(context.Background(), app, af), "without a supplied key the gate is shut")
	af.WorkflowSteps = []wfv1alpha1.WorkflowStep{{WorkflowStepBase: wfv1alpha1.WorkflowStepBase{
		Name: "deploy", Type: "deploy", Inputs: wfv1alpha1.StepInputs{{From: "mode", ParameterKey: "mode"}}}}}
	var budget *ApplicationBudgetError
	require.ErrorAs(t, GuardApplication(context.Background(), app, af), &budget)
}

// Admission renders every component and its traits again against the policy
// context view; so does the child.
func TestGuardApplicationRendersAgainstThePolicyContext(t *testing.T) {
	guardEveryApplication(t)
	app := costApp(1, `{"x":1}`)
	af := gatedAppfile(app, gatedDoubling("context.custom.mode"))
	require.NoError(t, GuardApplication(context.Background(), app, af), "without a view the gate is shut")
	af.PolicyContext = ctxschema.Build([]ctxschema.Policy{{Name: "mode",
		Template: "schema: ctx: close({mode: *\"a\" | \"b\"})\noutput: ctx: mode: \"a\"\n"}})
	var budget *ApplicationBudgetError
	require.ErrorAs(t, GuardApplication(context.Background(), app, af), &budget)
}

// Under EnableCueValidation admission compiles each component's parameters
// before it renders, and the child renders it once for each such compile.
func TestGuardApplicationCountsTheParameterCompiles(t *testing.T) {
	plain := renderComponent{Name: "c"}
	chainedComp := renderComponent{Name: "c", Ancestors: []level{{Name: "base"}}}
	require.Zero(t, paramCompiles(&appRender{}, plain), "gate off")
	require.Equal(t, 1, paramCompiles(&appRender{CueValidation: true}, plain))
	require.Equal(t, 2, paramCompiles(&appRender{CueValidation: true}, chainedComp))
	require.Equal(t, 4, paramCompiles(&appRender{CueValidation: true, UndeclaredParams: true}, chainedComp))

	// With the gate on, an Application within budget still passes.
	featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultMutableFeatureGate, features.EnableCueValidation, true)
	guardEveryApplication(t)
	app := costApp(1, `{"x":1}`)
	af := gatedAppfile(app, "parameter: {x?: int}\noutput: {apiVersion: \"v1\", kind: \"ConfigMap\"}\n")
	require.NoError(t, GuardApplication(context.Background(), app, af))
}
