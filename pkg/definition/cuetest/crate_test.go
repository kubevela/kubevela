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
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/oam-dev/kubevela/pkg/crate"
)

func TestCrateRenderCases(t *testing.T) {
	suites, err := Load("testdata/crates/toolkit/toolkit_test.cue")
	require.NoError(t, err)
	require.NoError(t, suites[0].Err)
	ran := 0
	for _, c := range suites[0].Cases {
		if c.Test != TestCrateRender {
			continue
		}
		ran++
		require.Empty(t, c.Run(), c.Name)
		require.Equal(t, "toolkit", c.Subject.Name)
		require.Contains(t, c.Labels, "crate")
		require.Contains(t, c.Labels, "render")
	}
	require.Equal(t, 14, ran)
}

func TestRenderCrateInstallsWhatTheControllerWould(t *testing.T) {
	rendered, err := RenderCrate("testdata/crates/toolkit", CrateInput{})
	require.NoError(t, err)
	require.Equal(t, map[string]bool{"v1": true, "v2": true}, rendered.Lines)
	require.Equal(t, []string{"SourceDefinition", "TraitDefinition", "WorkflowStepDefinition"}, sortedKeys(rendered.Definitions))
	require.Equal(t, []string{"toolkit-v1-gadget", "toolkit-v2-gadget"}, sortedKeys(rendered.Definitions["TraitDefinition"]))
	settings := rendered.Objects["runtime"]["ConfigMap"]["toolkit-settings"]
	require.Equal(t, "v2", settings.Line)
	require.NotContains(t, rendered.Objects, "hub")
}

func TestRenderCrateRefusesUnmetRequirementsAsAnInstallDoes(t *testing.T) {
	_, err := RenderCrate("testdata/crates/toolkit", CrateInput{Facts: &AddonFacts{Vela: "v1.12.0", Kubernetes: "v1.27.1"}})
	require.True(t, errors.Is(err, crate.ErrRequirementNotMet), err)
}

func TestCrateCaseNeedsACrate(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "a_test.cue", "import \"vela/test\"\nx: test.#CrateRender & {crate: \"missing\", expect: {}}")
	suites, err := Load(dir)
	require.NoError(t, err)
	require.ErrorContains(t, suites[0].Err, `crate "missing": no _crate.cue in`)
}

func TestCrateForm3Cases(t *testing.T) {
	testCluster(t)
	s := loadOne(t, "testdata/crates/toolkit/toolkit_test.cue")
	var run []*Case
	for _, c := range s.Cases {
		if c.Test != TestCrateRender {
			run = append(run, c)
		}
	}
	require.Len(t, run, 6)
	for i, o := range s.Evaluate(run, RunOptions{}) {
		require.Empty(t, o.Failures, run[i].Name)
	}
}

func TestForm3ReferencesOutsideTheCrate(t *testing.T) {
	for name, tc := range map[string]struct{ ref, test, want string }{
		"another crate": {
			ref: "other/v1/gadget", test: "#TraitRender & {workload: {}}",
			want: "no definition other/v1/gadget: crate other is not installed",
		},
		"a line the crate does not have": {
			ref: "toolkit/v3/gadget", test: "#TraitRender & {workload: {}}",
			want: "no definition toolkit/v3/gadget: crate toolkit has no line v3 installed (installed: v1, v2)",
		},
		"a definition the line does not have": {
			ref: "toolkit/v1/announce", test: "#WorkflowStepExec",
			want: "no definition toolkit/v1/announce: line v1 of crate toolkit has no workflow step announce",
		},
		"a definition of another kind": {
			ref: "toolkit/v2/catalog", test: "#TraitRender & {workload: {}}",
			want: "no definition toolkit/v2/catalog: line v2 of crate toolkit has no trait catalog",
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "toolkit")
			require.NoError(t, os.CopyFS(dir, os.DirFS("testdata/crates/toolkit")))
			require.NoError(t, os.Remove(filepath.Join(dir, "toolkit_test.cue")))
			write(t, dir, "tests/ref_test.cue", "import \"vela/test\"\nx: test."+tc.test+" & {definition: \""+tc.ref+"\", expect: {}}")
			suites, err := Load(filepath.Join(dir, "tests", "ref_test.cue"))
			require.NoError(t, err)
			require.ErrorContains(t, suites[0].Err, tc.want)
		})
	}
}

func TestCrateCaseSelectsLinesWithOnlyLinesOrSkipLines(t *testing.T) {
	for name, tc := range map[string]struct{ fields, want string }{
		"lines, the earlier map":    {fields: `lines: v1: false`, want: "lines is not a #CrateRender field; list the lines to install in onlyLines, or the lines to leave out in skipLines"},
		"both lists":                {fields: `onlyLines: ["v1"], skipLines: ["v2"]`, want: "onlyLines and skipLines cannot be set together"},
		"a name that is not a line": {fields: `skipLines: ["one"]`, want: `skipLines names "one", which is not a line`},
	} {
		t.Run(name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "toolkit")
			require.NoError(t, os.CopyFS(dir, os.DirFS("testdata/crates/toolkit")))
			require.NoError(t, os.Remove(filepath.Join(dir, "toolkit_test.cue")))
			write(t, dir, "sel_test.cue", "import \"vela/test\"\nx: test.#CrateRender & {crate: \".\", "+tc.fields+", expect: {}}")
			suites, err := Load(filepath.Join(dir, "sel_test.cue"))
			require.NoError(t, err)
			require.ErrorContains(t, suites[0].Err, tc.want)
		})
	}
}

func TestForm3NeedsACrate(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "ref_test.cue", "import \"vela/test\"\nx: test.#TraitRender & {definition: \"toolkit/v1/gadget\", workload: {}, expect: {}}")
	suites, err := Load(dir)
	require.NoError(t, err)
	require.ErrorContains(t, suites[0].Err, `definition "toolkit/v1/gadget": toolkit/v1/gadget.cue does not exist`)
}

func TestForm3InAnAddonNamesItsInlineCrates(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "kit")
	require.NoError(t, os.CopyFS(dir, os.DirFS("testdata/addons/kit")))
	write(t, dir, "tests/gadget_test.cue", `import "vela/test"
"the inline crate's trait": test.#TraitRender & {
	definition: "kit-inline/v2/gadget"
	workload: {apiVersion: "v1", kind: "ConfigMap"}
	expect: output: metadata: labels: gadget: "true"
}
`)
	s := loadOne(t, filepath.Join(dir, "tests", "gadget_test.cue"))
	require.Empty(t, s.Cases[0].Run())
}

func TestEveryCrateLineIsCheckedUnderDefaults(t *testing.T) {
	suites, err := Load("testdata/crates/toolkit")
	require.NoError(t, err)
	var lines *Suite
	for _, s := range suites {
		require.NoError(t, s.Err, s.File)
		if filepath.Base(s.File) == CrateFileName {
			lines = s
		}
	}
	require.NotNil(t, lines, "the crate's lines are a suite of their own")
	got := map[string]int{}
	for _, c := range lines.Cases {
		got[c.Name] = c.Line
		require.Equal(t, filepath.Join("testdata", "crates", "toolkit", filepath.Base(filepath.Dir(c.File)), "_version.cue"), c.File)
		require.Equal(t, []string{"crate", "line", "render"}, c.Labels)
		require.True(t, c.Generated)
		require.Empty(t, c.Run(), c.Name)
	}
	require.Equal(t, map[string]int{
		"line v1 installs under default parameters": 2,
		"line v2 installs under default parameters": 3,
	}, got)
}

func TestACrateWithNoTestFilesIsChecked(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "_crate.cue", "crate: \"mini\"\nversion: \"1.0.0\"\nparameter: beta: *false | bool\n")
	write(t, dir, "v1/_version.cue", "apiVersion: \"v1\"\n")
	write(t, dir, "v1/definitions/tag.cue", "tag: {type: \"trait\", attributes: appliesToWorkloads: [\"*\"]}\ntemplate: {patch: {}, parameter: {}}\n")
	write(t, dir, "v2beta1/_version.cue", "apiVersion: \"v2beta1\"\nenabled: parameter.beta\n")
	write(t, dir, "v2beta1/definitions/tag.cue", "tag: {type: \"trait\", attributes: appliesToWorkloads: [\"*\"]}\ntemplate: {patch: {}, parameter: {}}\n")
	suites, err := Load(dir)
	require.NoError(t, err, "a crate with no test files is still checked")
	require.Len(t, suites, 1)
	require.NoError(t, suites[0].Err)
	got := map[string][]string{}
	for _, c := range suites[0].Cases {
		got[c.Name] = c.Run()
	}
	require.Empty(t, got["line v1 installs under default parameters"])
	require.Len(t, got["line v2beta1 installs under default parameters"], 1)
	require.Contains(t, got["line v2beta1 installs under default parameters"][0], "lines.v2beta1")
}

func TestCrateNamedByACaseOutsideThePathIsChecked(t *testing.T) {
	dir := t.TempDir()
	abs, err := filepath.Abs("testdata/crates/toolkit")
	require.NoError(t, err)
	rel, err := filepath.Rel(dir, abs)
	require.NoError(t, err)
	write(t, dir, "a_test.cue", "import \"vela/test\"\nx: test.#CrateRender & {crate: \""+filepath.ToSlash(rel)+"\", expect: {}}")
	suites, err := Load(dir)
	require.NoError(t, err)
	require.Len(t, suites, 2)
	require.Len(t, suites[1].Cases, 2)
}

func TestAnAddonsInlineCratesAreChecked(t *testing.T) {
	suites, err := Load("testdata/addons/kit")
	require.NoError(t, err)
	var names []string
	for _, s := range suites {
		require.NoError(t, s.Err, s.File)
		if filepath.Base(s.File) == "metadata.cue" {
			require.True(t, s.Cases[0].Generated, "scenario cases are generated too")
		}
		if s.File != filepath.Join("testdata", "addons", "kit", "crates", "kit-inline", CrateFileName) {
			continue
		}
		for _, c := range s.Cases {
			names = append(names, c.Name)
			require.Empty(t, c.Run(), c.Name)
		}
	}
	require.Equal(t, []string{"line v1 installs under default parameters", "line v2 installs under default parameters"}, names)
}

// betaCrate writes a crate whose line v2beta1 is off under its default
// parameters, with v2beta1's _version.cue as given.
func betaCrate(t *testing.T, version string) string {
	t.Helper()
	dir := t.TempDir()
	write(t, dir, "_crate.cue", "crate: \"mini\"\nversion: \"1.0.0\"\nparameter: beta: *false | bool\n")
	write(t, dir, "v1/_version.cue", "apiVersion: \"v1\"\n")
	write(t, dir, "v1/definitions/tag.cue", "tag: {type: \"trait\", attributes: appliesToWorkloads: [\"*\"]}\ntemplate: {patch: {}, parameter: {}}\n")
	write(t, dir, "v2beta1/_version.cue", version)
	write(t, dir, "v2beta1/definitions/tag.cue", "tag: {type: \"trait\", attributes: appliesToWorkloads: [\"*\"]}\ntemplate: {patch: {}, parameter: {}}\n")
	return dir
}

// lineResults runs the generated line cases of the crate in dir, by name.
func lineResults(t *testing.T, dir string) map[string][]string {
	t.Helper()
	suites, err := Load(dir)
	require.NoError(t, err)
	require.Len(t, suites, 1)
	require.NoError(t, suites[0].Err)
	got := map[string][]string{}
	for _, c := range suites[0].Cases {
		require.True(t, c.Generated)
		got[c.Name] = c.Run()
	}
	return got
}

func TestALineOffByDefaultInstallsUnderItsExample(t *testing.T) {
	dir := betaCrate(t, "apiVersion: \"v2beta1\"\nenabled: parameter.beta\nexample: parameter: beta: true\n")
	require.Equal(t, map[string][]string{
		"line v1 installs under default parameters": nil,
		"line v2beta1 installs under its example":   nil,
	}, lineResults(t, dir))
}

func TestALineExampleSetsTheFacts(t *testing.T) {
	dir := betaCrate(t, `apiVersion: "v2beta1"
enabled: context.cluster.kubernetesVersion.minor >= 31
system: featureGates: ["EnableCrateComponent"]
example: facts: {vela: "v1.12.0", kubernetes: "v1.31.2", featureGates: EnableCrateComponent: true}
`)
	require.Empty(t, lineResults(t, dir)["line v2beta1 installs under its example"])
}

func TestALineOffByDefaultNeedsAnExample(t *testing.T) {
	dir := betaCrate(t, "apiVersion: \"v2beta1\"\nenabled: parameter.beta\n")
	require.Equal(t, []string{"lines.v2beta1: does not install under the crate's default parameters; " +
		"give the line an example in its _version.cue: a parameter set, and facts, under which it installs"},
		lineResults(t, dir)["line v2beta1 installs under default parameters"])
}

func TestALineThatStaysOffUnderItsExampleFails(t *testing.T) {
	dir := betaCrate(t, "apiVersion: \"v2beta1\"\nenabled: parameter.beta\nexample: parameter: beta: false\n")
	require.Equal(t, []string{"lines.v2beta1: does not install under its example"},
		lineResults(t, dir)["line v2beta1 installs under its example"])
}

func TestALineExampleIsChecked(t *testing.T) {
	for name, tc := range map[string]struct{ example, want string }{
		"an unknown field":    {"example: values: beta: true", `v2beta1/_version.cue: example: unknown field "values"`},
		"a parameter not set": {"example: parameter: beta: bool", "v2beta1/_version.cue: example must be concrete"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := betaCrate(t, "apiVersion: \"v2beta1\"\nenabled: parameter.beta\n"+tc.example+"\n")
			suites, err := Load(dir)
			require.NoError(t, err)
			require.ErrorContains(t, suites[0].Err, tc.want)
		})
	}
}

func TestForm3ResolvesToTheInstalledDefinition(t *testing.T) {
	s := loadOne(t, "testdata/crates/toolkit/toolkit_test.cue")
	subjects := map[string]Subject{}
	for _, c := range s.Cases {
		subjects[c.Name] = c.Subject
	}
	gadget := subjects["Form 3: a trait of line v2"]
	require.Equal(t, "toolkit-v2-gadget", gadget.Name)
	require.NotNil(t, gadget.Object)
	require.Equal(t, "toolkit-v2-gadget", gadget.Object.GetName())
	require.Equal(t, map[string]string{
		"definition.oam.dev/crate":             "toolkit",
		"definition.oam.dev/crate-api-version": "v2",
		"definition.oam.dev/name":              "gadget",
		"addons.oam.dev/name":                  "toolkit",
	}, gadget.Object.GetLabels())
	require.Equal(t, "toolkit-v2-gadget", gadget.Object.GetAnnotations()["definition.oam.dev/crate-full-name"])
	catalog := subjects["Form 3: a source"]
	require.Equal(t, "toolkit-v2-catalog", catalog.Name)
	require.Contains(t, catalog.Template, `key: "toolkit-v2-catalog-`, "the source's cache key is re-keyed for its installed name")
}

func TestForm3TraitOutputsAreKeyedByTheInstalledName(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "toolkit")
	require.NoError(t, os.CopyFS(dir, os.DirFS("testdata/crates/toolkit")))
	require.NoError(t, os.Remove(filepath.Join(dir, "toolkit_test.cue")))
	write(t, dir, "v2/definitions/badge.cue", `badge: {
	type: "trait"
	attributes: appliesToWorkloads: ["*"]
}
template: {
	outputs: badge: {apiVersion: "v1", kind: "ConfigMap", metadata: name: context.name + "-badge"}
	parameter: {}
}
`)
	write(t, dir, "tests/badge_test.cue", `import "vela/test"
"a trait's outputs are keyed by its installed name": test.#ComponentRender & {
	definition: "../../traits/app"
	parameter: image: "nginx"
	traits: [{definition: "toolkit/v2/badge"}]
	expect: traits: "toolkit-v2-badge": outputs: badge: metadata: name: "test-component-badge"
}
`)
	src, err := os.ReadFile("testdata/traits/app.cue")
	require.NoError(t, err)
	write(t, filepath.Dir(dir), "traits/app.cue", string(src))
	s := loadOne(t, filepath.Join(dir, "tests", "badge_test.cue"))
	require.Empty(t, s.Cases[0].Run())
}

// sharedCrate writes a crate shipping a ConfigMap named shared from the
// crate's auxiliary/ and from line v1's, each with the placement given.
func sharedCrate(t *testing.T, crateLevel, line string) string {
	t.Helper()
	dir := t.TempDir()
	object := func(placement, from string) string {
		return "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: shared\n  annotations:\n    resource.oam.dev/placement: " +
			placement + "\ndata:\n  from: " + from + "\n"
	}
	write(t, dir, "_crate.cue", "crate: \"mini\"\nversion: \"1.0.0\"\n")
	write(t, dir, "auxiliary/shared.yaml", object(crateLevel, "crate"))
	write(t, dir, "v1/_version.cue", "apiVersion: \"v1\"\n")
	write(t, dir, "v1/auxiliary/shared.yaml", object(line, "line"))
	write(t, dir, "v1/definitions/tag.cue", "tag: {type: \"trait\", attributes: appliesToWorkloads: [\"*\"]}\ntemplate: {patch: {}, parameter: {}}\n")
	return dir
}

func TestCrateObjectsAreKeyedByPlacement(t *testing.T) {
	dir := sharedCrate(t, "hub", "runtime")
	write(t, dir, "mini_test.cue", `import "vela/test"
"the same ConfigMap goes to the hub and the runtime clusters": test.#CrateRender & {
	crate: "."
	expect: objects: {
		hub: ConfigMap: shared: {line?: _|_, object: data: from: "crate"}
		runtime: ConfigMap: shared: {line: "v1", object: data: from: "line"}
	}
}
`)
	s := loadOne(t, filepath.Join(dir, "mini_test.cue"))
	require.Empty(t, s.Cases[0].Run())
}

func TestCrateObjectsRefuseADuplicateWithinAPlacement(t *testing.T) {
	_, err := RenderCrate(sharedCrate(t, "runtime", "runtime"), CrateInput{})
	require.EqualError(t, err, "crate mini ships two runtime ConfigMaps named \"shared\"")
}

func TestCrateObjectsNeedAPlacement(t *testing.T) {
	dir := sharedCrate(t, "hub", "runtime")
	write(t, dir, "mini_test.cue", "import \"vela/test\"\nx: test.#CrateRender & {crate: \".\", expect: objects: ConfigMap: shared: {}}\n")
	suites, err := Load(filepath.Join(dir, "mini_test.cue"))
	require.NoError(t, err)
	require.ErrorContains(t, suites[0].Err, "expect.objects.ConfigMap: field not allowed")
}

func TestTheInlineCratesOfAnAddonACaseNamesAreChecked(t *testing.T) {
	dir := t.TempDir()
	abs, err := filepath.Abs("testdata/addons/kit")
	require.NoError(t, err)
	rel, err := filepath.Rel(dir, abs)
	require.NoError(t, err)
	src := "import \"vela/test\"\n" +
		"x: test.#AddonRender & {addon: \"" + filepath.ToSlash(rel) + "\", expect: {}}\n" +
		"y: test.#AddonRender & {addon: \"" + filepath.ToSlash(rel) + "\", parameter: extras: true, expect: {}}\n"
	write(t, dir, "a_test.cue", src)
	suites, err := Load(dir)
	require.NoError(t, err)
	inline := filepath.Join("testdata", "addons", "kit", "crates", "kit-inline", CrateFileName)
	found := 0
	for _, s := range suites {
		require.NoError(t, s.Err, s.File)
		if s.File != inline {
			continue
		}
		found++
		var names []string
		for _, c := range s.Cases {
			names = append(names, c.Name)
		}
		require.Equal(t, []string{"line v1 installs under default parameters", "line v2 installs under default parameters"}, names)
	}
	require.Equal(t, 1, found, "the addon's inline crate is checked, once")
}

func TestAnAddonsInlineCratesAreCheckedOnceWhenItsCasesNameIt(t *testing.T) {
	suites, err := Load("testdata/addons/kit")
	require.NoError(t, err)
	found := 0
	for _, s := range suites {
		if filepath.Base(s.File) == CrateFileName {
			found++
		}
	}
	require.Equal(t, 1, found)
}
