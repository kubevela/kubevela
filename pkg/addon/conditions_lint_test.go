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

func TestLintConditionsPassesAWellFormedFile(t *testing.T) {
	c, err := ParseConditions("crossplane", conditionsDoc, conditionsParams)
	require.NoError(t, err)
	assert.Empty(t, LintConditions(context.Background(), c))
}

func TestLintConditions(t *testing.T) {
	cases := map[string]struct {
		doc  string
		want []LintFinding
	}{
		"a scenario with no example": {
			doc: `scenarios: flux: {when: parameter.installWith == "flux"}
dependencies: [{name: "fluxcd", scenario: "flux"}]`,
			want: []LintFinding{{Severity: LintError, Path: "scenarios.flux", Message: "example is required: a parameter set under which the scenario holds"}},
		},
		"an example under which the scenario does not hold": {
			doc: `scenarios: flux: {when: parameter.installWith == "flux", example: parameter: installWith: "argo"}
dependencies: [{name: "fluxcd", scenario: "flux"}]`,
			want: []LintFinding{{Severity: LintError, Path: "scenarios.flux.example", Message: "the scenario does not hold under its example"}},
		},
		"an example the parameters refuse": {
			doc: `scenarios: flux: {when: parameter.installWith == "flux", example: parameter: installWith: "helm"}
dependencies: [{name: "fluxcd", scenario: "flux"}]`,
			want: []LintFinding{{Severity: LintError, Path: "scenarios.flux.example", Message: `parameter installWith: conflicting values "argo" and "helm"; conflicting values "flux" and "helm"; conflicting values "vela" and "helm"`}},
		},
		"an example reading an API metadata.cue does not declare": {
			doc: `scenarios: flux: {when: parameter.installWith == "flux", example: {parameter: installWith: "flux", apis: gateway: true}}
dependencies: [{name: "fluxcd", scenario: "flux"}]`,
			want: []LintFinding{{Severity: LintError, Path: "scenarios.flux.example.apis.gateway", Message: "gateway is not declared in system.apis"}},
		},
		"a hidden scenario with no label": {
			doc: `scenarios: "no-gateway": {hidden: true, when: parameter.llm, example: parameter: llm: true}
dependencies: [{name: "envoy-gateway", scenario: "no-gateway"}]`,
			want: []LintFinding{{Severity: LintWarning, Path: "scenarios.no-gateway.label", Message: `a hidden scenario's label qualifies the entries it adds, e.g. "if the cluster has no Gateway API"`}},
		},
		"a scenario no entry names": {
			doc:  `scenarios: flux: {label: "Flux", when: parameter.installWith == "flux", example: parameter: installWith: "flux"}`,
			want: []LintFinding{{Severity: LintWarning, Path: "scenarios.flux", Message: "no entry names it; if only the template uses it, this is expected"}},
		},
		"an API the example leaves out is not served": {
			doc: `scenarios: "no-gateway": {label: "if the cluster has no Gateway API", hidden: true, when: !system.apis.gateway, example: {}}
system: apis: gateway: {group: "gateway.networking.k8s.io", kind: "Gateway"}
dependencies: [{name: "envoy-gateway", scenario: "no-gateway"}]`,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			c, err := ParseConditions("crossplane", tc.doc, conditionsParams)
			require.NoError(t, err)
			assert.Equal(t, tc.want, LintConditions(context.Background(), c))
		})
	}
}

// An optional member's counterpart in another line, with no entry, is
// always installed: a new line would make it so silently.
func TestLintAddonWarnsOfAMemberOptionalInOnlySomeLines(t *testing.T) {
	pkg := planPackage(t)
	pkg.InlineCrates[0] = &crate.Crate{Name: "crossplane", Lines: map[string]crate.Line{
		"v1": {APIVersion: "v1", Definitions: []map[string]interface{}{def("metrics")}},
		"v2": {APIVersion: "v2", Definitions: []map[string]interface{}{def("metrics")}},
	}}
	pkg.Conditions.Definitions[1].Name = "crossplane/v1/metrics"
	findings, err := LintAddon(context.Background(), pkg)
	require.NoError(t, err)
	assert.Equal(t, []LintFinding{{Severity: LintWarning, Path: "definitions[1]",
		Message: "crossplane/v2/metrics has no entry, so it is always installed, while crossplane/v1/metrics is not; give it an entry, or name crossplane/*/metrics"}}, findings)

	pkg.Conditions.Definitions[1].Name = "crossplane/*/metrics"
	findings, err = LintAddon(context.Background(), pkg)
	require.NoError(t, err)
	assert.Empty(t, findings, "a glob covers every line, those cut later too")
}
