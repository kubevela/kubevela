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
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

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
		"a hidden scenario with no qualifier": {
			doc: `scenarios: "no-gateway": {hidden: true, when: parameter.llm, example: parameter: llm: true}
dependencies: [{name: "envoy-gateway", scenario: "no-gateway"}]`,
			want: []LintFinding{{Severity: LintWarning, Path: "scenarios.no-gateway.qualifier", Message: `a hidden scenario's qualifier says what it adds to its entries, e.g. "with a Gateway the addon installs"`}},
		},
		"a scenario no entry names": {
			doc:  `scenarios: flux: {label: "Flux", when: parameter.installWith == "flux", example: parameter: installWith: "flux"}`,
			want: []LintFinding{{Severity: LintWarning, Path: "scenarios.flux", Message: "no entry names it; if only the template uses it, this is expected"}},
		},
		"a hidden scenario whose example holds": {
			doc: `scenarios: "own-gateway": {qualifier: "with a Gateway the addon installs", hidden: true, when: parameter.gateway == "install", example: parameter: gateway: "install"}
dependencies: [{name: "envoy-gateway", scenario: "own-gateway"}]`,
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

// An addon with a metadata.cue needs a system.vela floor older KubeVela
// refuses, since it skips metadata.cue and installs every entry.
func TestLintAddonRefusesAMetadataCUEWithALowFloor(t *testing.T) {
	floor := func(vela string) *InstallPackage {
		pkg := &InstallPackage{Meta: Meta{Name: "kit", Version: "1.0.0", Conditions: &Conditions{}}}
		if vela != "" {
			pkg.SystemRequirements = &SystemRequirements{VelaVersion: vela}
		}
		return pkg
	}
	for vela, want := range map[string]string{
		"":              "none",
		">=1.11.0":      ">=1.11.0",
		">=1.12.0-0":    ">=1.12.0-0",
		">=1.10.0-beta": ">=1.10.0-beta",
	} {
		findings, err := LintAddon(context.Background(), floor(vela))
		require.NoError(t, err)
		assert.Equal(t, []LintFinding{{Severity: LintError, Path: MetadataFileName + ": system.vela",
			Message: "an addon with " + MetadataCUEFileName + " needs vela >=1.12.0, since older KubeVela skips " + MetadataCUEFileName + "; found " + want}}, findings, vela)
	}
	for _, vela := range []string{">=1.12.0", ">=v1.12.0", ">=1.13.0", "^1.12.1"} {
		findings, err := LintAddon(context.Background(), floor(vela))
		require.NoError(t, err)
		assert.Empty(t, findings, vela)
	}
	findings, err := LintAddon(context.Background(), &InstallPackage{Meta: Meta{Name: "kit", Version: "1.0.0"}})
	require.NoError(t, err)
	assert.Empty(t, findings, "an addon without metadata.cue needs no floor")
}

// Enabling such an addon from a local directory goes on, with a warning.
func TestEnableByLocalDirWarnsOfAMetadataCUEWithALowFloor(t *testing.T) {
	files := map[string]string{
		"metadata.yaml": "name: kit\nversion: 1.0.0\n",
		"template.cue":  "output: {apiVersion: \"core.oam.dev/v1beta1\", kind: \"Application\", spec: components: []}\n",
		"parameter.cue": "parameter: {extras: *false | bool}\n",
		"metadata.cue":  "scenarios: extras: {when: parameter.extras, example: parameter: extras: true}\n",
	}
	var events []string
	out, err := EnableAddonByLocalDir(context.Background(), "kit", writeAddonDir(t, files), icClient(interceptor.Funcs{}), nil,
		recordingApplicator{&events}, nil, nil, false, SkipValidateVersion)
	require.NoError(t, err)
	assert.Contains(t, out, "Warning: addon kit: an addon with metadata.cue needs vela >=1.12.0, since older KubeVela skips metadata.cue; found none\n")

	files["metadata.yaml"] = "name: kit\nversion: 1.0.0\nsystem:\n  vela: \">=1.12.0\"\n"
	out, err = EnableAddonByLocalDir(context.Background(), "kit", writeAddonDir(t, files), icClient(interceptor.Funcs{}), nil,
		recordingApplicator{&events}, nil, nil, false, SkipValidateVersion)
	require.NoError(t, err)
	assert.NotContains(t, out, "Warning")
}
