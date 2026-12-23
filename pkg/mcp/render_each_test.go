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

package mcp

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/apis/types"
	velacuex "github.com/oam-dev/kubevela/pkg/cue/cuex"
)

// fakeRender renders each component it is given, except "bad", which the sandbox refuses, and
// returns one policy object per call that names the components it saw. A render that carries
// the policy "badpol" is refused by the tenant write rule.
func fakeRender(calls *[][]string) renderFunc {
	return func(_ context.Context, app *v1beta1.Application) ([]*types.ComponentManifest, []*unstructured.Unstructured, error) {
		var names []string
		var comps []*types.ComponentManifest
		for _, p := range app.Spec.Policies {
			if p.Name == "badpol" {
				return nil, nil, errors.New("PolicyDefinition badpol may not write ClusterRole x: cluster-scoped objects are outside every namespace; --legacy-cluster-scoped-writes keeps the old behaviour")
			}
			if p.Type == "leaky" {
				return nil, nil, errors.New("policy render failed: password=hunter2")
			}
		}
		for _, c := range app.Spec.Components {
			if c.Name == "bad" {
				return nil, nil, errors.New(velacuex.SandboxDenied + ": vela/http")
			}
			names = append(names, c.Name)
			comps = append(comps, &types.ComponentManifest{Name: c.Name})
		}
		*calls = append(*calls, names)
		pol := &unstructured.Unstructured{Object: map[string]interface{}{}}
		pol.SetName("saw")
		pol.SetAnnotations(map[string]string{"components": joinNames(names)})
		return comps, []*unstructured.Unstructured{pol}, nil
	}
}

func joinNames(n []string) string {
	out := ""
	for i, s := range n {
		if i > 0 {
			out += ","
		}
		out += s
	}
	return out
}

func appWith(names ...string) *v1beta1.Application {
	app := &v1beta1.Application{}
	for _, n := range names {
		app.Spec.Components = append(app.Spec.Components, common.ApplicationComponent{Name: n})
	}
	return app
}

// Policies read every component's output, so in the per-component fallback they are rendered
// with every component that rendered, never with one alone.
func TestRenderEachRendersPoliciesWithEveryRenderedComponent(t *testing.T) {
	var calls [][]string
	app := appWith("a", "bad", "b")
	app.Spec.Policies = []v1beta1.AppPolicy{{Name: "p", Type: "p"}}
	comps, policies, notRendered, policiesNotRendered, err := renderEach(context.Background(), fakeRender(&calls), app)
	require.NoError(t, err)
	require.Len(t, comps, 2)
	require.Contains(t, notRendered, "bad")
	require.Len(t, policies, 1)
	require.Equal(t, "a,b", policies[0].GetAnnotations()["components"])
	require.Empty(t, policiesNotRendered)
}

func TestRenderEachReturnsNoPoliciesWhenNothingElseRendered(t *testing.T) {
	var calls [][]string
	app := appWith("bad")
	app.Spec.Policies = []v1beta1.AppPolicy{{Name: "p", Type: "p"}}
	_, policies, notRendered, policiesNotRendered, err := renderEach(context.Background(), fakeRender(&calls), app)
	require.NoError(t, err)
	require.Contains(t, notRendered, "bad")
	require.Empty(t, policies)
	require.Contains(t, policiesNotRendered, "p", "a policy left out is reported, not dropped silently")
}

// A refused policy is reported as itself: the components render without it,
// and the policies beside it still render.
func TestRenderEachReportsARefusedPolicyAsThePolicy(t *testing.T) {
	var calls [][]string
	app := appWith("a", "b")
	app.Spec.Policies = []v1beta1.AppPolicy{{Name: "badpol", Type: "reader"}, {Name: "good", Type: "quota"}}
	comps, policies, notRendered, policiesNotRendered, err := renderEach(context.Background(), fakeRender(&calls), app)
	require.NoError(t, err)
	require.Len(t, comps, 2)
	require.Empty(t, notRendered, "no component is blamed for the policy")
	require.Len(t, policies, 1, "the other policy still renders")
	require.Equal(t, "a,b", policies[0].GetAnnotations()["components"])
	require.Len(t, policiesNotRendered, 1)
	require.Contains(t, policiesNotRendered["badpol"], "cluster-scoped objects are outside every namespace")

	r := &rendered{policiesNotRendered: policiesNotRendered}
	warnings := notRenderedWarnings(r)
	require.Len(t, warnings, 1)
	require.True(t, strings.HasPrefix(warnings[0], "policy badpol was not rendered: "), warnings[0])
}

// Policies with no name are told apart by their place in the list, so two of one type that
// both fail are both reported, and a failure's text is redacted like every other warning.
func TestRenderEachReportsEachUnnamedPolicyRedacted(t *testing.T) {
	var calls [][]string
	app := appWith("a")
	app.Spec.Policies = []v1beta1.AppPolicy{{Type: "leaky"}, {Type: "leaky"}}
	_, _, _, policiesNotRendered, err := renderEach(context.Background(), fakeRender(&calls), app)
	require.NoError(t, err)
	require.Len(t, policiesNotRendered, 2, "each unnamed policy is reported")
	for name, why := range policiesNotRendered {
		require.Contains(t, name, "leaky")
		require.NotContains(t, why, "hunter2", "the reason is redacted")
	}
}

// A policy vela mcp could not render is rated HIGH, as a component it could not render is:
// what it writes is not in the change set.
func TestAPolicyNotRenderedIsHighRisk(t *testing.T) {
	empty := func() *rendered {
		return &rendered{app: appWith("a"), objects: map[string]*unstructured.Unstructured{}, resources: []RenderedResource{}}
	}
	base, target := empty(), empty()
	target.policiesNotRendered = map[string]string{"badpol": "refused"}
	cs := buildChangeSet(base, target)
	require.Equal(t, []string{"badpol"}, cs.PoliciesNotRendered)
	risk := classify(cs)
	require.Equal(t, RiskHigh, risk.Class)
	var rules []string
	for _, r := range risk.Rules {
		rules = append(rules, r.Rule)
	}
	require.Contains(t, rules, "policy-not-rendered")
}

// A component or policy left out of a change set is named as every other
// name in it is: cleaned, and kept apart from a name that cleans the same.
func TestNamesLeftOutAreShownCleaned(t *testing.T) {
	hidden := "web\u200b"
	app := appWith("web", hidden)
	app.Spec.Policies = []v1beta1.AppPolicy{{Name: "pol\u200b", Type: "p"}}
	empty := func() *rendered {
		return &rendered{app: app, objects: map[string]*unstructured.Unstructured{}, resources: []RenderedResource{}}
	}
	base, target := empty(), empty()
	target.notRendered = map[string]string{hidden: "refused"}
	target.policiesNotRendered = map[string]string{"pol\u200b": "refused"}
	cs := buildChangeSet(base, target)

	comps := displayNames([]string{"web", hidden, "web", hidden})
	require.Equal(t, []string{comps[hidden]}, cs.NotRendered)
	require.NotEqual(t, "web", cs.NotRendered[0], "kept apart from the component named web")
	require.Equal(t, []string{ident("pol\u200b")}, cs.PoliciesNotRendered)

	warnings := notRenderedWarnings(base, target)
	require.Len(t, warnings, 2)
	require.True(t, strings.HasPrefix(warnings[0], "component "+comps[hidden]+" was not rendered"), warnings[0])
	require.NotContains(t, warnings[0], "component web was", "kept apart from the component named web")
	for _, w := range warnings {
		require.NotContains(t, w, "\u200b", w)
	}
}

// An unnamed policy left out is shown by its type and place, kept apart from a
// declared name that cleans to the same text.
func TestUnnamedPolicyLeftOutIsKeptApartFromANameThatCleansTheSame(t *testing.T) {
	spoof := "quota (policy 1)\u200b"
	app := appWith("a")
	app.Spec.Policies = []v1beta1.AppPolicy{{Type: "quota"}, {Name: spoof, Type: "quota"}}
	empty := func() *rendered {
		return &rendered{app: app, objects: map[string]*unstructured.Unstructured{}, resources: []RenderedResource{}}
	}
	base, target := empty(), empty()
	unnamed := policyNames(app.Spec.Policies)[0]
	target.policiesNotRendered = map[string]string{unnamed: "refused", spoof: "refused"}
	cs := buildChangeSet(base, target)

	require.Len(t, cs.PoliciesNotRendered, 2)
	require.NotEqual(t, cs.PoliciesNotRendered[0], cs.PoliciesNotRendered[1], "two policies never read the same")
	require.Contains(t, cs.PoliciesNotRendered, unnamed, "the unnamed policy keeps its plain form")

	warnings := notRenderedWarnings(base, target)
	require.Len(t, warnings, 2)
	require.NotEqual(t, warnings[0], warnings[1], "two policies never read the same")
}

// A policy refused on one side only leaves its objects in the change set as
// added or removed: a policy object does not record which policy wrote it, so
// leaving them out would hide another policy's change too.
func TestPolicyRefusedOnOneSideKeepsItsObjects(t *testing.T) {
	app := appWith("a")
	app.Spec.Policies = []v1beta1.AppPolicy{{Name: "badpol", Type: "reader"}}
	base := &rendered{app: app, objects: map[string]*unstructured.Unstructured{}, resources: []RenderedResource{}}
	obj := &unstructured.Unstructured{Object: map[string]interface{}{}}
	obj.SetAPIVersion("rbac.authorization.k8s.io/v1")
	obj.SetKind("ClusterRole")
	obj.SetName("x")
	base.policyResources = append(base.policyResources, base.keep("x", "policy", "default", obj))
	target := &rendered{app: app, objects: map[string]*unstructured.Unstructured{}, resources: []RenderedResource{}, policiesNotRendered: map[string]string{"badpol": "refused"}}

	cs := buildChangeSet(base, target)
	require.Equal(t, []string{"badpol"}, cs.PoliciesNotRendered)
	require.Len(t, cs.Resources, 1)
	require.Equal(t, ActionRemove, cs.Resources[0].Action)
	require.Equal(t, RiskHigh, classify(cs).Class)
}

// An unnamed policy's key never equals a declared policy's name, so the two are
// recorded, warned about and listed apart.
func TestUnnamedPolicyKeyNeverTakesADeclaredName(t *testing.T) {
	policies := []v1beta1.AppPolicy{{Type: "quota"}, {Name: "quota (policy 1)", Type: "quota"}, {Type: "quota"}}
	keys := policyNames(policies)
	require.Len(t, keys, 3)
	require.Equal(t, "quota (policy 1)", keys[1], "a declared name is its own key")
	require.NotEqual(t, keys[0], keys[1])
	require.NotEqual(t, keys[0], keys[2])
	require.Equal(t, "quota (policy 3)", keys[2], "an unnamed policy with no clash keeps its plain form")
}

// An unnamed policy's name stays its own when declared policies hold both the
// plain and the marked form.
func TestUnnamedPolicyNameNeverMatchesADeclaredOne(t *testing.T) {
	names := policyNames([]v1beta1.AppPolicy{{Type: "quota"}, {Name: "quota (policy 1)", Type: "quota"}, {Name: "quota (policy 1, unnamed)", Type: "quota"}})
	require.Equal(t, []string{"quota (policy 1, unnamed)#2", "quota (policy 1)", "quota (policy 1, unnamed)"}, names)
}

// Policies are keyed as policyNames keys them, so two changed unnamed
// policies are two entries, not one empty name.
func TestTwoChangedUnnamedPoliciesAreTwoEntries(t *testing.T) {
	props := func(s string) *runtime.RawExtension { return &runtime.RawExtension{Raw: []byte(s)} }
	oldApp, newApp := appWith("a"), appWith("a")
	oldApp.Spec.Policies = []v1beta1.AppPolicy{{Type: "quota", Properties: props(`{"a":1}`)}, {Type: "quota", Properties: props(`{"b":1}`)}}
	newApp.Spec.Policies = []v1beta1.AppPolicy{{Type: "quota", Properties: props(`{"a":2}`)}, {Type: "quota", Properties: props(`{"b":2}`)}}
	require.Equal(t, []string{"quota (policy 1)", "quota (policy 2)"}, policiesChanged(oldApp, newApp))
}

// The confirm prompt finds each policy's type under the name the change set
// shows, a quoted twin and an unnamed policy included.
func TestPolicyLabelsKeepTheTypeOfEveryShownName(t *testing.T) {
	app := appWith("a")
	app.Spec.Policies = []v1beta1.AppPolicy{{Type: "quota"}, {Name: "quota (policy 1)\u200b", Type: "topology"}}
	_, dn := renderedDisplayNames(&rendered{app: app})
	shown := displayEach(dn, policyNames(app.Spec.Policies))
	require.Equal(t, []string{shown[0] + " (quota)", shown[1] + " (topology)"}, policyLabels(app, shown))
}
