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

// defkitCrateDir writes a DefKit crate whose line v1 is a Go package
// declaring the web component.
func defkitCrateDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	write(t, dir, "_crate.cue", "crate: \"kit\"\nversion: \"1.0.0\"\ntype: \"defkit\"\n")
	write(t, dir, "go.mod", "module example.com/kitcrate\n\ngo 1.27\n")
	write(t, dir, "v1/_version.cue", "apiVersion: \"v1\"\n")
	write(t, dir, "v1/web.go", `package v1

import "github.com/oam-dev/kubevela/pkg/definition/defkit"

// Web is the web component.
func Web() *defkit.ComponentDefinition {
	return defkit.NewComponent("web").Description("web")
}
`)
	write(t, dir, "v1/web_test.cue", `import "vela/test"

renders: test.#CrateRender & {
	crate: ".."
	expect: definitions: ComponentDefinition: "kit-v1-web": spec: {crate: "kit", apiVersion: "v1"}
}
`)
	return dir
}

func runAll(t *testing.T, dir string) map[string][]string {
	t.Helper()
	suites, err := Load(dir)
	require.NoError(t, err)
	got := map[string][]string{}
	for _, s := range suites {
		require.NoError(t, s.Err, s.File)
		for _, c := range s.Cases {
			got[c.Name] = c.Run()
		}
	}
	return got
}

func TestADefKitCrateIsTestedCompiled(t *testing.T) {
	defer func(old crate.DefKitCompiler) { DefKit = old }(DefKit)
	DefKit = func(_ context.Context, c *crate.Crate) (map[string][]byte, error) {
		return map[string][]byte{"v1/definitions/web.cue": []byte("web: {type: \"component\"}\ntemplate: output: {apiVersion: \"v1\", kind: \"ConfigMap\"}\n")}, nil
	}
	require.Equal(t, map[string][]string{
		"line v1 installs under default parameters": nil,
		"renders": nil,
	}, runAll(t, defkitCrateDir(t)))
}

// TestADefKitCrateCompilesOnThisMachine compiles a defkit Go module, so it
// needs the Go toolchain and this checkout's module.
func TestADefKitCrateCompilesOnThisMachine(t *testing.T) {
	if testing.Short() {
		t.Skip("compiles a defkit Go module")
	}
	require.Equal(t, map[string][]string{
		"line v1 installs under default parameters": nil,
		"renders": nil,
	}, runAll(t, defkitCrateDir(t)))
}
