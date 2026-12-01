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

package cli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	pkgcrate "github.com/oam-dev/kubevela/pkg/crate"
	"github.com/oam-dev/kubevela/pkg/crate/defkitcrate"
)

// TestCrateInitScaffoldsExpectedFiles verifies the command writes the full
// mandatory file set with the crate name pre-filled.
func TestCrateInitScaffoldsExpectedFiles(t *testing.T) {
	tmp := t.TempDir()
	o := &crateInitOptions{name: "s3", path: tmp}
	require.NoError(t, o.run(&bytes.Buffer{}))

	root := filepath.Join(tmp, "s3")
	for _, rel := range []string{
		"_crate.cue",
		"README.md",
		"v1/_version.cue",
		"v1/definitions/example.cue",
	} {
		_, err := os.Stat(filepath.Join(root, rel))
		assert.NoError(t, err, "expected scaffolded file %s", rel)
	}

	// auxiliary/ and v1/auxiliary/ are created empty; README.md documents
	// what goes in each rather than a placeholder object living there.
	for _, dir := range []string{"auxiliary", "v1/auxiliary"} {
		info, err := os.Stat(filepath.Join(root, dir))
		require.NoError(t, err, "expected empty directory %s", dir)
		assert.True(t, info.IsDir())
		entries, err := os.ReadDir(filepath.Join(root, dir))
		require.NoError(t, err)
		assert.Empty(t, entries, "%s should be created empty", dir)
	}

	crateCUE, err := os.ReadFile(filepath.Join(root, "_crate.cue"))
	require.NoError(t, err)
	assert.Contains(t, string(crateCUE), `crate:`)
	assert.Contains(t, string(crateCUE), `"s3"`)

	readme, err := os.ReadFile(filepath.Join(root, "README.md"))
	require.NoError(t, err)
	assert.Contains(t, string(readme), "s3", "the crate name is substituted into the README")
	assert.Contains(t, string(readme), "auxiliary/", "the README explains the auxiliary folders")
	assert.Contains(t, string(readme), "+kstatus=exclude", "the README explains how a tier waits for its objects")
}

// TestCrateInitNonEmptyDirFails refuses to write into an existing non-empty
// directory, with no override.
func TestCrateInitNonEmptyDirFails(t *testing.T) {
	tmp := t.TempDir()
	target := filepath.Join(tmp, "s3")
	require.NoError(t, os.MkdirAll(target, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(target, "existing.txt"), []byte("keep"), 0o644))

	o := &crateInitOptions{name: "s3", path: tmp}
	err := o.run(&bytes.Buffer{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "already exists")

	// The pre-existing file is untouched.
	data, readErr := os.ReadFile(filepath.Join(target, "existing.txt"))
	require.NoError(t, readErr)
	assert.Equal(t, "keep", string(data))
}

// TestCrateInitInvalidName rejects a name that is not a DNS-1123 label.
func TestCrateInitInvalidName(t *testing.T) {
	tmp := t.TempDir()
	o := &crateInitOptions{name: "S3_Bad", path: tmp}
	err := o.run(&bytes.Buffer{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid crate name")
}

func TestCrateInitScaffoldsADefKitCrate(t *testing.T) {
	tmp := t.TempDir()
	o := &crateInitOptions{name: "web-kit", path: tmp, typ: pkgcrate.TypeDefKit}
	var out bytes.Buffer
	require.NoError(t, o.run(&out))
	assert.Contains(t, out.String(), "vela def test")

	root := filepath.Join(tmp, "web-kit")
	var files []string
	require.NoError(t, filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			rel, _ := filepath.Rel(root, p)
			files = append(files, filepath.ToSlash(rel))
		}
		return err
	}))
	assert.ElementsMatch(t, []string{"_crate.cue", "go.mod", "v1/_version.cue", "v1/web-kit.go"}, files)
	goMod, err := os.ReadFile(filepath.Join(root, "go.mod"))
	require.NoError(t, err)
	assert.Contains(t, string(goMod), "module example.com/web-kit\n")

	parsed, err := pkgcrate.ParseCrateDir(root)
	require.NoError(t, err)
	assert.Equal(t, pkgcrate.TypeDefKit, parsed.Type)
	assert.Equal(t, "v1", parsed.Lines["v1"].GoPackage)

	assert.ErrorContains(t, (&crateInitOptions{name: "x", path: tmp, typ: "helm"}).run(&bytes.Buffer{}), "--type must be cue or defkit")
}

// TestCrateInitDefKitScaffoldCompiles compiles the scaffold's Go line, so it
// needs the Go toolchain and this checkout's module.
func TestCrateInitDefKitScaffoldCompiles(t *testing.T) {
	if testing.Short() {
		t.Skip("compiles a defkit Go module")
	}
	tmp := t.TempDir()
	require.NoError(t, (&crateInitOptions{name: "web-kit", path: tmp, typ: pkgcrate.TypeDefKit}).run(&bytes.Buffer{}))
	parsed, err := pkgcrate.ParseCrateDir(filepath.Join(tmp, "web-kit"))
	require.NoError(t, err)
	resolved, err := pkgcrate.ResolveDefKit(context.Background(), parsed, defkitcrate.Local())
	require.NoError(t, err)
	require.Len(t, resolved.Lines["v1"].Definitions, 1)
	assert.Equal(t, "web-kit", resolved.Lines["v1"].Definitions[0]["metadata"].(map[string]interface{})["name"])
}
