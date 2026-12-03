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

package crate

import (
	"context"
	"errors"
	"io/fs"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const moduleYAML = "apiVersion: core.oam.dev/v1beta1\nkind: DefinitionModule\nmetadata:\n  name: kit-defs\n"

func defYAML(kind, name string) string {
	return "apiVersion: core.oam.dev/v1beta1\nkind: " + kind + "\nmetadata:\n  name: " + name + "\n"
}

const webCUE = `web: {
	type: "component"
	attributes: workload: definition: {apiVersion: "apps/v1", kind: "Deployment"}
}
template: output: {apiVersion: "apps/v1", kind: "Deployment"}
`

func TestPackageModuleRoundTrip(t *testing.T) {
	art, err := PackageModule("kit-defs", "2.3.0", nil, map[string][]byte{
		"components/web.cue":     []byte(webCUE),
		"traits/scaler.yaml":     []byte(defYAML("TraitDefinition", "scaler")),
		"traits/scaler_test.cue": []byte("not: cue: at all"),
	})
	require.NoError(t, err)
	assert.Equal(t, "2.3.0", art.Tag)
	assert.Equal(t, "kit-defs", art.Annotations[AnnotationModule])
	assert.Equal(t, "ComponentDefinition/web,TraitDefinition/scaler", art.Annotations[AnnotationModuleDefinitions])

	fsys := archiveFS(t, art.Archive, "kit-defs")
	_, err = fs.Stat(fsys, ModuleFileName)
	require.NoError(t, err)
	_, err = fs.Stat(fsys, "definitions/traits/scaler_test.cue")
	require.Error(t, err)

	m, err := ParseModule(fsys, "kit-defs", "2.3.0")
	require.NoError(t, err)
	assert.Equal(t, "kit-defs", m.Name)
	assert.Equal(t, "2.3.0", m.Version)
	require.Len(t, m.Definitions, 2)
	assert.Equal(t, "web", memberName(m.Definitions[0]))
	assert.Equal(t, "ComponentDefinition", m.Definitions[0]["kind"])
	assert.Equal(t, "scaler", memberName(m.Definitions[1]))
}

func TestPackageModuleKeepsTheGivenModuleYAMLUnderTheGivenName(t *testing.T) {
	art, err := PackageModule("kit-defs", "1.0.0",
		[]byte("apiVersion: core.oam.dev/v1beta1\nkind: DefinitionModule\nmetadata:\n  name: other\nspec:\n  description: kit\n"),
		map[string][]byte{"web.yaml": []byte(defYAML("ComponentDefinition", "web"))})
	require.NoError(t, err)
	data, err := fs.ReadFile(archiveFS(t, art.Archive, "kit-defs"), ModuleFileName)
	require.NoError(t, err)
	assert.Contains(t, string(data), "name: kit-defs")
	assert.Contains(t, string(data), "description: kit")
}

func TestPackageModuleRefuses(t *testing.T) {
	web := map[string][]byte{"web.yaml": []byte(defYAML("ComponentDefinition", "web"))}
	for name, tc := range map[string]struct {
		module, version string
		defs            map[string][]byte
		want            string
	}{
		"a range":            {"kit-defs", "^1.0.0", web, "not a valid semver"},
		"a bad name":         {"Kit", "1.0.0", web, "source.name"},
		"no definitions":     {"kit-defs", "1.0.0", map[string][]byte{}, "has no definitions"},
		"a duplicate":        {"kit-defs", "1.0.0", map[string][]byte{"a.yaml": web["web.yaml"], "b/web.yaml": web["web.yaml"]}, "ComponentDefinition web is defined twice"},
		"a stamped identity": {"kit-defs", "1.0.0", map[string][]byte{"web.yaml": []byte(defYAML("ComponentDefinition", "web") + "spec:\n  crate: kit\n")}, "sets crate or apiVersion"},
		"an escaping path":   {"kit-defs", "1.0.0", map[string][]byte{"../web.yaml": web["web.yaml"]}, "outside"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := PackageModule(tc.module, tc.version, nil, tc.defs)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
		})
	}
}

func TestParseModuleRefuses(t *testing.T) {
	web := &fstest.MapFile{Data: []byte(defYAML("ComponentDefinition", "web"))}
	t.Run("no module.yaml", func(t *testing.T) {
		_, err := ParseModule(fstest.MapFS{"definitions/web.yaml": web}, "kit-defs", "1.0.0")
		require.ErrorContains(t, err, "module.yaml")
	})
	t.Run("another module's name", func(t *testing.T) {
		_, err := ParseModule(fstest.MapFS{ModuleFileName: {Data: []byte(moduleYAML)}, "definitions/web.yaml": web}, "other", "1.0.0")
		require.ErrorContains(t, err, `module "kit-defs", not "other"`)
	})
}

// fetchFrom serves modules from a map keyed name@version and records the
// sources asked for.
type fetchFrom struct {
	modules map[string]*Module
	asked   []Source
	err     error
}

func (f *fetchFrom) fetch(_ context.Context, src Source) (*Module, error) {
	f.asked = append(f.asked, src)
	if f.err != nil {
		return nil, f.err
	}
	m, ok := f.modules[src.Name+"@"+src.Version]
	if !ok {
		return nil, errors.New("no such module")
	}
	return m, nil
}

func kitModule(version, revision string, names ...string) *Module {
	m := &Module{Name: "kit-defs", Version: version, Revision: revision}
	for _, n := range names {
		u, _ := unmarshalYAML([]byte(defYAML("ComponentDefinition", n)))
		m.Definitions = append(m.Definitions, u)
	}
	return m
}

func sourcedCrate() *Crate {
	file, _ := unmarshalYAML([]byte(defYAML("ComponentDefinition", "local")))
	return &Crate{Name: "kit", Version: "1.0.0", Lines: map[string]Line{
		"v1": {APIVersion: "v1", Enabled: true, Source: &Source{Name: "kit-defs", Version: "1.4.0"}},
		"v2": {APIVersion: "v2", Enabled: true, Source: &Source{Name: "kit-defs", Version: "2.3.0", Registry: "catalog"},
			Definitions: []map[string]interface{}{file}},
		"v3": {APIVersion: "v3", Enabled: false, Source: &Source{Name: "kit-defs", Version: "9.9.9"}},
		"v4": {APIVersion: "v4", Enabled: true, Definitions: []map[string]interface{}{file}},
	}}
}

func TestResolveSources(t *testing.T) {
	f := &fetchFrom{modules: map[string]*Module{
		"kit-defs@1.4.0": kitModule("1.4.0", "sha256:one", "web"),
		"kit-defs@2.3.0": kitModule("2.3.0", "sha256:two", "web", "scaler"),
	}}
	parsed := sourcedCrate()
	resolved, err := ResolveSources(context.Background(), parsed, f.fetch)
	require.NoError(t, err)

	var names []string
	for _, d := range resolved.Lines["v2"].Definitions {
		names = append(names, memberName(d))
	}
	assert.Equal(t, []string{"local", "web", "scaler"}, names)
	assert.Len(t, resolved.Lines["v1"].Definitions, 1)
	assert.Equal(t, "sha256:two", resolved.Lines["v2"].Source.Revision)
	assert.Equal(t, "sha256:one", resolved.Lines["v1"].Source.Revision)

	// A line that cannot install is not fetched; the parsed crate is untouched.
	assert.Len(t, f.asked, 2)
	assert.Len(t, parsed.Lines["v2"].Definitions, 1)
	assert.Empty(t, parsed.Lines["v2"].Source.Revision)
}

func TestResolveSourcesSkipsACrateSwitchedOff(t *testing.T) {
	f := &fetchFrom{modules: map[string]*Module{"kit-defs@9.9.9": kitModule("9.9.9", "", "web")}}
	parsed := &Crate{Name: "kit", Version: "1.0.0", Disabled: true, Lines: map[string]Line{
		"v3": {APIVersion: "v3", Enabled: true, Source: &Source{Name: "kit-defs", Version: "9.9.9"}},
	}}
	resolved, err := ResolveSources(context.Background(), parsed, f.fetch)
	require.NoError(t, err)
	assert.Empty(t, f.asked, "a crate switched off installs nothing")
	assert.Empty(t, resolved.Lines["v3"].Definitions)
}

func TestResolveSourcesRefusesANameTwiceInALine(t *testing.T) {
	f := &fetchFrom{modules: map[string]*Module{
		"kit-defs@1.4.0": kitModule("1.4.0", "", "web"),
		"kit-defs@2.3.0": kitModule("2.3.0", "", "local"),
	}}
	_, err := ResolveSources(context.Background(), sourcedCrate(), f.fetch)
	require.ErrorContains(t, err, "crate kit line v2: ComponentDefinition local is defined twice: in the line's definitions/ and in module kit-defs@2.3.0")
}

func TestResolveSourcesFailsWhenAModuleCannotBeFetched(t *testing.T) {
	f := &fetchFrom{err: errors.New("registry down")}
	_, err := ResolveSources(context.Background(), sourcedCrate(), f.fetch)
	require.ErrorContains(t, err, "crate kit line v1: fetch module kit-defs@1.4.0: registry down")
}

func TestResolveSourcesWithoutAFetcherNamesTheModule(t *testing.T) {
	_, err := ResolveSources(context.Background(), sourcedCrate(), nil)
	require.ErrorContains(t, err, "crate kit line v1 installs module kit-defs@1.4.0, which needs a registry")
}

func TestResolveSourcesLeavesACrateWithoutSourcesAlone(t *testing.T) {
	c := minimalCrateFS()
	parsed, err := ParseCrate(c)
	require.NoError(t, err)
	resolved, err := ResolveSources(context.Background(), parsed, nil)
	require.NoError(t, err)
	assert.Same(t, parsed, resolved)
}
