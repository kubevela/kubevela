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
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"helm.sh/helm/v3/pkg/chart/loader"

	"github.com/oam-dev/kubevela/pkg/cue/condition"
	"github.com/oam-dev/kubevela/pkg/registry/component"
)

const conditionsParams = `parameter: {
	installWith: *"vela" | "flux" | "argo"
	version:     *"2.5.0" | string
	llm?:        bool
	gateway:     *"install" | "existing"
	namespaceIssuers: *false | bool
}
`

const conditionsDoc = `scenarios: {
	flux: {
		label:       "Installed with Flux"
		description: "Charts go through Flux HelmReleases."
		when:        parameter.installWith == "flux"
		example: parameter: installWith: "flux"
	}
	argo: {label: "Installed with Argo CD", when: parameter.installWith == "argo", example: parameter: installWith: "argo"}
	llm: {label: "LLM serving", when: parameter.llm, example: parameter: llm: true}
	"llm-without-gateway": {
		qualifier: "with a Gateway the addon installs"
		hidden:    true
		when:   parameter.llm && parameter.gateway == "install"
		example: parameter: {llm: true, gateway: "install"}
	}
	"crossplane-1": {label: "Crossplane 1.x", when: parameter.version =~ "^[^0-9]*1([^0-9]|$)", example: parameter: version: "1.20.0"}
	"crossplane-2": {label: "Crossplane 2.x or later", when: parameter.version =~ "^[^0-9]*[2-9]([^0-9]|$)", example: parameter: version: "2.5.0"}
	issuers: {label: "Namespace issuers", when: parameter.namespaceIssuers, example: parameter: namespaceIssuers: true}
}
dependencies: [
	{name: "fluxcd", version: ">=2.3.0", scenario: "flux"},
	{name: "envoy-gateway", scenario: "llm-without-gateway"},
]
requirements: [
	{kubernetes: ">=1.31.0", scenario: "crossplane-2"},
	{featureGates: ["EnableCrateComponent"], scenario: "argo"},
]
definitions: [
	{name: "cert-manager-default-issuer", scenario: "issuers"},
	{name: "kserve/v1/llm-inference-service", scenario: ["llm", "flux"]},
]
crates: {
	crossplane: lines: {
		v1: scenario: "crossplane-1"
		v2: scenario: ["crossplane-2"]
	}
}
`

func TestParseConditionsReadsEveryBlock(t *testing.T) {
	c, err := ParseConditions("crossplane", conditionsDoc, conditionsParams)
	require.NoError(t, err)

	require.Len(t, c.Scenarios, 7)
	flux := c.Scenarios["flux"]
	assert.Equal(t, "Installed with Flux", flux.Label)
	assert.Equal(t, "Charts go through Flux HelmReleases.", flux.Description)
	assert.Equal(t, `parameter.installWith == "flux"`, flux.When)
	assert.Equal(t, &ScenarioExample{Parameter: map[string]any{"installWith": "flux"}}, flux.Example)
	assert.Equal(t, condition.Reads{Parameters: [][]string{{"installWith"}}}, flux.Reads)
	hidden := c.Scenarios["llm-without-gateway"]
	assert.True(t, hidden.Hidden)
	assert.Equal(t, "with a Gateway the addon installs", hidden.Qualifier)
	assert.Equal(t, condition.Reads{Parameters: [][]string{{"gateway"}, {"llm"}}}, hidden.Reads)
	assert.Equal(t, map[string]any{"llm": true, "gateway": "install"}, hidden.Example.Parameter)

	require.Len(t, c.Dependencies, 2)
	assert.Equal(t, "fluxcd", c.Dependencies[0].Name)
	assert.Equal(t, ">=2.3.0", c.Dependencies[0].Version)
	assert.Equal(t, []string{"flux"}, c.Dependencies[0].Scenarios)
	assert.Equal(t, "dependencies[0]", c.Dependencies[0].Path)

	require.Len(t, c.Requirements, 2)
	assert.Equal(t, ">=1.31.0", c.Requirements[0].Kubernetes)
	assert.Equal(t, []string{"EnableCrateComponent"}, c.Requirements[1].FeatureGates)

	require.Len(t, c.Definitions, 2)
	assert.Equal(t, "cert-manager-default-issuer", c.Definitions[0].Name)
	assert.Equal(t, "kserve/v1/llm-inference-service", c.Definitions[1].Name)
	assert.Equal(t, []string{"llm", "flux"}, c.Definitions[1].Scenarios)

	require.Len(t, c.Crates["crossplane"].Lines, 2)
	assert.Equal(t, "v2", c.Crates["crossplane"].Lines[1].APIVersion)
	assert.Equal(t, []string{"crossplane-2"}, c.Crates["crossplane"].Lines[1].Scenarios)
}

// An explicit null lines is read as absent, as every other optional block is.
func TestParseConditionsReadsANullLinesAsAbsent(t *testing.T) {
	c, err := ParseConditions("crossplane", `crates: crossplane: lines: null`, conditionsParams)
	require.NoError(t, err)
	require.Contains(t, c.Crates, "crossplane")
	assert.Empty(t, c.Crates["crossplane"].Lines)
}

func TestParseConditionsRefuses(t *testing.T) {
	cases := map[string]struct {
		doc     string
		wantErr string
	}{
		"a misspelt parameter": {
			doc:     `scenarios: "crossplane-2": {when: parameter.verison == "2"}`,
			wantErr: "addon crossplane: metadata.cue: scenarios.crossplane-2: when: reads parameter.verison, which the parameters do not declare",
		},
		"context, which addon conditions cannot read": {
			doc:     `scenarios: x: {when: context.namespace == "x"}`,
			wantErr: "addon crossplane: metadata.cue: scenarios.x: when: may read only parameter; found context",
		},
		"system.apis, which a parameter replaces": {
			doc:     `scenarios: x: {when: !system.apis.gateway}`,
			wantErr: "addon crossplane: metadata.cue: scenarios.x: when: reads system.apis.gateway: a condition cannot read the cluster's APIs; read a parameter instead",
		},
		"a system.apis declaration": {
			doc:     `system: apis: gateway: {group: "gateway.networking.k8s.io", kind: "Gateway"}`,
			wantErr: "addon crossplane: metadata.cue: system belongs in metadata.yaml; a requirement for some scenarios is written requirements: [{vela?, kubernetes?, featureGates?, scenario?}]",
		},
		"example apis": {
			doc:     `scenarios: x: {when: true, example: apis: gateway: true}`,
			wantErr: "addon crossplane: metadata.cue: scenarios.x.example.apis: a scenario cannot read the cluster's APIs; read a parameter instead",
		},
		"a scenario without when": {
			doc:     `scenarios: x: {label: "X"}`,
			wantErr: "addon crossplane: metadata.cue: scenarios.x: when is required",
		},
		"a scenario name that is not a DNS label": {
			doc:     `scenarios: "Flux_Install": {when: true}`,
			wantErr: `addon crossplane: metadata.cue: scenarios.Flux_Install: a scenario name must be a DNS label`,
		},
		"an unknown field in a scenario": {
			doc:     `scenarios: x: {when: true, desc: "y"}`,
			wantErr: `addon crossplane: metadata.cue: scenarios.x: unknown field "desc"`,
		},
		"an entry naming no scenario that exists": {
			doc:     `dependencies: [{name: "fluxcd", scenario: "flx"}]`,
			wantErr: `addon crossplane: metadata.cue: dependencies[0]: scenario "flx" is not declared; declared: none`,
		},
		"an if, which scenarios replace": {
			doc:     `dependencies: [{name: "fluxcd", if: parameter.installWith == "flux"}]`,
			wantErr: "addon crossplane: metadata.cue: dependencies[0].if: conditions are written as scenarios; name one with scenario",
		},
		"an expression outside a scenario's when": {
			doc:     `dependencies: [{name: parameter.installWith}]`,
			wantErr: "addon crossplane: metadata.cue: only scenarios.<name>.when and crates.<name>.parameters may be expressions",
		},
		"the name, which only metadata.yaml may set": {
			doc:     `name: "crossplane"`,
			wantErr: "addon crossplane: metadata.cue: name belongs in metadata.yaml",
		},
		"the vela floor, which only metadata.yaml may set": {
			doc:     `system: vela: ">=1.12.0"`,
			wantErr: "addon crossplane: metadata.cue: system belongs in metadata.yaml; a requirement for some scenarios is written requirements: [{vela?, kubernetes?, featureGates?, scenario?}]",
		},
		"the 1.12 pre-release system.conditional": {
			doc:     `system: conditional: [{kubernetes: ">=1.31.0"}]`,
			wantErr: "addon crossplane: metadata.cue: system belongs in metadata.yaml; a requirement for some scenarios is written requirements: [{vela?, kubernetes?, featureGates?, scenario?}]",
		},
		"a hidden scenario with a label": {
			doc:     `scenarios: x: {label: "with x", hidden: true, when: parameter.llm}`,
			wantErr: "addon crossplane: metadata.cue: scenarios.x: label names a listed scenario; a hidden one takes qualifier, what it says of the entries it adds",
		},
		"a listed scenario with a qualifier": {
			doc:     `scenarios: x: {qualifier: "with x", when: parameter.llm}`,
			wantErr: "addon crossplane: metadata.cue: scenarios.x: qualifier is for a hidden scenario; a listed one takes label",
		},
		"crate lines as a list": {
			doc:     `crates: crossplane: lines: [{apiVersion: "v2"}]`,
			wantErr: `addon crossplane: metadata.cue: crates.crossplane.lines is keyed by line, as crates.crossplane.lines: v2: {scenario: "<name>"}, not a list`,
		},
		"a crate line key that is not a line": {
			doc:     `crates: crossplane: lines: "2": {}`,
			wantErr: `addon crossplane: metadata.cue: crates.crossplane.lines.2: "2" is not a line`,
		},
		"a crate line with an unknown field": {
			doc:     `crates: crossplane: lines: v2: apiVersion: "v2"`,
			wantErr: `addon crossplane: metadata.cue: crates.crossplane.lines.v2: unknown field "apiVersion"`,
		},
		"a block metadata.cue does not have": {
			doc:     `views: [{name: "x"}]`,
			wantErr: "addon crossplane: metadata.cue: views is not a metadata.cue field",
		},
		"an unknown field in an entry": {
			doc:     `dependencies: [{name: "fluxcd", versions: ">=2"}]`,
			wantErr: `addon crossplane: metadata.cue: dependencies[0]: unknown field "versions"`,
		},
		"a label on an entry, which belongs to its scenario": {
			doc:     `dependencies: [{name: "fluxcd", label: "Flux"}]`,
			wantErr: `addon crossplane: metadata.cue: dependencies[0]: unknown field "label"`,
		},
		"a dependency with no name": {
			doc:     `dependencies: [{version: ">=2"}]`,
			wantErr: "addon crossplane: metadata.cue: dependencies[0]: name is required",
		},
		"a requirement asking for nothing": {
			doc:     `requirements: [{}]`,
			wantErr: "addon crossplane: metadata.cue: requirements[0]: set one of vela, kubernetes or featureGates",
		},
		"a requirement naming an api": {
			doc:     `requirements: [{api: "argocd"}]`,
			wantErr: "addon crossplane: metadata.cue: requirements[0]: api: a requirement cannot name the cluster's APIs; read a parameter in a scenario instead",
		},
		"crate members nested under the crate": {
			doc:     `crates: kserve: definitions: [{name: "llm-inference-service"}]`,
			wantErr: "addon crossplane: metadata.cue: crates.kserve.definitions is not a metadata.cue field; name a crate's members in definitions, as kserve/<line>/<name>, or kserve/*/<name> for every line",
		},
		"a crate member named by two segments": {
			doc:     `definitions: [{name: "kserve/llm-inference-service"}]`,
			wantErr: "addon crossplane: metadata.cue: definitions[0]: name kserve/llm-inference-service: a crate member is named crate/line/name",
		},
		"every member of every line": {
			doc:     `definitions: [{name: "crossplane/*/*"}]`,
			wantErr: "definitions[0]: name crossplane/*/*: * stands only for a whole line, as crossplane/*/<name>",
		},
		"every crate": {
			doc:     `definitions: [{name: "*/v1/metrics"}]`,
			wantErr: "definitions[0]: name */v1/metrics: * stands only for a whole line, as <crate>/*/metrics",
		},
		"part of a line": {
			doc:     `definitions: [{name: "crossplane/v*/metrics"}]`,
			wantErr: "definitions[0]: name crossplane/v*/metrics: * stands only for a whole line, as crossplane/*/metrics",
		},
		"a glob in a plain name": {
			doc:     `definitions: [{name: "cert-*"}]`,
			wantErr: "definitions[0]: name cert-*: * stands only for a crate member's line, as crate/*/name",
		},
		"the same definition twice": {
			doc:     `definitions: [{name: "issuer"}, {name: "issuer"}]`,
			wantErr: "addon crossplane: metadata.cue: definitions[0] and definitions[1] can both select issuer; give each definition one entry, with every scenario it needs",
		},
		"a glob beside a line of the same member": {
			doc:     `definitions: [{name: "crossplane/v1/metrics"}, {name: "crossplane/*/metrics"}]`,
			wantErr: "definitions[0] and definitions[1] can both select member metrics of crate crossplane",
		},
		"a line beside a glob of the same member": {
			doc:     `definitions: [{name: "crossplane/*/metrics"}, {name: "crossplane/v2/metrics"}]`,
			wantErr: "definitions[0] and definitions[1] can both select crossplane/v2/metrics",
		},
		"two globs of the same member": {
			doc:     `definitions: [{name: "crossplane/*/metrics"}, {name: "crossplane/*/metrics"}]`,
			wantErr: "definitions[0] and definitions[1] can both select member metrics of crate crossplane",
		},
		"an imported package": {
			doc:     "import \"strings\"\ndependencies: []\n",
			wantErr: "addon crossplane: metadata.cue: imports are not allowed",
		},
		"a file too large to be metadata": {
			doc:     "// " + strings.Repeat("x", maxMetadataCUESize) + "\n",
			wantErr: "addon crossplane: metadata.cue is larger than 65536 bytes",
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

func TestParseConditionsTakesOneEntryPerLine(t *testing.T) {
	c, err := ParseConditions("crossplane", `definitions: [{name: "crossplane/v1/metrics"}, {name: "crossplane/v2/metrics"}, {name: "crossplane/*/usage"}]`, conditionsParams)
	require.NoError(t, err)
	require.Len(t, c.Definitions, 3)
}

func TestParseConditionsWithoutParameters(t *testing.T) {
	_, err := ParseConditions("plain", `scenarios: flux: {when: parameter.installWith == "flux"}`, "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "reads parameter.installWith, which the parameters do not declare")

	c, err := ParseConditions("plain", `dependencies: [{name: "fluxcd"}]`, "")
	require.NoError(t, err, "an entry naming no scenario needs no parameters")
	assert.Empty(t, c.Dependencies[0].Scenarios)
}

func conditionsReader(files map[string]string) *component.MemoryReader {
	r := &component.MemoryReader{Name: "crossplane"}
	for name, data := range files {
		r.Files = append(r.Files, &loader.BufferedFile{Name: name, Data: []byte(data)})
	}
	return r
}

func TestMetadataCUEIsReadThroughTheReader(t *testing.T) {
	r := conditionsReader(map[string]string{
		MetadataFileName:    "name: crossplane\nversion: 1.0.0\nsystem:\n  vela: \">=1.12.0\"\n",
		MetadataCUEFileName: conditionsDoc,
		ParameterFileName:   conditionsParams,
	})
	metas, err := r.ListAddonMeta()
	require.NoError(t, err)
	meta := metas["crossplane"]

	// The listing skips parameter.cue, but the conditions are still checked against it.
	ui, err := GetUIDataFromReader(r, &meta, ListOptions{})
	require.NoError(t, err)
	require.NotNil(t, ui.Conditions)
	assert.Len(t, ui.Conditions.Dependencies, 2)
	assert.Empty(t, ui.Parameters, "the listing still does not carry the parameters")

	pkg, err := GetInstallPackageFromReader(r, &meta, ui)
	require.NoError(t, err)
	require.NotNil(t, pkg.Conditions)
	assert.Len(t, pkg.Conditions.Crates["crossplane"].Lines, 2)
}

func TestMetadataYAMLCannotCarryConditions(t *testing.T) {
	r := conditionsReader(map[string]string{
		MetadataFileName: "name: crossplane\nversion: 1.0.0\nconditions:\n  dependencies: [{name: fluxcd}]\n",
	})
	metas, err := r.ListAddonMeta()
	require.NoError(t, err)
	meta := metas["crossplane"]
	_, err = GetUIDataFromReader(r, &meta, ListOptions{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "conditions belong in metadata.cue")
}

func TestAnAddonWithoutMetadataCUEHasNoConditions(t *testing.T) {
	r := conditionsReader(map[string]string{MetadataFileName: "name: crossplane\nversion: 1.0.0\n"})
	metas, err := r.ListAddonMeta()
	require.NoError(t, err)
	meta := metas["crossplane"]
	ui, err := GetUIDataFromReader(r, &meta, ListOptions{})
	require.NoError(t, err)
	assert.Nil(t, ui.Conditions)
}
