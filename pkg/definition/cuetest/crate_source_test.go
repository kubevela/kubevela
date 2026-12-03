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
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/oam-dev/kubevela/pkg/crate"
)

const tagDef = "tag: {type: \"trait\", attributes: appliesToWorkloads: [\"*\"]}\ntemplate: {patch: {}, parameter: {}}\n"

// sourcedCrateDir is a crate whose v1 ships a file and whose v2 names a module.
func sourcedCrateDir(t *testing.T) string {
	dir := t.TempDir()
	write(t, dir, "_crate.cue", "crate: \"kit\"\nversion: \"1.0.0\"\n")
	write(t, dir, "v1/_version.cue", "apiVersion: \"v1\"\n")
	write(t, dir, "v1/definitions/tag.cue", tagDef)
	write(t, dir, "v2/_version.cue", "apiVersion: \"v2\"\nsource: {name: \"kit-defs\", version: \"2.3.0\"}\n")
	return dir
}

// withModules serves kit-defs from fetch for the length of the test.
func withModules(t *testing.T, fetch crate.ModuleFetcher) {
	previous := Modules
	Modules = fetch
	t.Cleanup(func() { Modules = previous })
}

func kitDefs(_ context.Context, src crate.Source) (*crate.Module, error) {
	return &crate.Module{Name: src.Name, Version: src.Version, Definitions: []map[string]interface{}{{
		"apiVersion": "core.oam.dev/v1beta1", "kind": "TraitDefinition",
		"metadata": map[string]interface{}{"name": "scale"},
		"spec":     map[string]interface{}{"schematic": map[string]interface{}{"cue": map[string]interface{}{"template": "patch: {}\nparameter: {}\n"}}},
	}}}, nil
}

func TestRenderCrateInstallsALineModule(t *testing.T) {
	withModules(t, kitDefs)
	rendered, err := RenderCrate(sourcedCrateDir(t), CrateInput{})
	require.NoError(t, err)
	require.Equal(t, []string{"kit-v1-tag", "kit-v2-scale"}, sortedKeys(rendered.Definitions["TraitDefinition"]))
}

func TestOfflineRefusesALineModuleByName(t *testing.T) {
	withModules(t, nil)
	_, err := RenderCrate(sourcedCrateDir(t), CrateInput{})
	require.ErrorContains(t, err, "line v2 installs module kit-defs@2.3.0")
}

func TestALineModuleIsCheckedLikeTheLinesFiles(t *testing.T) {
	withModules(t, kitDefs)
	suites, err := Load(sourcedCrateDir(t))
	require.NoError(t, err)
	require.Len(t, suites, 1)
	require.NoError(t, suites[0].Err)
	got := map[string][]string{}
	for _, c := range suites[0].Cases {
		got[c.Name] = c.Run()
	}
	require.Contains(t, got, "line v2 installs under default parameters")
	require.Empty(t, got["line v2 installs under default parameters"])
}
