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
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/oam-dev/kubevela/pkg/crate"
)

func TestParseConditionsTakesEveryMemberOfALine(t *testing.T) {
	c, err := ParseConditions("crossplane", `definitions: [{name: "crossplane/v1/*"}, {name: "crossplane/v2/metrics"}, {name: "kserve/v1/*"}]`, conditionsParams)
	require.NoError(t, err)
	require.Len(t, c.Definitions, 3)
	assert.Equal(t, "crossplane/v1/*", c.Definitions[0].Name)
}

func TestParseConditionsRefusesOtherLineGlobs(t *testing.T) {
	cases := map[string]struct {
		doc     string
		wantErr string
	}{
		"every member of every line": {
			doc:     `definitions: [{name: "crossplane/*/*"}]`,
			wantErr: "definitions[0]: name crossplane/*/*: * stands only for a whole line, as crossplane/*/<name>",
		},
		"part of a member's name in a line": {
			doc:     `definitions: [{name: "crossplane/v1/metr*"}]`,
			wantErr: "definitions[0]: name crossplane/v1/metr*: * stands only for a whole line, as crossplane/*/metr<name>",
		},
		"every member of a line of every crate": {
			doc:     `definitions: [{name: "*/v1/*"}]`,
			wantErr: "definitions[0]: name */v1/*: * stands only for a whole line, as <crate>/*/<name>",
		},
		"a bare glob": {
			doc:     `definitions: [{name: "*"}]`,
			wantErr: "definitions[0]: name *: * stands only for a crate member's line, as crate/*/name",
		},
		"a line beside a member of it": {
			doc:     `definitions: [{name: "crossplane/v1/metrics"}, {name: "crossplane/v1/*"}]`,
			wantErr: "definitions[0] and definitions[1] can both select crossplane/v1/metrics",
		},
		"a member beside its line": {
			doc:     `definitions: [{name: "crossplane/v1/*"}, {name: "crossplane/v1/metrics"}]`,
			wantErr: "definitions[0] and definitions[1] can both select crossplane/v1/metrics",
		},
		"a line beside a member in every line": {
			doc:     `definitions: [{name: "crossplane/*/metrics"}, {name: "crossplane/v1/*"}]`,
			wantErr: "definitions[0] and definitions[1] can both select crossplane/v1/metrics",
		},
		"the same line twice": {
			doc:     `definitions: [{name: "crossplane/v1/*"}, {name: "crossplane/v1/*"}]`,
			wantErr: "definitions[0] and definitions[1] can both select every member of line v1 of crate crossplane",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := ParseConditions("crossplane", tc.doc, conditionsParams)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.wantErr)
		})
	}
}

// crate/line/* selects every member of that line of an inline crate.
func TestPlanAddonExpandsEveryMemberOfALine(t *testing.T) {
	pkg := planPackage(t)
	pkg.InlineCrates[0] = &crate.Crate{Name: "crossplane", Lines: map[string]crate.Line{
		"v1": {APIVersion: "v1", Definitions: []map[string]interface{}{def("metrics"), def("bucket")}},
		"v2": {APIVersion: "v2", Definitions: []map[string]interface{}{def("metrics")}},
	}}
	pkg.Conditions.Definitions[1].Name = "crossplane/v1/*"
	plan, err := PlanAddon(context.Background(), pkg, map[string]any{"installWith": "flux"}, map[string]bool{"gateway": false, "argocd": false})
	require.NoError(t, err)
	assert.Equal(t, map[string]bool{
		"cert-manager-default-issuer": false,
		"crossplane/v1/bucket":        true,
		"crossplane/v1/metrics":       true,
	}, plan.Definitions)
}

func TestPlanAddonRefusesALineTheInlineCrateDoesNotHave(t *testing.T) {
	pkg := planPackage(t)
	pkg.Conditions.Definitions[1].Name = "kserve/v9/*"
	_, err := PlanAddon(context.Background(), pkg, nil, map[string]bool{"gateway": false, "argocd": false})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "definitions[1] names kserve/v9/*, a line crate kserve does not have; it has v1")
}

// An imported crate's line glob is kept as written, then selects the line
// itself, which the crate checks when it is fetched.
func TestPlanAddonKeepsAnImportedCratesLineGlob(t *testing.T) {
	pkg := planPackage(t)
	pkg.Imports = []CrateImport{{Crate: "kserve", Enabled: true}}
	pkg.InlineCrates = pkg.InlineCrates[:1]
	pkg.Conditions.Definitions[1].Name = "kserve/v1/*"
	plan, err := PlanAddon(context.Background(), pkg, nil, map[string]bool{"gateway": false, "argocd": false})
	require.NoError(t, err)
	assert.Contains(t, plan.Definitions, "kserve/v1/*")
	lines, members := plan.CrateSelection("kserve")
	assert.Equal(t, map[string]bool{"v1": plan.Definitions["kserve/v1/*"]}, lines)
	assert.Nil(t, members)
}

func TestCrateSelectionTakesALineGlobAsTheLine(t *testing.T) {
	p := &Plan{
		Crates: map[string]CratePlan{"crossplane": {Lines: map[string]bool{"v1": true, "v2": false}}},
		Definitions: map[string]bool{
			"crossplane/v1/*": false, "crossplane/v2/*": true, "crossplane/v3/*": true, "crossplane/v3/x": false,
		},
	}
	lines, members := p.CrateSelection("crossplane")
	assert.Equal(t, map[string]bool{"v1": false, "v2": false, "v3": true}, lines, "a line is off when either selection turns it off")
	assert.Equal(t, map[string]bool{"v3/x": false}, members)
	assert.Equal(t, map[string]bool{"v1": true, "v2": false}, p.Crates["crossplane"].Lines, "the crate plan is left as it is")
}

// A member a line glob names has an entry, so the lint does not report it
// as always installed.
func TestLintCountsALineGlobAsAnEntry(t *testing.T) {
	pkg := planPackage(t)
	pkg.InlineCrates[0] = &crate.Crate{Name: "crossplane", Lines: map[string]crate.Line{
		"v1": {APIVersion: "v1", Definitions: []map[string]interface{}{def("metrics")}},
		"v2": {APIVersion: "v2", Definitions: []map[string]interface{}{def("metrics")}},
	}}
	pkg.Conditions.Definitions[1].Name = "crossplane/v2/metrics"
	pkg.Conditions.Definitions = append(pkg.Conditions.Definitions, ConditionalDefinition{Name: "crossplane/v1/*", Conditional: pkg.Conditions.Definitions[1].Conditional})
	findings, err := LintAddon(context.Background(), pkg)
	require.NoError(t, err)
	for _, f := range findings {
		assert.NotContains(t, f.Message, "has no entry", f.Path)
	}
}
