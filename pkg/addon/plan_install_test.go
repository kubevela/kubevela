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
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	common2 "github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/crate/naming"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/utils/apply"
	httpoption "github.com/oam-dev/kubevela/pkg/utils/common"
)

func mapperServing(gvks ...schema.GroupVersionKind) meta.RESTMapper {
	var gvs []schema.GroupVersion
	for _, gvk := range gvks {
		gvs = append(gvs, gvk.GroupVersion())
	}
	m := meta.NewDefaultRESTMapper(gvs)
	for _, gvk := range gvks {
		m.Add(gvk, meta.RESTScopeNamespace)
	}
	return m
}

func TestPlannedDependenciesReplaceTheMetadataList(t *testing.T) {
	plan := &Plan{Dependencies: []PlannedDependency{
		{Name: "cert-manager", From: MetadataFileName},
		{Name: "fluxcd", Version: ">=2.3.0", From: "dependencies[0]"},
	}}
	assert.Equal(t, []*Dependency{{Name: "cert-manager"}, {Name: "fluxcd", Version: ">=2.3.0"}}, plannedDependencies(plan))
}

func TestEnableRefusesBadArgumentsBeforeTouchingAnything(t *testing.T) {
	pkg := planPackage(t)
	pkg.Dependencies = []*Dependency{{Name: "not-in-any-registry"}}
	cli := fake.NewClientBuilder().WithScheme(httpoption.Scheme).WithRESTMapper(mapperServing()).Build()
	h := NewAddonInstaller(context.Background(), cli, nil, nil, nil, &Registry{Name: "r"}, map[string]interface{}{"installWith": "helm"}, nil, nil)
	h.skipVersionValidate = true
	_, err := h.enableAddon(context.Background(), pkg)
	require.Error(t, err)
	assert.Contains(t, err.Error(), `addon crossplane: parameter installWith: conflicting values`)
}

func TestConditionalRequirementsLeaveTheFloorToItsOwnCheck(t *testing.T) {
	pkg := planPackage(t)
	plan := &Plan{
		Addon:        "crossplane",
		Requirements: []PlannedRequirement{{Vela: ">=1.12.0", From: MetadataFileName}},
	}
	h := &Installer{ctx: context.Background()}
	require.NoError(t, h.checkConditionalRequirements(pkg, plan), "the floor is checked on its own, as before")
}

func defObj(kind, name string) *unstructured.Unstructured {
	u := &unstructured.Unstructured{}
	u.SetKind(kind)
	u.SetName(name)
	return u
}

func TestApplyingDefinitions(t *testing.T) {
	defs := []*unstructured.Unstructured{defObj("ComponentDefinition", "cert-manager-default-issuer"), defObj("TraitDefinition", "always")}
	schemas := []*unstructured.Unstructured{defObj("ConfigMap", "component-uischema-cert-manager-default-issuer"), defObj("ConfigMap", "trait-uischema-always")}

	plan := &Plan{Definitions: map[string]bool{"cert-manager-default-issuer": false}}
	assert.Equal(t, []*unstructured.Unstructured{defs[1]}, ApplyingDefinitions(plan, defs), "an unlisted definition always applies")
	assert.Equal(t, []*unstructured.Unstructured{schemas[1]}, ApplyingSchemas(plan, defs, schemas), "a skipped definition's UI schema is skipped with it")

	plan.Definitions["cert-manager-default-issuer"] = true
	assert.Len(t, ApplyingDefinitions(plan, defs), 2)
	assert.Len(t, ApplyingSchemas(plan, defs, schemas), 2)
}

func crateBackedDef(crateName, apiVersion, short string) *unstructured.Unstructured {
	u := defObj("ComponentDefinition", naming.DefinitionName(crateName, apiVersion, short))
	u.SetLabels(naming.IdentityLabels(crateName, apiVersion, short))
	u.SetAnnotations(map[string]string{naming.AnnoFullNameKey: naming.FullName(crateName, apiVersion, short)})
	_ = unstructured.SetNestedField(u.Object, crateName, "spec", "crate")
	_ = unstructured.SetNestedField(u.Object, apiVersion, "spec", "apiVersion")
	return u
}

// A crate-backed definition the addon ships in definitions/ is named by its
// Form 3 type, as users write it, and skipped with its UI schema.
func TestACrateBackedDefinitionIsNamedByForm3(t *testing.T) {
	llm := crateBackedDef("kserve", "v1alpha1", "llm-inference-service")
	isvc := crateBackedDef("kserve", "v1beta1", "inference-service")
	var files []ElementFile
	for _, d := range []*unstructured.Unstructured{llm, isvc} {
		d.SetAPIVersion("core.oam.dev/v1beta1")
		data, err := json.Marshal(d.Object)
		require.NoError(t, err)
		files = append(files, ElementFile{Name: d.GetName() + ".yaml", Data: string(data)})
	}
	plan := func(name string) (*Plan, error) {
		c, err := ParseConditions("kserve", `scenarios: llm: {when: parameter.llm, example: parameter: llm: true}
definitions: [{name: "`+name+`", scenario: "llm"}]`, "parameter: llm: *false | bool\n")
		require.NoError(t, err)
		pkg := &InstallPackage{Meta: Meta{Name: "kserve", Conditions: c}, Parameters: "parameter: llm: *false | bool\n", Definitions: files}
		return PlanAddon(context.Background(), pkg, nil)
	}

	p, err := plan("kserve/v1alpha1/llm-inference-service")
	require.NoError(t, err)
	assert.Equal(t, map[string]bool{"kserve/v1alpha1/llm-inference-service": false}, p.Definitions)
	assert.Equal(t, []*unstructured.Unstructured{isvc}, ApplyingDefinitions(p, []*unstructured.Unstructured{llm, isvc}))
	llmSchema := defObj("ConfigMap", "component-uischema-kserve-v1alpha1-llm-inference-service")
	isvcSchema := defObj("ConfigMap", "component-uischema-kserve-v1beta1-inference-service")
	assert.Equal(t, []*unstructured.Unstructured{isvcSchema},
		ApplyingSchemas(p, []*unstructured.Unstructured{llm, isvc}, []*unstructured.Unstructured{llmSchema, isvcSchema}),
		"a crate-backed definition's schema carries its object name")

	p, err = plan("kserve/*/llm-inference-service")
	require.NoError(t, err)
	assert.Equal(t, map[string]bool{"kserve/v1alpha1/llm-inference-service": false}, p.Definitions, "a glob reaches definitions/ too")

	_, err = plan("kserve-v1alpha1-llm-inference-service")
	require.Error(t, err)
	assert.Equal(t, "addon kserve: metadata.cue: definitions[0] names kserve-v1alpha1-llm-inference-service, a crate-backed definition; name it kserve/v1alpha1/llm-inference-service", err.Error())

	_, err = plan("llm-inference-service")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "definitions[0] names llm-inference-service, which the addon does not ship; crate members: kserve/v1alpha1/llm-inference-service")
}

func TestRecordPlan(t *testing.T) {
	app := &v1beta1.Application{}
	plan := &Plan{Addon: "crossplane", Version: "1.0.0", Scenarios: map[string]bool{"flux": true}}
	require.NoError(t, RecordPlan(app, plan))
	got, err := ReadPlan(app)
	require.NoError(t, err)
	assert.Equal(t, plan, got)
	none, err := ReadPlan(&v1beta1.Application{})
	require.NoError(t, err)
	assert.Nil(t, none)
}

func TestTemplateContextLeavesOutMetadataCUE(t *testing.T) {
	pkg := planPackage(t)
	pkg.Plan = &Plan{Scenarios: map[string]bool{"flux": true}}
	src, err := addonCueTemplateRender{addon: pkg}.formatContext()
	require.NoError(t, err)
	assert.NotContains(t, src, `"scenarios"`, "the template context does not carry metadata.cue")
}

// Only a definition the addon adds waits for its workflow; one already
// installed stays available through an upgrade, and one still pending from
// an earlier attempt stays pending.
func TestMarkPendingDefinitions(t *testing.T) {
	existing := defObj("TraitDefinition", "scaler")
	existing.SetAPIVersion("core.oam.dev/v1beta1")
	existing.SetNamespace("vela-system")
	stillPending := defObj("TraitDefinition", "route")
	stillPending.SetAPIVersion("core.oam.dev/v1beta1")
	stillPending.SetNamespace("vela-system")
	stillPending.SetLabels(map[string]string{oam.LabelAddonPending: "addon-x"})
	cli := fake.NewClientBuilder().WithScheme(httpoption.Scheme).WithObjects(existing.DeepCopy(), stillPending.DeepCopy()).Build()

	fresh := defObj("WorkflowStepDefinition", "wait-ready")
	fresh.SetAPIVersion("core.oam.dev/v1beta1")
	defs := []*unstructured.Unstructured{fresh, existing, defObj("TraitDefinition", "route")}
	defs[2].SetAPIVersion("core.oam.dev/v1beta1")
	require.NoError(t, markPendingDefinitions(context.Background(), cli, "addon-x", defs))
	assert.Equal(t, "addon-x", defs[0].GetLabels()[oam.LabelAddonPending])
	assert.Empty(t, defs[1].GetLabels()[oam.LabelAddonPending])
	assert.Equal(t, "addon-x", defs[2].GetLabels()[oam.LabelAddonPending])
}

type recordingApplicator struct {
	events *[]string
}

func (r recordingApplicator) Apply(_ context.Context, o client.Object, _ ...apply.ApplyOption) error {
	owner := ""
	if len(o.GetOwnerReferences()) > 0 {
		owner = " owned"
	}
	*r.events = append(*r.events, "apply "+o.GetName()+owner+" pending="+o.GetLabels()[oam.LabelAddonPending])
	return nil
}

// An addon's own workflow may use what it ships, so a definition it adds
// exists, pending, before its Application; it is owned once that exists.
func TestEnableAppliesNewDefinitionsBeforeTheApplication(t *testing.T) {
	var events []string
	cli := fake.NewClientBuilder().WithScheme(httpoption.Scheme).WithInterceptorFuncs(interceptor.Funcs{
		Create: func(ctx context.Context, c client.WithWatch, o client.Object, opts ...client.CreateOption) error {
			events = append(events, "create "+o.GetName()+" pending="+o.GetLabels()[oam.LabelAddonPending])
			return c.Create(ctx, o, opts...)
		},
		Patch: func(ctx context.Context, c client.WithWatch, o client.Object, patch client.Patch, opts ...client.PatchOption) error {
			events = append(events, "patch "+o.GetName())
			return c.Patch(ctx, o, patch, opts...)
		},
	}).Build()
	pkg := &InstallPackage{Meta: Meta{Name: "x", Version: "1.0.0"}, Definitions: []ElementFile{{Name: "wait-ready.yaml", Data: `apiVersion: core.oam.dev/v1beta1
kind: WorkflowStepDefinition
metadata:
  name: wait-ready
  namespace: vela-system
spec:
  schematic:
    cue:
      template: "parameter: {}"
`}}}
	h := NewAddonInstaller(context.Background(), cli, nil, apply.NewAPIApplicator(cli), nil, &Registry{Name: "r"}, nil, nil, nil)
	h.addon = pkg
	require.NoError(t, h.dispatchAddonResource(context.Background(), pkg))
	assert.Equal(t, []string{
		"create wait-ready pending=addon-x",
		"create addon-x pending=",
		"patch wait-ready",
	}, events)
}

// Rendering an addon leaves its package as fetched, so the package can be
// rendered again.
func TestGenerateAppFrameworkLeavesTheTemplate(t *testing.T) {
	pkg := &InstallPackage{Meta: Meta{Name: "example"}, AppTemplate: &v1beta1.Application{}}
	app, _, err := generateAppFramework(pkg, nil)
	require.NoError(t, err)
	app.Spec.Components = append(app.Spec.Components, common2.ApplicationComponent{Name: "added"})
	assert.Empty(t, pkg.AppTemplate.Spec.Components)
	assert.Empty(t, pkg.AppTemplate.Name)
}

// A definition left pending by an Application that was never created is
// removed whatever its kind; one the Application owns stays.
func TestRemoveUnownedPendingCoversEveryKind(t *testing.T) {
	var objs []client.Object
	for _, kind := range []string{"ComponentDefinition", "TraitDefinition", "PolicyDefinition", "WorkflowStepDefinition", "SourceDefinition"} {
		d := defObj(kind, "stray-"+strings.ToLower(kind))
		d.SetAPIVersion("core.oam.dev/v1beta1")
		d.SetNamespace("vela-system")
		d.SetLabels(map[string]string{oam.LabelAddonPending: "addon-x"})
		objs = append(objs, d)
	}
	owned := defObj("SourceDefinition", "owned")
	owned.SetAPIVersion("core.oam.dev/v1beta1")
	owned.SetNamespace("vela-system")
	owned.SetLabels(map[string]string{oam.LabelAddonPending: "addon-x"})
	owned.SetOwnerReferences([]metav1.OwnerReference{{APIVersion: "core.oam.dev/v1beta1", Kind: "Application", Name: "addon-x", UID: "u"}})
	objs = append(objs, owned)
	cli := fake.NewClientBuilder().WithScheme(httpoption.Scheme).WithObjects(objs...).Build()

	removed, err := removeUnownedPending(context.Background(), cli, "addon-x")
	require.NoError(t, err)
	assert.Equal(t, 5, removed)
	require.NoError(t, cli.Get(context.Background(), client.ObjectKey{Namespace: "vela-system", Name: "owned"}, &v1beta1.SourceDefinition{}))
}

// A listed scenario is named by its label in a sentence; a hidden one by its
// name with its qualifier in brackets, as the plan shows it.
func TestScenarioLabelsQualifyAHiddenScenario(t *testing.T) {
	c, err := ParseConditions("crossplane", conditionsDoc, conditionsParams)
	require.NoError(t, err)
	pkg := &InstallPackage{Meta: Meta{Conditions: c}}
	assert.Equal(t, "LLM serving or llm-without-gateway (with a Gateway the addon installs)",
		scenarioLabels(pkg, []string{"llm", "llm-without-gateway"}))
}

// -y answers prompts and skips the system version check, but the
// requirements metadata.cue makes still apply; only -s skips them.
func TestAnsweringYesStillChecksConditionalRequirements(t *testing.T) {
	pkg := planPackage(t)
	plan := &Plan{
		Addon:        "crossplane",
		Requirements: []PlannedRequirement{{FeatureGates: []string{"EnableNothing"}, From: "requirements[0]"}},
	}
	cli := fake.NewClientBuilder().WithScheme(httpoption.Scheme).Build()

	yes := NewAddonInstaller(context.Background(), cli, nil, nil, nil, &Registry{Name: "r"}, nil, nil, nil, SkipSystemVersion)
	err := yes.checkRequirements(pkg, plan)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "EnableNothing")

	skip := NewAddonInstaller(context.Background(), cli, nil, nil, nil, &Registry{Name: "r"}, nil, nil, nil, SkipValidateVersion)
	require.NoError(t, skip.checkRequirements(pkg, plan))
}

// The definitions an enable holds are those still pending for its addon.
func TestPendingDefinitionsOf(t *testing.T) {
	pending := func(kind, name, app string) client.Object {
		d := defObj(kind, name)
		d.SetAPIVersion("core.oam.dev/v1beta1")
		d.SetNamespace("vela-system")
		if app != "" {
			d.SetLabels(map[string]string{oam.LabelAddonPending: app})
		}
		return d
	}
	cli := fake.NewClientBuilder().WithScheme(httpoption.Scheme).WithObjects(
		pending("TraitDefinition", "kit-route", "addon-kit"),
		pending("WorkflowStepDefinition", "kit-step", "addon-kit"),
		pending("TraitDefinition", "other", "addon-other"),
		pending("TraitDefinition", "ready", ""),
	).Build()
	got, err := PendingDefinitionsOf(context.Background(), cli, "addon-kit")
	require.NoError(t, err)
	assert.Equal(t, []DefinitionRef{{Kind: "TraitDefinition", Name: "kit-route"}, {Kind: "WorkflowStepDefinition", Name: "kit-step"}}, got)
}
