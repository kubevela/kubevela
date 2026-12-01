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

package addon

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/utils/apply"
	httpoption "github.com/oam-dev/kubevela/pkg/utils/common"
)

func cbConditions(t *testing.T, doc, params string) *Conditions {
	t.Helper()
	c, err := ParseConditions("cb", doc, params)
	require.NoError(t, err)
	return c
}

func TestPlanAddonRefusesUnparsedAndFailingScenarios(t *testing.T) {
	ctx := context.Background()
	pkg := &InstallPackage{Meta: Meta{Name: "cb", Conditions: &Conditions{Scenarios: map[string]Scenario{"flux": {When: "true"}}}}}
	_, err := PlanAddon(ctx, pkg, nil)
	require.Error(t, err)
	assert.Equal(t, "addon cb: scenario flux was not parsed from metadata.cue", err.Error())

	const params = "parameter: version: *\"2.5.0\" | string\n"
	pkg = &InstallPackage{
		Meta:       Meta{Name: "cb", Conditions: cbConditions(t, `scenarios: odd: {when: parameter.version + 1 == 2}`, params)},
		Parameters: params,
	}
	_, err = PlanAddon(ctx, pkg, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "addon cb: metadata.cue: scenarios.odd: when parameter.version+1 == 2: ")
}

func TestPlanAddonAppliesAnEntryNamingNoScenario(t *testing.T) {
	pkg := &InstallPackage{Meta: Meta{Name: "cb", Conditions: cbConditions(t, `dependencies: [{name: "fluxcd"}]`, "")}}
	plan, err := PlanAddon(context.Background(), pkg, nil)
	require.NoError(t, err)
	require.Len(t, plan.Dependencies, 1)
	assert.Equal(t, PlannedDependency{Name: "fluxcd", From: "dependencies[0]"}, plan.Dependencies[0])
}

func TestPlanAddonRefusesADefinitionThatDoesNotRender(t *testing.T) {
	pkg := &InstallPackage{
		Meta:        Meta{Name: "cb", Conditions: cbConditions(t, `definitions: [{name: "issuer"}]`, "")},
		Definitions: []ElementFile{{Name: "broken.yaml", Data: "kind: [\n"}},
	}
	_, err := PlanAddon(context.Background(), pkg, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "addon cb: render definition file broken.yaml")
}

func TestPlanAddonRefusesAParameterFileThatDoesNotCompile(t *testing.T) {
	pkg := &InstallPackage{Meta: Meta{Name: "cb"}, Parameters: "parameter: {a: 1 & 2}"}
	_, err := PlanAddon(context.Background(), pkg, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "addon cb: parameter.cue:")
}

func TestPlanAddonChecksCrateSelectionsAgainstShippedAndImportedCrates(t *testing.T) {
	c := cbConditions(t, `crates: crossplane: lines: [{apiVersion: "v2"}]`, "")
	pkg := &InstallPackage{Meta: Meta{Name: "cb", Conditions: c}}
	_, err := PlanAddon(context.Background(), pkg, nil)
	require.Error(t, err)
	assert.Equal(t, "addon cb: metadata.cue: crates.crossplane names a crate the addon neither ships nor imports", err.Error())

	pkg.Imports = []CrateImport{{Crate: "other"}, {Crate: "crossplane"}}
	plan, err := PlanAddon(context.Background(), pkg, nil)
	require.NoError(t, err, "an imported crate's lines are checked when it is fetched")
	assert.Equal(t, map[string]bool{"v2": true}, plan.Crates["crossplane"].Lines)
}

func TestCheckConditionalRequirementsChecksVersions(t *testing.T) {
	pkg := &InstallPackage{Meta: Meta{Name: "cb", Conditions: &Conditions{}}}
	plan := &Plan{Requirements: []PlannedRequirement{{Kubernetes: ">=1.31.0", From: "system.conditional[0]", Scenarios: []string{"crossplane-2"}}}}
	cli := fake.NewClientBuilder().WithScheme(httpoption.Scheme).Build()
	err := CheckConditionalRequirements(context.Background(), cli, nil, pkg, plan)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "addon cb requires kubernetes >=1.31.0 for crossplane-2: ", "an unlabelled scenario is named as written")
}

func TestDefinitionTypeNameFallsBackToTheObjectName(t *testing.T) {
	d := defObj("ComponentDefinition", "kserve-v1-llm")
	_ = unstructured.SetNestedField(d.Object, "kserve", "spec", "crate")
	_ = unstructured.SetNestedField(d.Object, "v1", "spec", "apiVersion")
	assert.Equal(t, "kserve-v1-llm", definitionTypeName(d), "a crate-backed definition without its identity stamp keeps its object name")
}

func TestApplyingSchemasOfADefinitionNotRendered(t *testing.T) {
	plan := &Plan{Definitions: map[string]bool{"issuer": false}}
	schemas := []*unstructured.Unstructured{defObj("ConfigMap", "component-uischema-issuer"), defObj("ConfigMap", "component-uischema-other")}
	assert.Equal(t, schemas[1:], ApplyingSchemas(plan, nil, schemas), "a schema is matched by its object name when no definition maps it")
}

func TestMarkPendingDefinitionsReportsAReadError(t *testing.T) {
	cli := fake.NewClientBuilder().WithScheme(httpoption.Scheme).WithInterceptorFuncs(interceptor.Funcs{
		Get: func(context.Context, client.WithWatch, client.ObjectKey, client.Object, ...client.GetOption) error {
			return errors.New("api down")
		},
	}).Build()
	d := defObj("TraitDefinition", "scaler")
	d.SetAPIVersion("core.oam.dev/v1beta1")
	err := markPendingDefinitions(context.Background(), cli, "addon-x", []*unstructured.Unstructured{d})
	require.Error(t, err)
	assert.Equal(t, "read definition scaler: api down", err.Error())

	h := &Installer{ctx: context.Background(), cli: cli}
	err = h.applyNewDefinitionsAhead(&v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "addon-x"}}, []*unstructured.Unstructured{d})
	require.Error(t, err)
	assert.Equal(t, "read definition scaler: api down", err.Error())
}

// cbApplicator records what it applies and fails with err.
type cbApplicator struct {
	applied *[]string
	err     error
}

func (a cbApplicator) Apply(_ context.Context, o client.Object, _ ...apply.ApplyOption) error {
	*a.applied = append(*a.applied, o.GetName())
	return a.err
}

func TestApplyNewDefinitionsAhead(t *testing.T) {
	installed := defObj("WorkflowStepDefinition", "scaler")
	installed.SetAPIVersion("core.oam.dev/v1beta1")
	installed.SetNamespace(types.DefaultKubeVelaNS)
	newDefOf := func(kind, name string, annotations map[string]string) *unstructured.Unstructured {
		d := defObj(kind, name)
		d.SetAPIVersion("core.oam.dev/v1beta1")
		d.SetAnnotations(annotations)
		return d
	}
	newDef := func(name string, annotations map[string]string) *unstructured.Unstructured {
		return newDefOf("WorkflowStepDefinition", name, annotations)
	}
	app := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "addon-x"}}
	app.Spec.Components = []common.ApplicationComponent{{Name: "present"}}

	var applied []string
	cli := fake.NewClientBuilder().WithScheme(httpoption.Scheme).WithObjects(installed.DeepCopy()).Build()
	h := &Installer{ctx: context.Background(), cli: cli, apply: cbApplicator{applied: &applied}}
	defs := []*unstructured.Unstructured{
		installed.DeepCopy(),
		newDef("bonded-missing", map[string]string{oam.AnnotationAddonDefinitionBondCompKey: "absent"}),
		newDef("bonded-present", map[string]string{oam.AnnotationAddonDefinitionBondCompKey: "present"}),
		newDef("free", nil),
		newDefOf("TraitDefinition", "trait", nil),
	}
	require.NoError(t, h.applyNewDefinitionsAhead(app, defs))
	assert.Equal(t, []string{"bonded-present", "free"}, applied, "an installed definition, one bound to a missing component, or one that is not a step definition is not applied ahead")

	applied = nil
	h.apply = cbApplicator{applied: &applied, err: errors.New("conflict")}
	err := h.applyNewDefinitionsAhead(app, []*unstructured.Unstructured{newDef("free", nil)})
	require.Error(t, err)
	assert.Equal(t, "apply definition free ahead of addon application addon-x: conflict", err.Error())
}

func TestReadPlanRefusesAMalformedAnnotation(t *testing.T) {
	app := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "addon-x", Annotations: map[string]string{AnnotationAddonPlan: "{"}}}
	_, err := ReadPlan(app)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "application addon-x: annotation "+AnnotationAddonPlan+":")
}

func cbAddonApp(name, version string) *v1beta1.Application {
	app := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{
		Name: "addon-" + name, Namespace: types.DefaultKubeVelaNS,
		Labels: map[string]string{oam.LabelAddonVersion: version},
	}}
	app.Status.Phase = common.ApplicationRunning
	return app
}

func TestCheckDependenciesInstalled(t *testing.T) {
	ctx := context.Background()
	c := cbConditions(t, `scenarios: flux: {label: "Installed with Flux", when: true}
dependencies: [{name: "fluxcd", version: ">=2.3.0", scenario: "flux"}]`, "")
	pkg := &InstallPackage{Meta: Meta{Name: "cb", Conditions: c}}
	planned, err := PlanFor(ctx, pkg, nil)
	require.NoError(t, err)

	cli := fake.NewClientBuilder().WithScheme(httpoption.Scheme).WithObjects(cbAddonApp("fluxcd", "2.4.0")).Build()
	require.NoError(t, CheckDependenciesInstalled(ctx, cli, planned))

	cli = fake.NewClientBuilder().WithScheme(httpoption.Scheme).WithObjects(cbAddonApp("fluxcd", "2.1.0")).Build()
	err = CheckDependenciesInstalled(ctx, cli, planned)
	require.Error(t, err)
	assert.Equal(t, "addon cb needs addon fluxcd >=2.3.0 for Installed with Flux; 2.1.0 is enabled", err.Error())

	cli = fake.NewClientBuilder().WithScheme(httpoption.Scheme).WithObjects(cbAddonApp("fluxcd", "not-a-version")).Build()
	err = CheckDependenciesInstalled(ctx, cli, planned)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "addon cb: dependency fluxcd:")

	cli = fake.NewClientBuilder().WithScheme(httpoption.Scheme).WithInterceptorFuncs(interceptor.Funcs{
		Get: func(context.Context, client.WithWatch, client.ObjectKey, client.Object, ...client.GetOption) error {
			return errors.New("api down")
		},
	}).Build()
	err = CheckDependenciesInstalled(ctx, cli, planned)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "addon cb: check dependency fluxcd: api down")
}

// A dependency the installed plan applied and the new one does not is left
// installed, and the upgrade says so while it is enabled.
func TestDependenciesLeftBehind(t *testing.T) {
	ctx := context.Background()
	doc := `scenarios: flux: {label: "the Flux installer", when: parameter.installWith == "flux", example: parameter: installWith: "flux"}
dependencies: [{name: "fluxcd", version: ">=2.3.0", scenario: "flux"}]`
	params := `parameter: {installWith: *"helm" | "flux"}`
	pkg := &InstallPackage{Meta: Meta{Name: "cb", Version: "1.0.0", Conditions: cbConditions(t, doc, params)}, Parameters: params}
	withFlux, err := PlanFor(ctx, pkg, map[string]any{"installWith": "flux"})
	require.NoError(t, err)
	withHelm, err := PlanFor(ctx, pkg, nil)
	require.NoError(t, err)
	installed := cbAddonApp("cb", "1.0.0")
	require.NoError(t, RecordPlan(installed, withFlux.Plan))

	cli := fake.NewClientBuilder().WithScheme(httpoption.Scheme).WithObjects(installed, cbAddonApp("fluxcd", "2.4.0")).Build()
	left, err := DependenciesLeftBehind(ctx, cli, withHelm)
	require.NoError(t, err)
	assert.Equal(t, []string{"fluxcd was installed for the Flux installer and cb no longer needs it; disable it if nothing else does"}, left)

	left, err = DependenciesLeftBehind(ctx, cli, withFlux)
	require.NoError(t, err)
	assert.Empty(t, left, "still needed")

	cli = fake.NewClientBuilder().WithScheme(httpoption.Scheme).WithObjects(installed).Build()
	left, err = DependenciesLeftBehind(ctx, cli, withHelm)
	require.NoError(t, err)
	assert.Empty(t, left, "not enabled, so nothing to disable")

	cli = fake.NewClientBuilder().WithScheme(httpoption.Scheme).WithObjects(cbAddonApp("fluxcd", "2.4.0")).Build()
	left, err = DependenciesLeftBehind(ctx, cli, withHelm)
	require.NoError(t, err)
	assert.Empty(t, left, "a fresh install leaves nothing behind")

	plain := cbAddonApp("cb", "0.9.0")
	require.NoError(t, RecordPlan(plain, &Plan{Addon: "cb", Version: "0.9.0", Dependencies: []PlannedDependency{{Name: "fluxcd", From: MetadataFileName}}}))
	cli = fake.NewClientBuilder().WithScheme(httpoption.Scheme).WithObjects(plain, cbAddonApp("fluxcd", "2.4.0")).Build()
	left, err = DependenciesLeftBehind(ctx, cli, withHelm)
	require.NoError(t, err)
	assert.Equal(t, []string{"fluxcd was installed for cb, which no longer needs it; disable it if nothing else does"}, left)
}

// An upgrade's output carries what it leaves behind.
func TestEnableSaysWhichDependenciesItLeavesBehind(t *testing.T) {
	ctx := context.Background()
	doc := `scenarios: flux: {label: "the Flux installer", when: parameter.installWith == "flux", example: parameter: installWith: "flux"}
dependencies: [{name: "fluxcd", scenario: "flux"}]`
	params := `parameter: {installWith: *"helm" | "flux"}`
	pkg := resourcesPackage("cb")
	pkg.Version = "1.0.0"
	pkg.Parameters = params
	pkg.Conditions = cbConditions(t, doc, params)
	installed := cbAddonApp("cb", "1.0.0")
	installed.Status.Phase = common.ApplicationWorkflowSuspending
	require.NoError(t, RecordPlan(installed, &Plan{Addon: "cb", Version: "1.0.0", Dependencies: []PlannedDependency{{Name: "fluxcd", From: "dependencies[0]", Scenarios: []string{"flux"}}}}))

	h := icInstaller(icClient(interceptor.Funcs{}, installed, cbAddonApp("fluxcd", "2.4.0")), nil, SkipValidateVersion)
	out, err := h.enableAddon(ctx, pkg)
	require.NoError(t, err)
	assert.Contains(t, out, "Note: fluxcd was installed for the Flux installer and cb no longer needs it; disable it if nothing else does\n")
}
