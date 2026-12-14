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

package appfile

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	wfTypesv1alpha1 "github.com/kubevela/pkg/apis/oam/v1alpha1"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/crate/naming"
	"github.com/oam-dev/kubevela/pkg/cue/definition"
	velaprocess "github.com/oam-dev/kubevela/pkg/cue/process"
	"github.com/oam-dev/kubevela/pkg/oam"
)

// How a crate type reference (Form 3) behaves once it has left type
// resolution: in the workload label, in an application revision, in the
// admission placeholder check and in the runtime-parameter helpers.

func TestTraitGetTypeLabelFallsBackToName(t *testing.T) {
	assert.Equal(t, "widget-kit-v1-note", (&Trait{Name: "note", TypeLabel: "widget-kit-v1-note"}).GetTypeLabel())
	assert.Equal(t, "note", (&Trait{Name: "note"}).GetTypeLabel(), "a Trait built without a TypeLabel is labelled by its name")
}

// renderedWorkload renders a one-ConfigMap component through the same path the
// controller uses and returns the workload type label it was stamped with.
func renderedWorkloadTypeLabel(t *testing.T, comp *Component) string {
	t.Helper()
	pCtx := velaprocess.NewContext(velaprocess.ContextData{AppName: "app", CompName: comp.Name, Namespace: "default", AppRevisionName: "app-v1"})
	require.NoError(t, definition.NewWorkloadAbstractEngine(comp.Name).Complete(pCtx, `
output: {
	apiVersion: "v1"
	kind:       "ConfigMap"
	metadata: name: context.name
}
parameter: {}
`, map[string]interface{}{}))
	workload, err := makeWorkloadWithContext(pCtx, comp, "default", "app")
	require.NoError(t, err)
	return workload.GetLabels()[oam.WorkloadTypeLabel]
}

func TestWorkloadTypeLabelForCrateReferences(t *testing.T) {
	compDef := &v1beta1.ComponentDefinition{ObjectMeta: metav1.ObjectMeta{Name: "s3-v1-bucket"}}

	t.Run("Form 3 takes the installed ComponentDefinition name", func(t *testing.T) {
		comp := &Component{Name: "my-bucket", Type: "s3/v1/bucket", FullTemplate: &Template{ComponentDefinition: compDef}}
		assert.Equal(t, "s3-v1-bucket", renderedWorkloadTypeLabel(t, comp), "a slash is not a valid label value")
	})

	t.Run("a nameless definition does not blank the label", func(t *testing.T) {
		// A template loaded from a file or an application revision carries a
		// definition with no metadata.name; the raw type is kept rather than "".
		comp := &Component{Name: "my-bucket", Type: "s3/v1/bucket", FullTemplate: &Template{ComponentDefinition: &v1beta1.ComponentDefinition{}}}
		assert.Equal(t, "s3/v1/bucket", renderedWorkloadTypeLabel(t, comp))
	})

	t.Run("Form 1 keeps its short name", func(t *testing.T) {
		comp := &Component{Name: "my-bucket", Type: "bucket", FullTemplate: &Template{ComponentDefinition: compDef}}
		assert.Equal(t, "bucket", renderedWorkloadTypeLabel(t, comp), "revisioned names such as configmap-component-v1 must survive")
	})
}

func TestLoadTemplateRejectsAnUnparsableType(t *testing.T) {
	_, err := LoadTemplate(context.Background(), resolutionClient(t), "a/b/c/d", types.TypeComponentDefinition, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "<crate>/<line>/<name>")
}

// crateRevision is an application revision that snapshotted one legacy
// definition and one crate-installed definition of every kind, plus two
// crates that both provide a v1 "bucket".
func crateRevision() *v1beta1.ApplicationRevision {
	labelled := func(crate, apiVersion, name string) metav1.ObjectMeta {
		return metav1.ObjectMeta{Labels: stampedLabels(crate, apiVersion, name)}
	}
	return &v1beta1.ApplicationRevision{
		ObjectMeta: metav1.ObjectMeta{Name: "app-v3"},
		Spec: v1beta1.ApplicationRevisionSpec{
			ApplicationRevisionCompressibleFields: v1beta1.ApplicationRevisionCompressibleFields{
				ComponentDefinitions: map[string]*v1beta1.ComponentDefinition{
					"legacy":        {},
					"s3-v1-bucket":  {ObjectMeta: labelled("s3", "v1", "bucket")},
					"gcs-v1-bucket": {ObjectMeta: labelled("gcs", "v1", "bucket")},
					"kit-v1-widget": {ObjectMeta: labelled("kit", "v1", "widget")},
				},
				WorkloadDefinitions: map[string]v1beta1.WorkloadDefinition{
					"wl-v1-thing": {ObjectMeta: labelled("wl", "v1", "thing")},
				},
				TraitDefinitions: map[string]*v1beta1.TraitDefinition{
					"kit-v1-note": {ObjectMeta: labelled("kit", "v1", "note")},
				},
				PolicyDefinitions: map[string]v1beta1.PolicyDefinition{
					"kit-v1-quota": {ObjectMeta: labelled("kit", "v1", "quota")},
				},
				WorkflowStepDefinitions: map[string]*v1beta1.WorkflowStepDefinition{
					"kit-v1-step": {ObjectMeta: labelled("kit", "v1", "step")},
				},
				SourceDefinitions: map[string]*v1beta1.SourceDefinition{
					"kit-v1-src": {ObjectMeta: labelled("kit", "v1", "src")},
				},
			},
		},
	}
}

func TestResolveRevisionCapabilityName(t *testing.T) {
	apprev := crateRevision()
	for _, tc := range []struct {
		name    string
		capName string
		capType types.CapType
		want    string
		wantErr string
	}{
		{"legacy name as is", "legacy", types.TypeComponentDefinition, "legacy", ""},
		{"Form 3 derives the snapshotted name", "s3/v1/bucket", types.TypeComponentDefinition, "s3-v1-bucket", ""},
		{"Form 3 not snapshotted is left for the caller", "nope/v1/bucket", types.TypeComponentDefinition, "nope/v1/bucket", ""},
		{"two-segment reference is rejected", "v1/widget", types.TypeComponentDefinition, "", "has two segments; write a definition name, or <crate>/<line>/<name>"},
		{"two-segment reference is rejected for every kind", "v1/thing", types.TypeWorkload, "", "has two segments; write a definition name, or <crate>/<line>/<name>"},
		{"Form 1 source exists", "kit-v1-src", types.TypeSource, "kit-v1-src", ""},
		{"unknown kind has no snapshot to search", "scope/v1/src", types.CapType("scope"), "scope/v1/src", ""},
		{"unparsable", "a/b/c/d", types.TypeComponentDefinition, "", "<crate>/<line>/<name>"},
		{"an empty crate is refused", "/v1/bucket", types.TypeComponentDefinition, "", `type "/v1/bucket": the crate and name must not be empty; write <crate>/<line>/<name>`},
		{"an empty name is refused", "s3/v1/", types.TypeTrait, "", "the crate and name must not be empty"},
		{"revisioned component found as a workload", "wl-v1-thing@v2", types.TypeComponentDefinition, "wl-v1-thing", ""},
		{"revisioned workload", "wl-v1-thing@v1", types.TypeWorkload, "wl-v1-thing", ""},
		{"revisioned name not snapshotted is parsed as written", "ghost@v1", types.TypeTrait, "ghost@v1", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := resolveRevisionCapabilityName(tc.capName, tc.capType, apprev)
			if tc.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tc.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestRendersPlaceholderDuringValidation(t *testing.T) {
	assert.True(t, rendersPlaceholderDuringValidation(&Component{Type: "crate"}))
	assert.True(t, rendersPlaceholderDuringValidation(&Component{Type: "addon"}))
	assert.False(t, rendersPlaceholderDuringValidation(&Component{Type: "webservice"}))
	assert.False(t, rendersPlaceholderDuringValidation(&Component{Type: "s3/v1/bucket"}), "no template, nothing more to go on")

	crateDef := &Template{ComponentDefinition: &v1beta1.ComponentDefinition{ObjectMeta: metav1.ObjectMeta{Name: "crate"}}}
	assert.True(t, rendersPlaceholderDuringValidation(&Component{Type: "crate@v2", FullTemplate: crateDef}),
		"a revisioned reference is recognised through the definition it resolved to")
	other := &Template{ComponentDefinition: &v1beta1.ComponentDefinition{ObjectMeta: metav1.ObjectMeta{Name: "s3-v1-bucket"}}}
	assert.False(t, rendersPlaceholderDuringValidation(&Component{Type: "s3/v1/bucket", FullTemplate: other}))
}

func TestHasParamsSuppliedAtRuntime(t *testing.T) {
	assert.False(t, HasParamsSuppliedAtRuntime(&Appfile{Components: []common.ApplicationComponent{{Name: "web"}}}))

	viaStep := &Appfile{WorkflowSteps: []wfTypesv1alpha1.WorkflowStep{{WorkflowStepBase: wfTypesv1alpha1.WorkflowStepBase{
		Type:   "apply-component",
		Inputs: wfTypesv1alpha1.StepInputs{{From: "image", ParameterKey: "image"}},
	}}}}
	assert.True(t, HasParamsSuppliedAtRuntime(viaStep), "a workflow step input fills a parameter at runtime")

	viaComponent := &Appfile{Components: []common.ApplicationComponent{{
		Name:   "web",
		Inputs: wfTypesv1alpha1.StepInputs{{From: "image", ParameterKey: "image"}},
	}}}
	assert.True(t, HasParamsSuppliedAtRuntime(viaComponent), "a component input does too, with no explicit workflow")
}

func TestHasComponentParamsSuppliedAtRuntimeLooksAtTheComponentFirst(t *testing.T) {
	app := &Appfile{
		Components: []common.ApplicationComponent{
			{Name: "direct", Inputs: wfTypesv1alpha1.StepInputs{{From: "image", ParameterKey: "image"}}},
			{Name: "plain"},
		},
		WorkflowSteps: []wfTypesv1alpha1.WorkflowStep{
			// Not an apply-component step: its inputs do not count for anyone.
			{WorkflowStepBase: wfTypesv1alpha1.WorkflowStepBase{
				Type:       "notification",
				Properties: &runtime.RawExtension{Raw: []byte(`{"component":"plain"}`)},
				Inputs:     wfTypesv1alpha1.StepInputs{{From: "msg", ParameterKey: "message"}},
			}},
			// An apply-component step without properties names no component.
			{WorkflowStepBase: wfTypesv1alpha1.WorkflowStepBase{
				Type:   "apply-component",
				Inputs: wfTypesv1alpha1.StepInputs{{From: "image", ParameterKey: "image"}},
			}},
		},
	}
	assert.True(t, HasComponentParamsSuppliedAtRuntime(app, "direct"))
	assert.False(t, HasComponentParamsSuppliedAtRuntime(app, "plain"))
	assert.False(t, HasComponentParamsSuppliedAtRuntime(app, "absent"))
}

// templated gives a crate definition a minimal CUE template, so the parser can
// load it as it would an installed one.
func templated(obj client.Object) client.Object {
	schematic := &common.Schematic{CUE: &common.CUE{Template: "parameter: {...}\n"}}
	switch d := obj.(type) {
	case *v1beta1.ComponentDefinition:
		d.Spec.Schematic = &common.Schematic{CUE: &common.CUE{Template: "output: {}\nparameter: {...}\n"}}
	case *v1beta1.TraitDefinition:
		d.Spec.Schematic = schematic
	case *v1beta1.PolicyDefinition:
		d.Spec.Schematic = schematic
	case *v1beta1.WorkflowStepDefinition:
		d.Spec.Schematic = schematic
	case *v1beta1.SourceDefinition:
		d.Spec.Schematic = schematic
	}
	return obj
}

// crateKit is one crate line holding a definition of every kind an
// Application can name.
func crateKit(apiVersion string) []client.Object {
	ns := oam.SystemDefinitionNamespace
	return []client.Object{
		templated(crateDefinitionOf(types.TypeComponentDefinition, ns, "kit", apiVersion, "box")),
		templated(crateDefinitionOf(types.TypeTrait, ns, "kit", apiVersion, "tag")),
		templated(crateDefinitionOf(types.TypePolicy, ns, "kit", apiVersion, "quota")),
		templated(crateDefinitionOf(types.TypeWorkflowStep, ns, "kit", apiVersion, "note")),
		templated(crateDefinitionOf(types.TypeWorkflowStep, ns, "kit", apiVersion, "check")),
		templated(crateDefinitionOf(types.TypeSource, ns, "kit", apiVersion, "lookup")),
	}
}

// Every definition type an Application names resolves a Form 3 reference, and
// a missing line is reported in Form 3 terms.
func TestEveryApplicationTypeResolvesAForm3Reference(t *testing.T) {
	props := &runtime.RawExtension{Raw: []byte(`{}`)}
	for _, tc := range []struct {
		kind     string
		ref      string
		app      func(app *v1beta1.Application)
		resolved func(t *testing.T, af *Appfile) string
	}{{
		kind: "component", ref: "kit/v1/box",
		app: func(app *v1beta1.Application) { app.Spec.Components[0].Type = "kit/v1/box" },
		resolved: func(t *testing.T, af *Appfile) string {
			return af.ParsedComponents[0].FullTemplate.ComponentDefinition.Name
		},
	}, {
		kind: "trait", ref: "kit/v1/tag",
		app: func(app *v1beta1.Application) {
			app.Spec.Components[0].Traits = []common.ApplicationTrait{{Type: "kit/v1/tag", Properties: props}}
		},
		resolved: func(t *testing.T, af *Appfile) string {
			return af.ParsedComponents[0].Traits[0].FullTemplate.TraitDefinition.Name
		},
	}, {
		kind: "policy", ref: "kit/v1/quota",
		app: func(app *v1beta1.Application) {
			app.Spec.Policies = []v1beta1.AppPolicy{{Name: "quota", Type: "kit/v1/quota", Properties: props}}
		},
		resolved: func(t *testing.T, af *Appfile) string {
			require.Len(t, af.ParsedPolicies, 1)
			return af.ParsedPolicies[0].FullTemplate.PolicyDefinition.Name
		},
	}, {
		kind: "workflow step", ref: "kit/v1/note",
		app: func(app *v1beta1.Application) { *app = *crateStepApp("kit/v1/note", "") },
		resolved: func(t *testing.T, af *Appfile) string {
			require.Contains(t, af.RelatedWorkflowStepDefinitions, "kit/v1/note")
			return af.RelatedWorkflowStepDefinitions["kit/v1/note"].Name
		},
	}, {
		kind: "workflow sub-step", ref: "kit/v1/check",
		app: func(app *v1beta1.Application) { *app = *crateStepApp("deploy", "kit/v1/check") },
		resolved: func(t *testing.T, af *Appfile) string {
			require.Contains(t, af.RelatedWorkflowStepDefinitions, "kit/v1/check")
			return af.RelatedWorkflowStepDefinitions["kit/v1/check"].Name
		},
	}, {
		kind: "source", ref: "kit/v1/lookup",
		app: func(app *v1beta1.Application) {
			app.Spec.Sources = []v1beta1.ApplicationSource{{Name: "lookup", Type: "kit/v1/lookup", Properties: props}}
		},
		resolved: func(t *testing.T, af *Appfile) string {
			require.Contains(t, af.RelatedSourceDefinitions, "kit/v1/lookup")
			return af.RelatedSourceDefinitions["kit/v1/lookup"].Name
		},
	}} {
		app := func() *v1beta1.Application {
			app := crateStepApp("deploy", "")
			app.Spec.Workflow = nil
			tc.app(app)
			return app
		}
		t.Run(tc.kind+" resolves", func(t *testing.T) {
			cli := crateStepClient(t, append(crateKit("v1"), builtinSteps()...)...)
			af, err := NewApplicationParser(cli).GenerateAppFile(context.Background(), app())
			require.NoError(t, err)
			assert.Equal(t, naming.DefinitionName("kit", "v1", tc.ref[len("kit/v1/"):]), tc.resolved(t, af))
		})
		t.Run(tc.kind+" names a missing line", func(t *testing.T) {
			cli := crateStepClient(t, append(crateKit("v2"), builtinSteps()...)...)
			_, err := NewApplicationParser(cli).GenerateAppFile(context.Background(), app())
			require.Error(t, err)
			assert.Contains(t, err.Error(), "no definition "+tc.ref+": crate kit has no line v1 installed (installed: v2)")
		})
	}
}

// builtinSteps are the step definitions the fixtures name beside the crate's.
func builtinSteps() []client.Object {
	var objs []client.Object
	for _, name := range []string{"deploy", "step-group"} {
		objs = append(objs, &v1beta1.WorkflowStepDefinition{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: oam.SystemDefinitionNamespace},
			Spec:       v1beta1.WorkflowStepDefinitionSpec{Schematic: &common.Schematic{CUE: &common.CUE{Template: "parameter: {...}\n"}}},
		})
	}
	return objs
}

// appScopedQuota is the kit crate's v1 quota policy, Application-scoped.
func appScopedQuota() *v1beta1.PolicyDefinition {
	pd := templated(crateDefinitionOf(types.TypePolicy, oam.SystemDefinitionNamespace, "kit", "v1", "quota")).(*v1beta1.PolicyDefinition)
	pd.Spec.Scope = v1beta1.ApplicationScope
	return pd
}

func quotaApp() *v1beta1.Application {
	app := crateStepApp("deploy", "")
	app.Spec.Workflow = nil
	app.Spec.Policies = []v1beta1.AppPolicy{{Name: "quota", Type: "kit/v1/quota", Properties: &runtime.RawExtension{Raw: []byte(`{}`)}}}
	return app
}

// An Application-scoped policy named in Form 3 is applied before parsing, so
// the parser leaves it out of the policies it renders, as it does by name.
func TestAnApplicationScopedForm3PolicyIsNotParsed(t *testing.T) {
	t.Run("from the cluster", func(t *testing.T) {
		af, err := NewApplicationParser(crateStepClient(t, appScopedQuota())).GenerateAppFile(context.Background(), quotaApp())
		require.NoError(t, err)
		assert.Empty(t, af.ParsedPolicies)
	})

	t.Run("from a revision", func(t *testing.T) {
		apprev := &v1beta1.ApplicationRevision{
			ObjectMeta: metav1.ObjectMeta{Name: "app-v1", Namespace: "default"},
			Spec: v1beta1.ApplicationRevisionSpec{ApplicationRevisionCompressibleFields: v1beta1.ApplicationRevisionCompressibleFields{
				Application: *quotaApp(),
				ComponentDefinitions: map[string]*v1beta1.ComponentDefinition{"k8s-objects": {
					Spec: v1beta1.ComponentDefinitionSpec{Schematic: &common.Schematic{CUE: &common.CUE{Template: "output: {}\nparameter: {...}\n"}}},
				}},
				PolicyDefinitions: map[string]v1beta1.PolicyDefinition{"kit-v1-quota": *appScopedQuota()},
			}},
		}
		af, err := NewApplicationParser(crateStepClient(t)).GenerateAppFileFromRevision(context.Background(), apprev)
		require.NoError(t, err)
		assert.Empty(t, af.ParsedPolicies)
	})
}

// GeneratePolicyManifests skips an Application-scoped policy named in Form 3,
// wherever it finds the definition.
func TestPolicyManifestsSkipAnApplicationScopedForm3Policy(t *testing.T) {
	policy := func() *Component {
		return &Component{Name: "quota", Type: "kit/v1/quota", engine: definition.NewWorkloadAbstractEngine("quota"),
			FullTemplate: &Template{TemplateStr: "output: {apiVersion: \"v1\", kind: \"ConfigMap\"}\nparameter: {...}\n"}}
	}

	t.Run("in the revision", func(t *testing.T) {
		af := &Appfile{Name: "app", Namespace: "default", AppRevisionName: "app-v1", ParsedPolicies: []*Component{policy()},
			AppRevision: &v1beta1.ApplicationRevision{Spec: v1beta1.ApplicationRevisionSpec{ApplicationRevisionCompressibleFields: v1beta1.ApplicationRevisionCompressibleFields{
				PolicyDefinitions: map[string]v1beta1.PolicyDefinition{"kit-v1-quota": *appScopedQuota()},
			}}}}
		manifests, err := af.GeneratePolicyManifests(context.Background(), nil)
		require.NoError(t, err)
		assert.Empty(t, manifests)
	})

	t.Run("in the cluster", func(t *testing.T) {
		af := &Appfile{Name: "app", Namespace: "default", AppRevisionName: "app-v1", ParsedPolicies: []*Component{policy()}, app: quotaApp()}
		manifests, err := af.GeneratePolicyManifests(context.Background(), resolutionClient(t, appScopedQuota()))
		require.NoError(t, err)
		assert.Empty(t, manifests)
	})
}
