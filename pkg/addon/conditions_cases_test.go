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
)

func TestParseConditionsRefusesMalformedBlocks(t *testing.T) {
	cases := map[string]struct {
		doc     string
		params  string
		wantErr string
	}{
		"a file that does not parse": {
			doc:     `scenarios: {`,
			wantErr: "addon crossplane: ",
		},
		"an api without a kind": {
			doc:     `system: apis: gateway: {group: "gateway.networking.k8s.io"}`,
			wantErr: "addon crossplane: metadata.cue: system.apis.gateway must be {group, kind}; group is empty for the core API",
		},
		"an api with a field beyond group and kind": {
			doc:     `system: apis: gateway: {group: "g", kind: "Gateway", version: "v1"}`,
			wantErr: "system.apis.gateway must be {group, kind}",
		},
		"a parameter file that does not compile": {
			doc:     `dependencies: []`,
			params:  `parameter: {a: 1 & 2}`,
			wantErr: "addon crossplane: metadata.cue: parameter.cue:",
		},
		"upgrades that are not a struct": {
			doc:     `upgrades: "anything"`,
			wantErr: "addon crossplane: metadata.cue: upgrades must be a struct",
		},
		"system that is not a struct": {
			doc:     `system: "x"`,
			wantErr: "addon crossplane: metadata.cue: system must be a struct",
		},
		"an unknown system field": {
			doc:     `system: features: ["x"]`,
			wantErr: "addon crossplane: metadata.cue: system.features is not a metadata.cue field",
		},
		"a scenario that is not a struct": {
			doc:     `scenarios: flux: "parameter.installWith == \"flux\""`,
			wantErr: "addon crossplane: metadata.cue: scenarios.flux must be a struct",
		},
		"a scenario label that is not a string": {
			doc:     `scenarios: flux: {label: 1, when: true}`,
			wantErr: "addon crossplane: metadata.cue: scenarios.flux.label has the wrong type",
		},
		"an example that is not a struct": {
			doc:     `scenarios: flux: {when: true, example: "flux"}`,
			wantErr: "addon crossplane: metadata.cue: scenarios.flux.example must be a struct",
		},
		"an example parameter that is not a struct": {
			doc:     `scenarios: flux: {when: true, example: parameter: "flux"}`,
			wantErr: "scenarios.flux.example.parameter must be a struct",
		},
		"example apis that are not a struct": {
			doc:     `scenarios: flux: {when: true, example: apis: ["gateway"]}`,
			wantErr: "scenarios.flux.example.apis must be a struct of bools",
		},
		"an example api that is not a bool": {
			doc:     `scenarios: flux: {when: true, example: apis: gateway: "yes"}`,
			wantErr: "scenarios.flux.example.apis.gateway must be a bool",
		},
		"an unknown example field": {
			doc:     `scenarios: flux: {when: true, example: context: {}}`,
			wantErr: `scenarios.flux.example: unknown field "context"`,
		},
		"dependencies that are not a list": {
			doc:     `dependencies: {name: "fluxcd"}`,
			wantErr: "addon crossplane: metadata.cue: dependencies must be a list",
		},
		"a dependency that is not a struct": {
			doc:     `dependencies: ["fluxcd"]`,
			wantErr: "addon crossplane: metadata.cue: dependencies[0] must be a struct",
		},
		"a definition with no name": {
			doc:     `definitions: [{}]`,
			wantErr: "addon crossplane: metadata.cue: definitions[0]: name is required",
		},
		"crates that are not a struct": {
			doc:     `crates: ["crossplane"]`,
			wantErr: "addon crossplane: metadata.cue: crates must be a struct of crate names",
		},
		"a crate that is not a struct": {
			doc:     `crates: crossplane: "v2"`,
			wantErr: "addon crossplane: metadata.cue: crates.crossplane must be a struct",
		},
		"a crate line with no apiVersion": {
			doc:     `crates: crossplane: lines: [{}]`,
			wantErr: "addon crossplane: metadata.cue: crates.crossplane.lines[0]: apiVersion is required",
		},
		"a crate field other than lines": {
			doc:     `crates: crossplane: members: []`,
			wantErr: "addon crossplane: metadata.cue: crates.crossplane.members is not a metadata.cue field; a crate takes lines",
		},
		"a scenario list holding a number": {
			doc:     `scenarios: flux: {when: true}, dependencies: [{name: "fluxcd", scenario: ["flux", 1]}]`,
			wantErr: "addon crossplane: metadata.cue: dependencies[0]: scenario must be a name or a list of names",
		},
		"a scenario that is a number": {
			doc:     `dependencies: [{name: "fluxcd", scenario: 1}]`,
			wantErr: "addon crossplane: metadata.cue: dependencies[0]: scenario must be a name or a list of names",
		},
		"an entry field that is not a string": {
			doc:     `dependencies: [{name: 1}]`,
			wantErr: "addon crossplane: metadata.cue: dependencies[0]: name must be a string",
		},
		"an undeclared scenario beside declared ones": {
			doc:     `scenarios: {flux: {when: true}, argo: {when: true}}, dependencies: [{name: "fluxcd", scenario: "helm"}]`,
			wantErr: `dependencies[0]: scenario "helm" is not declared; declared: argo, flux`,
		},
		"a scenario reading a parameter when parameter.cue declares none": {
			doc:     `scenarios: flux: {when: parameter.installWith == "flux"}`,
			params:  `other: 1`,
			wantErr: "reads parameter.installWith, which the parameters do not declare",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			params := tc.params
			if params == "" {
				params = conditionsParams
			}
			_, err := ParseConditions("crossplane", tc.doc, params)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.wantErr)
		})
	}
}

func TestParseConditionsIgnoresDeclarationsThatAreNotFields(t *testing.T) {
	c, err := ParseConditions("crossplane", `let floor = ">=2.3.0"
scenarios: {
	let fluxLabel = "Installed with Flux"
	flux: {label: fluxLabel, when: parameter.installWith == "flux"}
}
dependencies: [{name: "fluxcd", version: floor, scenario: "flux"}]
`, conditionsParams)
	require.NoError(t, err)
	assert.Equal(t, "Installed with Flux", c.Scenarios["flux"].Label)
	require.Len(t, c.Dependencies, 1)
	assert.Equal(t, ">=2.3.0", c.Dependencies[0].Version)
}

func TestParseConditionsReadsRawStringLabels(t *testing.T) {
	c, err := ParseConditions("crossplane", `scenarios: #"flux"#: {when: true}`, conditionsParams)
	require.NoError(t, err)
	assert.Equal(t, "true", c.Scenarios["flux"].When)
}

func TestParseConditionsIgnoresPatternFields(t *testing.T) {
	c, err := ParseConditions("crossplane", `crates: [string]: lines: []`, conditionsParams)
	require.NoError(t, err)
	assert.Empty(t, c.Crates)
}

func TestParseConditionsRefusesScenariosThatAreNotAStruct(t *testing.T) {
	_, err := ParseConditions("crossplane", `scenarios: "flux"`, conditionsParams)
	assert.Error(t, err)
}

// cbFailingReader reads files from a map, failing for one path.
type cbFailingReader struct {
	files map[string]string
	fail  string
}

func (r cbFailingReader) ListAddonMeta() (map[string]SourceMeta, error) { return nil, nil }
func (r cbFailingReader) RelativePath(item Item) string                 { return item.GetPath() }
func (r cbFailingReader) ReadFile(path string) (string, error) {
	if path == r.fail {
		return "", errors.New("read refused")
	}
	return r.files[path], nil
}

func cbItems(names ...string) map[string][]Item {
	out := map[string][]Item{}
	for _, n := range names {
		out[n] = []Item{mockItem{path: n, name: n}}
	}
	return out
}

func TestReadConditions(t *testing.T) {
	files := map[string]string{
		MetadataCUEFileName: `scenarios: flux: {when: parameter.installWith == "flux"}`,
		ParameterFileName:   conditionsParams,
	}

	t.Run("metadata.cue cannot be read", func(t *testing.T) {
		err := readConditions(&UIData{Meta: Meta{Name: "crossplane"}}, cbFailingReader{files: files, fail: MetadataCUEFileName}, cbItems(MetadataCUEFileName, ParameterFileName))
		require.Error(t, err)
		assert.Equal(t, "fail to read addon crossplane file metadata.cue: read refused", err.Error())
	})
	t.Run("the parameter file cannot be read", func(t *testing.T) {
		err := readConditions(&UIData{Meta: Meta{Name: "crossplane"}}, cbFailingReader{files: files, fail: ParameterFileName}, cbItems(MetadataCUEFileName, ParameterFileName))
		require.Error(t, err)
		assert.Equal(t, "fail to read addon crossplane file "+ParameterFileName+": read refused", err.Error())
	})
	t.Run("metadata.cue is refused", func(t *testing.T) {
		bad := map[string]string{MetadataCUEFileName: `name: "crossplane"`}
		err := readConditions(&UIData{Meta: Meta{Name: "crossplane"}}, cbFailingReader{files: bad}, cbItems(MetadataCUEFileName))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "name belongs in metadata.yaml")
	})
	t.Run("parameters already on the listing are used", func(t *testing.T) {
		a := &UIData{Meta: Meta{Name: "crossplane"}, Parameters: conditionsParams}
		require.NoError(t, readConditions(a, cbFailingReader{files: files}, cbItems(MetadataCUEFileName)))
		require.NotNil(t, a.Conditions)
		assert.Contains(t, a.Conditions.Scenarios, "flux")
	})
}

func TestLintConditionsOfNothing(t *testing.T) {
	assert.Nil(t, LintConditions(context.Background(), nil))
}

func TestLintConditionsRefusesAScenarioThatWasNotParsed(t *testing.T) {
	c := &Conditions{Scenarios: map[string]Scenario{"flux": {Label: "Flux", Example: &ScenarioExample{}}}}
	got := LintConditions(context.Background(), c)
	require.NotEmpty(t, got)
	assert.Equal(t, LintFinding{Severity: LintError, Path: "scenarios.flux", Message: "the scenario was not parsed from metadata.cue"}, got[0])
}

func TestLintAddonReportsADefinitionThatDoesNotRender(t *testing.T) {
	c, err := ParseConditions("crossplane", `definitions: [{name: "issuer"}]`, "")
	require.NoError(t, err)
	pkg := &InstallPackage{Meta: Meta{Name: "crossplane", Conditions: c}, Definitions: []ElementFile{{Name: "broken.yaml", Data: "kind: [\n"}}}
	_, err = LintAddon(context.Background(), pkg)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "addon crossplane: render definition file broken.yaml")
}
