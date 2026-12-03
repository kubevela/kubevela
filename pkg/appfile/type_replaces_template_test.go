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
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/crate/naming"
	"github.com/oam-dev/kubevela/pkg/cue/definition"
	velaprocess "github.com/oam-dev/kubevela/pkg/cue/process"
	"github.com/oam-dev/kubevela/pkg/oam"
)

const sizedTraitCUE = `
patch: metadata: labels: size: "\(parameter.size)"
parameter: size: int
`

func replacingTrait(t *testing.T, name string, olds ...string) *v1beta1.TraitDefinition {
	td := &v1beta1.TraitDefinition{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: oam.SystemDefinitionNamespace}}
	td.Spec.Schematic = &common.Schematic{CUE: &common.CUE{Template: sizedTraitCUE}}
	return claiming(t, td, olds...).(*v1beta1.TraitDefinition)
}

func TestLoadTemplateRecordsTheReplacement(t *testing.T) {
	cli := resolutionClient(t, replacingTrait(t, "scaler-next", "scaler"))
	tmpl, err := LoadTemplate(appCtx(), cli, "scaler", types.TypeTrait, nil)
	require.NoError(t, err)
	assert.Equal(t, "scaler-next", tmpl.TraitDefinition.Name)
	assert.Equal(t, "scaler-next", tmpl.ReplacedBy)

	exact, err := LoadTemplate(appCtx(), cli, "scaler-next", types.TypeTrait, nil)
	require.NoError(t, err)
	assert.Empty(t, exact.ReplacedBy)
}

func TestLoadTemplateFromRevisionFollowsTheReplacement(t *testing.T) {
	td := replacingTrait(t, "scaler-next", "scaler")
	rev := &v1beta1.ApplicationRevision{ObjectMeta: metav1.ObjectMeta{Name: "app-v2"}}
	rev.Spec.TraitDefinitions = map[string]*v1beta1.TraitDefinition{"scaler-next": td}

	tmpl, err := LoadTemplateFromRevision("scaler", types.TypeTrait, rev, nil)
	require.NoError(t, err)
	assert.Equal(t, "scaler-next", tmpl.TraitDefinition.Name)
	assert.Equal(t, "scaler-next", tmpl.ReplacedBy)

	_, err = LoadTemplateFromRevision("scaler@v1", types.TypeTrait, rev, nil)
	require.Error(t, err, "a pinned type is never redirected")
}

// A revision holding the replaced definition beside its replacement, for a
// pinned use, renders the replacement for an unpinned one, as the cluster
// resolves it.
func TestLoadTemplateFromRevisionRedirectsBesideTheReplacedDefinition(t *testing.T) {
	old := &v1beta1.TraitDefinition{ObjectMeta: metav1.ObjectMeta{Name: "scaler", Namespace: oam.SystemDefinitionNamespace}}
	old.Spec.Schematic = &common.Schematic{CUE: &common.CUE{Template: sizedTraitCUE}}
	rev := &v1beta1.ApplicationRevision{ObjectMeta: metav1.ObjectMeta{Name: "app-v2"}}
	rev.Spec.TraitDefinitions = map[string]*v1beta1.TraitDefinition{"scaler": old, "scaler-next": replacingTrait(t, "scaler-next", "scaler")}

	tmpl, err := LoadTemplateFromRevision("scaler", types.TypeTrait, rev, nil)
	require.NoError(t, err)
	assert.Equal(t, "scaler-next", tmpl.TraitDefinition.Name)
}

// A replaced trait labels what it emits with the definition it rendered, the
// key the Appfile and the revision hold it under.
func TestTraitTypeLabelOfAReplacedTrait(t *testing.T) {
	tmpl := traitTemplateNamed("scaler-next", nil, "")
	tmpl.ReplacedBy = "scaler-next"
	assert.Equal(t, "scaler-next", traitTypeLabel("scaler", tmpl))
}

func TestEvalContextSaysTheTypeWasRedirected(t *testing.T) {
	p := &Parser{}
	tmpl := &Template{TemplateStr: sizedTraitCUE, TraitDefinition: replacingTrait(t, "scaler-next", "scaler"), ReplacedBy: "scaler-next"}
	trait, err := p.convertTemplate2Trait("scaler", map[string]interface{}{"size": "big"}, tmpl)
	require.NoError(t, err)

	pCtx := velaprocess.NewContext(velaprocess.ContextData{AppName: "app", CompName: "web", Namespace: "default", AppRevisionName: "app-v1"})
	require.NoError(t, definition.NewWorkloadAbstractEngine("web").Complete(pCtx, `
output: {
	apiVersion: "v1"
	kind:       "ConfigMap"
	metadata: name: context.name
}
parameter: {}
`, map[string]interface{}{}))
	err = trait.EvalContext(pCtx)
	require.Error(t, err)
	assert.Contains(t, err.Error(), `type "scaler" (redirected to "scaler-next"): `)

	comp := &Component{Name: "web", Reference: "kserve-inference", Params: map[string]interface{}{"size": "big"},
		FullTemplate: &Template{TemplateStr: "output: {}\nparameter: size: int\n", ReplacedBy: "kserve/v1/inference"},
		engine:       definition.NewWorkloadAbstractEngine("web")}
	err = comp.EvalContext(velaprocess.NewContext(velaprocess.ContextData{AppName: "app", CompName: "web", Namespace: "default"}))
	require.Error(t, err)
	assert.Contains(t, err.Error(), `type "kserve-inference" (redirected to "kserve/v1/inference"): `)
}

func TestAppfileReplacedTypes(t *testing.T) {
	af := &Appfile{
		ParsedComponents: []*Component{
			{Name: "web", Reference: "kserve-inference", FullTemplate: &Template{ReplacedBy: "kserve/v1/inference"},
				Traits: []*Trait{
					{Reference: "scaler", FullTemplate: &Template{ReplacedBy: "scaler-next"}},
					{Reference: "labels", FullTemplate: &Template{}},
				}},
			{Name: "db", Reference: "kserve-inference", FullTemplate: &Template{ReplacedBy: "kserve/v1/inference"}},
		},
		ParsedPolicies: []*Component{{Name: "p", Reference: "old-policy", FullTemplate: &Template{ReplacedBy: "new-policy"}}},
		RelatedWorkflowStepDefinitions: map[string]*v1beta1.WorkflowStepDefinition{
			"old-step": claiming(t, &v1beta1.WorkflowStepDefinition{ObjectMeta: metav1.ObjectMeta{Name: "new-step"}}, "old-step").(*v1beta1.WorkflowStepDefinition),
			"apply":    {ObjectMeta: metav1.ObjectMeta{Name: "apply"}},
		},
		RelatedSourceDefinitions: map[string]*v1beta1.SourceDefinition{
			"old-source": claiming(t, &v1beta1.SourceDefinition{ObjectMeta: metav1.ObjectMeta{Name: "new-source"}}, "old-source").(*v1beta1.SourceDefinition),
		},
	}
	assert.Equal(t, []TypeReplacement{
		{Kind: "ComponentDefinition", Type: "kserve-inference", ReplacedBy: "kserve/v1/inference"},
		{Kind: "PolicyDefinition", Type: "old-policy", ReplacedBy: "new-policy"},
		{Kind: "SourceDefinition", Type: "old-source", ReplacedBy: "new-source"},
		{Kind: "TraitDefinition", Type: "scaler", ReplacedBy: "scaler-next"},
		{Kind: "WorkflowStepDefinition", Type: "old-step", ReplacedBy: "new-step"},
	}, af.ReplacedTypes())
}

func TestTypeReplacementMessage(t *testing.T) {
	r := TypeReplacement{Kind: "ComponentDefinition", Type: "kserve-inference", ReplacedBy: "kserve/v1/inference"}
	assert.Equal(t, `type "kserve-inference" is redirected to "kserve/v1/inference"`, r.String())
}

func TestRedirectsMessage(t *testing.T) {
	redirects := []TypeReplacement{
		{Kind: "ComponentDefinition", Type: "kserve-inference", ReplacedBy: "kserve/v1/inference"},
		{Kind: "PolicyDefinition", Type: "old-policy", ReplacedBy: "new-policy"},
		{Kind: "SourceDefinition", Type: "old-source", ReplacedBy: "new-source"},
		{Kind: "TraitDefinition", Type: "x", ReplacedBy: "y"},
		{Kind: "WorkflowStepDefinition", Type: "old-step", ReplacedBy: "new-step"},
	}
	msg := RedirectsMessage(redirects)
	assert.Equal(t, `component type "kserve-inference" is redirected to "kserve/v1/inference"; `+
		`policy "old-policy" is redirected to "new-policy"; source "old-source" is redirected to "new-source"; `+
		`trait "x" is redirected to "y"; workflow step "old-step" is redirected to "new-step"`, msg)
	assert.Equal(t, redirects, ParseRedirects(msg))
	assert.Empty(t, ParseRedirects(""))
	assert.Empty(t, ParseRedirects("something else"))
}

// A redirect the Application's user may not get is marked, and read back so.
func TestRedirectsMessageMarksADeniedRedirect(t *testing.T) {
	redirects := []TypeReplacement{
		{Kind: "ComponentDefinition", Type: "kserve-inference", ReplacedBy: "kserve/v1/inference", Denied: true},
		{Kind: "TraitDefinition", Type: "x", ReplacedBy: "y"},
	}
	msg := RedirectsMessage(redirects)
	assert.Equal(t, `component type "kserve-inference" is redirected to "kserve/v1/inference" (not permitted); trait "x" is redirected to "y"`, msg)
	assert.Equal(t, redirects, ParseRedirects(msg))
	assert.Equal(t, `type "kserve-inference" is redirected to "kserve/v1/inference", which user "bob" cannot get`, redirects[0].Refusal("bob"))
}

func TestLoadTemplateFromRevisionRefusesTwoClaimers(t *testing.T) {
	rev := &v1beta1.ApplicationRevision{ObjectMeta: metav1.ObjectMeta{Name: "app-v2"}}
	rev.Spec.TraitDefinitions = map[string]*v1beta1.TraitDefinition{
		"a-scaler": replacingTrait(t, "a-scaler", "scaler"),
		"b-scaler": replacingTrait(t, "b-scaler", "scaler"),
	}
	_, err := LoadTemplateFromRevision("scaler", types.TypeTrait, rev, nil)
	require.Error(t, err)
	assert.True(t, IsTypeReferenceError(err))
	assert.Contains(t, err.Error(), `more than one definition replaces "scaler": a-scaler, b-scaler`)
}

func TestRevisionReplacingFindsAWorkloadDefinition(t *testing.T) {
	wd := &v1beta1.WorkloadDefinition{ObjectMeta: metav1.ObjectMeta{Name: "worker-next"}}
	claimingWorkload := func() *v1beta1.WorkloadDefinition {
		labels, value, err := naming.ReplacesStamp([]string{"worker"})
		require.NoError(t, err)
		wd.Labels, wd.Annotations = labels, map[string]string{naming.AnnoReplacesKey: value}
		return wd
	}
	rev := &v1beta1.ApplicationRevision{ObjectMeta: metav1.ObjectMeta{Name: "app-v2"}}
	rev.Spec.WorkloadDefinitions = map[string]v1beta1.WorkloadDefinition{"worker-next": *claimingWorkload()}
	for _, capType := range []types.CapType{types.TypeComponentDefinition, types.TypeWorkload} {
		key, ok, err := revisionReplacing("worker", capType, rev)
		require.NoError(t, err)
		assert.True(t, ok, capType)
		assert.Equal(t, "worker-next", key, capType)
	}
}
