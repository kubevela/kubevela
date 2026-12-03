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
	"testing/fstest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"helm.sh/helm/v3/pkg/chart/loader"

	pkgaddon "github.com/oam-dev/kubevela/pkg/addon"
	pkgcrate "github.com/oam-dev/kubevela/pkg/crate"
	"github.com/oam-dev/kubevela/pkg/utils/common"
	"github.com/oam-dev/kubevela/pkg/utils/util"
)

// pushed records what a publish pushed.
type pushed struct {
	name, version string
	archive       []byte
}

// modulePublisher publishes straight to an OCI reference with the push and
// tag check faked.
func modulePublisher(exists bool, got *pushed) *modulePublishOptions {
	return &modulePublishOptions{publish: cratePublishOptions{
		ociRef: "oci://registry.example.com/modules",
		push: func(_ context.Context, _ pkgaddon.Registry, name, version string, archive []byte) error {
			*got = pushed{name: name, version: version, archive: archive}
			return nil
		},
		tagExists: func(context.Context, pkgaddon.Registry, string, string) (bool, error) { return exists, nil },
	}}
}

// publishedModule reads a pushed archive back as a render would.
func publishedModule(t *testing.T, got pushed) *pkgcrate.Module {
	t.Helper()
	files, err := loader.LoadArchiveFiles(bytes.NewReader(got.archive))
	require.NoError(t, err)
	fsys := fstest.MapFS{}
	for _, f := range files {
		fsys[f.Name] = &fstest.MapFile{Data: f.Data}
	}
	m, err := pkgcrate.ParseModule(fsys, got.name, got.version)
	require.NoError(t, err)
	return m
}

// generatedModule reads a gen-module output directory as the definitions of
// a module named name.
func generatedModule(t *testing.T, dir, name string) *pkgcrate.Module {
	t.Helper()
	fsys := fstest.MapFS{pkgcrate.ModuleFileName: {Data: []byte("metadata:\n  name: " + name + "\n")}}
	require.NoError(t, filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		data, err := os.ReadFile(p)
		fsys["definitions/"+filepath.ToSlash(rel)] = &fstest.MapFile{Data: data}
		return err
	}))
	m, err := pkgcrate.ParseModule(fsys, name, "0.0.0")
	require.NoError(t, err)
	return m
}

func writeFiles(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for rel, content := range files {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o750))
		require.NoError(t, os.WriteFile(p, []byte(content), 0o600))
	}
	return dir
}

const publishWebCUE = `web: {
	type: "component"
	attributes: workload: definition: {apiVersion: "apps/v1", kind: "Deployment"}
}
template: output: {apiVersion: "apps/v1", kind: "Deployment"}
`

func TestPublishModuleFromACUEDirectory(t *testing.T) {
	dir := writeFiles(t, map[string]string{
		"module.yaml":             "apiVersion: core.oam.dev/v1beta1\nkind: DefinitionModule\nmetadata:\n  name: kit-defs\n",
		"components/web.cue":      publishWebCUE,
		"components/web_test.cue": "tests: {}",
		"traits/scaler.yaml":      "apiVersion: core.oam.dev/v1beta1\nkind: TraitDefinition\nmetadata:\n  name: scaler\n",
		"README.md":               "not a definition",
	})
	var got pushed
	o := modulePublisher(false, &got)
	o.dir, o.version = dir, "2.3.0"
	var out bytes.Buffer
	require.NoError(t, o.run(context.Background(), nil, &out))
	assert.Contains(t, out.String(), "Published registry.example.com/modules/kit-defs:2.3.0")
	assert.Equal(t, "kit-defs", got.name)
	assert.Equal(t, "2.3.0", got.version)

	m := publishedModule(t, got)
	require.Len(t, m.Definitions, 2)
	assert.Equal(t, "ComponentDefinition", m.Definitions[0]["kind"])
	assert.Equal(t, "TraitDefinition", m.Definitions[1]["kind"])
}

func TestPublishModuleRefuses(t *testing.T) {
	web := map[string]string{"components/web.cue": publishWebCUE}
	t.Run("without a name", func(t *testing.T) {
		o := modulePublisher(false, &pushed{})
		o.dir, o.version = writeFiles(t, web), "1.0.0"
		require.ErrorContains(t, o.run(context.Background(), nil, &bytes.Buffer{}), "--name")
	})
	t.Run("without a version", func(t *testing.T) {
		o := modulePublisher(false, &pushed{})
		o.dir, o.name = writeFiles(t, web), "kit-defs"
		require.ErrorContains(t, o.run(context.Background(), nil, &bytes.Buffer{}), "--version")
	})
	t.Run("a published version", func(t *testing.T) {
		o := modulePublisher(true, &pushed{})
		o.dir, o.name, o.version = writeFiles(t, web), "kit-defs", "1.0.0"
		require.ErrorContains(t, o.run(context.Background(), nil, &bytes.Buffer{}), "already published; publish a new --version")
	})
	t.Run("a directory with no definitions", func(t *testing.T) {
		o := modulePublisher(false, &pushed{})
		o.dir, o.name, o.version = writeFiles(t, map[string]string{"README.md": "x"}), "kit-defs", "1.0.0"
		require.ErrorContains(t, o.run(context.Background(), nil, &bytes.Buffer{}), "has no definitions")
	})
}

func TestPublishModuleDryRunPushesNothing(t *testing.T) {
	got := pushed{}
	o := modulePublisher(false, &got)
	o.dir, o.name, o.version = writeFiles(t, map[string]string{"web.cue": publishWebCUE}), "kit-defs", "1.0.0"
	o.publish.dryRun = true
	var out bytes.Buffer
	require.NoError(t, o.run(context.Background(), nil, &out))
	assert.Contains(t, out.String(), "Would publish registry.example.com/modules/kit-defs:1.0.0")
	assert.Contains(t, out.String(), "crates.oam.dev/definitions: ComponentDefinition/web")
	assert.Nil(t, got.archive)
}

// TestPublishModuleFromAGoModuleMatchesGenModule compiles a defkit Go module
// both ways, so it needs the Go toolchain and this checkout's module.
func TestPublishModuleFromAGoModuleMatchesGenModule(t *testing.T) {
	if testing.Short() {
		t.Skip("compiles a Go definition module")
	}
	dir := writeFiles(t, map[string]string{
		"go.mod":      "module example.com/kitdefs\n\ngo 1.27\n",
		"module.yaml": "apiVersion: core.oam.dev/v1beta1\nkind: DefinitionModule\nmetadata:\n  name: kit-defs\n",
		"defs/web.go": `package defs

import "github.com/oam-dev/kubevela/pkg/definition/defkit"

// Web is a web service.
func Web() *defkit.ComponentDefinition {
	return defkit.NewComponent("web").Description("web")
}
`,
	})
	genDir := filepath.Join(t.TempDir(), "gen")
	var buf bytes.Buffer
	streams := util.IOStreams{In: os.Stdin, Out: &buf, ErrOut: &buf}
	cmd := NewDefinitionGenModuleCommand(common.Args{}, streams)
	cmd.SetArgs([]string{dir, "-o", genDir})
	require.NoError(t, cmd.Execute(), buf.String())

	var got pushed
	o := modulePublisher(false, &got)
	o.dir, o.version = dir, "1.0.0"
	require.NoError(t, o.run(context.Background(), nil, &bytes.Buffer{}))

	published := publishedModule(t, got)
	assert.Equal(t, "kit-defs", got.name)
	assert.Equal(t, generatedModule(t, genDir, "kit-defs").Definitions, published.Definitions)
}
