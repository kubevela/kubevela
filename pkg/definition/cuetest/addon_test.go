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

package cuetest

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRenderAddonCases(t *testing.T) {
	suites, err := Load("testdata/addons/shop/shop_test.cue")
	require.NoError(t, err)
	require.NoError(t, suites[0].Err)
	for _, c := range suites[0].Cases {
		require.Empty(t, c.Run(), c.Name)
		require.Equal(t, "shop", c.Subject.Name)
		require.Contains(t, c.Labels, "addon")
	}
}

// A definition an addon ships is tested beside it, like any other, and the
// test is not part of the addon.
func TestAddonShippedDefinition(t *testing.T) {
	suites, err := Load("testdata/addons/shop")
	require.NoError(t, err)
	require.Len(t, suites, 2)
	for _, s := range suites {
		require.NoError(t, s.Err, s.File)
		for _, c := range s.Cases {
			require.Empty(t, c.Run(), c.Name)
		}
	}
	rendered, err := RenderAddon("testdata/addons/shop", nil)
	require.NoError(t, err)
	require.Equal(t, []string{"shop-web"}, sortedKeys(rendered.Definitions["ComponentDefinition"]), "the test beside the definition is not installed with it")
}

func TestRenderAddonMissing(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "a_test.cue", "import \"vela/test\"\nx: test.#AddonRender & {addon: \"nope\", expect: {}}")
	suites, err := Load(dir)
	require.NoError(t, err)
	require.ErrorContains(t, suites[0].Err, `addon "nope": no metadata.yaml in`)
}

// An addon vela addon enable refuses is refused here too.
func TestRenderAddonValidatesAsEnableDoes(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "shop")
	require.NoError(t, os.CopyFS(dir, os.DirFS("testdata/addons/shop")))
	meta, err := os.ReadFile(filepath.Join(dir, "metadata.yaml"))
	require.NoError(t, err)
	var kept []string
	for _, line := range strings.Split(string(meta), "\n") {
		if !strings.HasPrefix(line, "version:") {
			kept = append(kept, line)
		}
	}
	require.NoError(t, os.WriteFile(filepath.Join(dir, "metadata.yaml"), []byte(strings.Join(kept, "\n")), 0o600))
	_, err = RenderAddon(dir, nil)
	require.ErrorContains(t, err, "must define the version of addon")
}

// An @upgrade addon case is labelled upgrade, as every other kind's is.
func TestAddonUpgradeCaseIsLabelled(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.CopyFS(filepath.Join(dir, "shop"), os.DirFS("testdata/addons/shop")))
	file := filepath.Join(dir, "shop_test.cue")
	require.NoError(t, os.WriteFile(file, []byte(`import "vela/test"

"renders": test.#AddonRender & {addon: "shop"} @upgrade(reason="waiting on the upgrader")
`), 0o600))
	s := loadOne(t, file)
	require.Contains(t, s.Cases[0].Labels, "upgrade")
}

// Addon templates compile without providers, so a mock could answer nothing.
func TestAddonCaseRefusesMocks(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.CopyFS(filepath.Join(dir, "shop"), os.DirFS("testdata/addons/shop")))
	file := filepath.Join(dir, "shop_test.cue")
	require.NoError(t, os.WriteFile(file, []byte(`import "vela/test"

"renders": test.#AddonRender & {
	addon: "shop"
	mocks: "vela/kube": "#Get": $returns: {}
}
`), 0o600))
	suites, err := Load(file)
	require.NoError(t, err)
	require.ErrorContains(t, suites[0].Err, "addon templates compile without providers, so there is nothing to mock")
}

// What the cluster serves is an addon parameter, so a case sets that instead.
func TestAddonCaseRefusesAPIs(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.CopyFS(filepath.Join(dir, "shop"), os.DirFS("testdata/addons/shop")))
	file := filepath.Join(dir, "shop_test.cue")
	require.NoError(t, os.WriteFile(file, []byte(`import "vela/test"

"renders": test.#AddonRender & {
	addon: "shop"
	apis: gateway: true
}
`), 0o600))
	suites, err := Load(file)
	require.NoError(t, err)
	require.ErrorContains(t, suites[0].Err, "apis: a scenario cannot read the cluster's APIs; set the addon's parameter instead")
}

func TestConditionalAddonCases(t *testing.T) {
	suites, err := Load("testdata/addons/kit/kit_test.cue")
	require.NoError(t, err)
	require.NoError(t, suites[0].Err)
	require.Len(t, suites[0].Cases, 28)
	for _, c := range suites[0].Cases {
		require.Empty(t, c.Run(), c.Name)
	}
}

func TestConditionalAddonLeavesOutWhatThePlanSkips(t *testing.T) {
	rendered, err := RenderAddon("testdata/addons/kit", nil)
	require.NoError(t, err)
	require.Equal(t, []string{"kit-base"}, sortedKeys(rendered.Definitions["TraitDefinition"]))
}

func TestEveryScenarioIsCheckedUnderItsExample(t *testing.T) {
	suites, err := Load("testdata/addons/kit")
	require.NoError(t, err)
	var scenario *Suite
	for _, s := range suites {
		require.NoError(t, s.Err, s.File)
		if filepath.Base(s.File) == "metadata.cue" {
			scenario = s
		}
	}
	require.NotNil(t, scenario, "the addon's scenarios are a suite of their own")
	var names []string
	for _, c := range scenario.Cases {
		names = append(names, c.Name)
		require.Contains(t, c.Labels, "scenario")
		require.Empty(t, c.Run(), c.Name)
	}
	require.Equal(t, []string{
		"scenario extras holds under its example",
		"scenario gadgets holds under its example",
		"scenario own-gateway holds under its example",
	}, names)
}

func TestAScenarioThatFailsItsExample(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "metadata.yaml", "name: odd\nversion: 1.0.0\n")
	write(t, dir, "parameter.cue", "parameter: {extras: *false | bool, mode: *\"a\" | \"b\"}\n")
	write(t, dir, "metadata.cue", `scenarios: {
	wrong: {when: parameter.extras, example: parameter: extras: false}
	bare: {when: parameter.mode == "b"}
	fine: {when: parameter.mode == "b", example: parameter: mode: "b"}
}
`)
	suites, err := Load(dir)
	require.NoError(t, err, "an addon with no test files is still checked")
	require.Len(t, suites, 1)
	require.NoError(t, suites[0].Err)
	got := map[string][]string{}
	for _, c := range suites[0].Cases {
		got[c.Name] = c.Run()
	}
	require.Empty(t, got["scenario fine holds under its example"])
	require.Len(t, got["scenario wrong holds under its example"], 1)
	require.Contains(t, got["scenario wrong holds under its example"][0], "plan.scenarios.wrong")
	require.Equal(t, []string{"scenarios.bare: example is required: a parameter set under which the scenario holds"}, got["scenario bare holds under its example"])
}

func TestAddonNamedByACaseOutsideThePathIsChecked(t *testing.T) {
	dir := t.TempDir()
	abs, err := filepath.Abs("testdata/addons/kit")
	require.NoError(t, err)
	rel, err := filepath.Rel(dir, abs)
	require.NoError(t, err)
	write(t, dir, "a_test.cue", "import \"vela/test\"\nx: test.#AddonRender & {addon: \""+filepath.ToSlash(rel)+"\", expect: {}}")
	suites, err := Load(dir)
	require.NoError(t, err)
	require.Len(t, suites, 3, "the test file, the addon's scenarios and its inline crate's lines")
	require.Len(t, suites[1].Cases, 3)
	require.Len(t, suites[2].Cases, 2)
}

func TestScenarioCasesPointAtTheirScenario(t *testing.T) {
	suites, err := Load("testdata/addons/kit")
	require.NoError(t, err)
	lines := map[string]int{}
	for _, s := range suites {
		for _, c := range s.Cases {
			if strings.HasPrefix(c.Name, "scenario ") {
				require.Equal(t, filepath.Join("testdata", "addons", "kit", "metadata.cue"), c.File)
				lines[c.Name] = c.Line
			}
		}
	}
	require.Equal(t, map[string]int{
		"scenario extras holds under its example":      2,
		"scenario gadgets holds under its example":     3,
		"scenario own-gateway holds under its example": 4,
	}, lines)
}

func TestAddonUpgradeComparesParameter(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "metadata.yaml", "name: paramup\nversion: 1.0.0\n")
	write(t, dir, "parameter.cue", "parameter: version: *\"3.10.0\" | string\n")
	write(t, dir, "metadata.cue", `upgrades: {
	version: parameter.version
	defaults: downgrade: "deny"
}
`)
	write(t, dir, "template.cue", `output: {
	apiVersion: "core.oam.dev/v1beta1"
	kind:       "Application"
	spec: components: []
}
`)
	write(t, dir, "addon_test.cue", `import "vela/test"

"refuses a downgrade from previousParameters": test.#AddonRender & {
	addon:              "."
	previousVersion:    "1.0.0"
	previousParameters: version: "3.10.0"
	parameter: version:          "3.9.2"
	expect: error:               =~"downgrade is not allowed"
}

"refuses a downgrade from parameter default": test.#AddonRender & {
	addon:           "."
	previousVersion: "1.0.0"
	parameter: version: "3.9.2"
	expect: error:      =~"downgrade is not allowed"
}

"allows an upgrade": test.#AddonRender & {
	addon:              "."
	previousVersion:    "1.0.0"
	previousParameters: version: "3.9.2"
	parameter: version:          "3.10.0"
	expect: {}
}

"records the version when only previousParameters is set": test.#AddonRender & {
	addon:              "."
	previousParameters: version: "3.10.0"
	parameter: version:          "3.9.2"
	expect: error:               =~"downgrade is not allowed"
}

"rejects previousParameters that are not a version": test.#AddonRender & {
	addon:              "."
	previousVersion:    "1.0.0"
	previousParameters: version: "banana"
	parameter: version:          "3.10.0"
	expect: error:               =~"previousParameters"
}
`)
	s := loadOne(t, filepath.Join(dir, "addon_test.cue"))
	for _, c := range s.Cases {
		require.Empty(t, c.Run(), c.Name)
	}
}

func TestAddonUpgradeFailsWhenRuleIsSkipped(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "metadata.yaml", "name: paramup\nversion: 1.0.0\n")
	write(t, dir, "parameter.cue", "parameter: version: string\n")
	write(t, dir, "metadata.cue", `upgrades: {
	version: parameter.version
	defaults: downgrade: "deny"
}
`)
	write(t, dir, "template.cue", `output: {
	apiVersion: "core.oam.dev/v1beta1"
	kind:       "Application"
	spec: components: []
}
`)
	write(t, dir, "addon_test.cue", `import "vela/test"

"skipped rule must not pass": test.#AddonRender & {
	addon:              "."
	previousVersion:    "1.0.0"
	parameter: version: "3.9.2"
	expect: {}
}
`)
	s := loadOne(t, filepath.Join(dir, "addon_test.cue"))
	require.Len(t, s.Cases, 1)
	failures := s.Cases[0].Run()
	require.Len(t, failures, 1)
	require.Contains(t, failures[0], "upgrade rules are not applied")
}
