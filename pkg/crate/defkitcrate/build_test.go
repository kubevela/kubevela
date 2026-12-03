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

package defkitcrate

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/oam-dev/kubevela/pkg/crate"
	"github.com/oam-dev/kubevela/pkg/definition/goloader"
)

// goComponent is a defkit Go file in package pkg declaring component name.
func goComponent(pkg, fn, name string) string {
	return "package " + pkg + `

import "github.com/oam-dev/kubevela/pkg/definition/defkit"

// ` + fn + ` is the ` + name + ` component.
func ` + fn + `() *defkit.ComponentDefinition {
	return defkit.NewComponent("` + name + `").Description("` + name + `")
}
`
}

const scalerYAML = `apiVersion: core.oam.dev/v1beta1
kind: TraitDefinition
metadata:
  name: scaler
spec:
  schematic:
    cue:
      template: "patch: {}"
`

// kitCrate is a DefKit crate of two lines, v1 with a hand-written trait
// beside its Go, and v2 with Go only.
func kitCrate() map[string]string {
	return map[string]string{
		"_crate.cue":                  "crate: \"kit\"\nversion: \"1.0.0\"\ntype: \"defkit\"\n",
		"go.mod":                      "module example.com/kitcrate\n\ngo 1.27\n",
		"v1/_version.cue":             "apiVersion: \"v1\"\n",
		"v1/web.go":                   goComponent("v1", "Web", "web"),
		"v1/definitions/scaler.yaml":  scalerYAML,
		"v1/auxiliary/namespace.yaml": "apiVersion: v1\nkind: Namespace\nmetadata:\n  name: kit\n",
		"v2/_version.cue":             "apiVersion: \"v2\"\n",
		"v2/web.go":                   goComponent("v2", "Web", "web"),
		"v2/worker.go":                goComponent("v2", "Worker", "worker"),
	}
}

func writeTree(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "kit")
	for rel, content := range files {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o750))
		require.NoError(t, os.WriteFile(p, []byte(content), 0o600))
	}
	return dir
}

func TestCompileNeedsAGoMod(t *testing.T) {
	files := kitCrate()
	delete(files, "go.mod")
	_, err := CompileDir(context.Background(), writeTree(t, files))
	assert.ErrorContains(t, err, "a DefKit crate needs a go.mod at its root")
	_, err = Compile(context.Background(), []byte("not an archive"))
	assert.ErrorContains(t, err, "read DefKit source")
}

// TestCompileEachLine compiles a defkit Go module, so it needs the Go
// toolchain and this checkout's module.
func TestCompileEachLine(t *testing.T) {
	if testing.Short() {
		t.Skip("compiles a defkit Go module")
	}
	ctx := context.Background()
	src := writeTree(t, kitCrate())
	parsed, err := crate.ParseCrateDir(src)
	require.NoError(t, err)

	t.Run("each Go line resolves to what gen-module compiles", func(t *testing.T) {
		resolved, err := crate.ResolveDefKit(ctx, parsed, Local())
		require.NoError(t, err)
		assert.Len(t, resolved.Lines["v1"].Definitions, 2)
		assert.Len(t, resolved.Lines["v2"].Definitions, 2)

		files, err := Local()(ctx, parsed)
		require.NoError(t, err)
		var paths []string
		for p := range files {
			paths = append(paths, p)
		}
		sort.Strings(paths)
		assert.Equal(t, []string{"v1/definitions/web.cue", "v2/definitions/web.cue", "v2/definitions/worker.cue"}, paths)

		module, err := goloader.LoadModule(ctx, filepath.Join(src, "v2"), goloader.DefaultModuleLoadOptions())
		require.NoError(t, err)
		want := map[string]string{}
		for _, r := range module.Definitions {
			require.NoError(t, r.Error)
			want["v2/definitions/"+r.Definition.Name+".cue"] = r.CUE
		}
		got := map[string]string{}
		for p, data := range files {
			if strings.HasPrefix(p, "v2/") {
				got[p] = string(data)
			}
		}
		assert.Equal(t, want, got)
	})

	t.Run("a name the line already defines refuses", func(t *testing.T) {
		files := kitCrate()
		files["v1/definitions/web.yaml"] = "apiVersion: core.oam.dev/v1beta1\nkind: ComponentDefinition\nmetadata:\n  name: web\n"
		dup, err := crate.ParseCrateDir(writeTree(t, files))
		require.NoError(t, err)
		_, err = crate.ResolveDefKit(ctx, dup, Local())
		assert.ErrorContains(t, err, "crate kit line v1: ComponentDefinition web is defined twice")
	})

	t.Run("Build writes an ordinary CUE crate that vela-core installs as it is", func(t *testing.T) {
		dir, written, cleanup, err := BuildTemp(ctx, src)
		require.NoError(t, err)
		defer cleanup()
		assert.Equal(t, []string{"v1/definitions/web.cue", "v2/definitions/web.cue", "v2/definitions/worker.cue"}, written)
		var left []string
		require.NoError(t, filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				rel, _ := filepath.Rel(dir, p)
				left = append(left, filepath.ToSlash(rel))
			}
			return err
		}))
		assert.ElementsMatch(t, []string{"_crate.cue", "v1/_version.cue", "v1/auxiliary/namespace.yaml", "v1/definitions/scaler.yaml",
			"v1/definitions/web.cue", "v2/_version.cue", "v2/definitions/web.cue", "v2/definitions/worker.cue"}, left, "no Go is left")

		built, err := crate.ParseCrateDir(dir)
		require.NoError(t, err)
		assert.Equal(t, crate.TypeDefKit, built.Type, "_crate.cue keeps the record")
		got, err := crate.ResolveDefKit(ctx, built, nil)
		require.NoError(t, err, "with nothing to compile, the built crate installs")
		assert.Len(t, got.Lines["v2"].Definitions, 2)
		_, err = os.Stat(filepath.Join(src, "v2", "web.go"))
		assert.NoError(t, err, "the source is left as it is")
	})

	t.Run("Build leaves a CUE crate where it is", func(t *testing.T) {
		files := map[string]string{"_crate.cue": "crate: \"plain\"\nversion: \"1.0.0\"\n", "v1/_version.cue": "apiVersion: \"v1\"\n",
			"v1/definitions/scaler.yaml": scalerYAML}
		plain := writeTree(t, files)
		dir, written, cleanup, err := BuildTemp(ctx, plain)
		require.NoError(t, err)
		defer cleanup()
		assert.Equal(t, plain, dir)
		assert.Empty(t, written)
	})

	t.Run("a name the line already defines refuses the build", func(t *testing.T) {
		files := kitCrate()
		files["v1/definitions/web.yaml"] = "apiVersion: core.oam.dev/v1beta1\nkind: ComponentDefinition\nmetadata:\n  name: web\n"
		_, _, _, err := BuildTemp(ctx, writeTree(t, files))
		assert.ErrorContains(t, err, "crate kit line v1: ComponentDefinition web is defined twice")
	})

	t.Run("a compile error names the line and file", func(t *testing.T) {
		files := kitCrate()
		files["v2/broken.go"] = "package v2\n\nimport \"github.com/oam-dev/kubevela/pkg/definition/defkit\"\n\n// Broken does not compile.\nfunc Broken() *defkit.ComponentDefinition {\n\treturn undefinedThing\n}\n"
		broken, err := crate.ParseCrateDir(writeTree(t, files))
		require.NoError(t, err)
		_, err = crate.ResolveDefKit(ctx, broken, Local())
		require.Error(t, err)
		assert.Contains(t, err.Error(), "crate kit: line v2: ")
		assert.Contains(t, err.Error(), "v2/broken.go:")
	})
}
