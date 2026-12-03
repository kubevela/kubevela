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
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/oam-dev/kubevela/pkg/crate"
)

// defkitAddon is an addon whose inline crate kit is a DefKit crate, its line
// v1 a Go package declaring the web component.
func defkitAddon() map[string]string {
	return map[string]string{
		"metadata.yaml":              "name: kit\nversion: 1.0.0\nsystem:\n  featureGates: [EnableCrateComponent]\n",
		"template.cue":               "output: {apiVersion: \"core.oam.dev/v1beta1\", kind: \"Application\", spec: components: []}\n",
		"crates/kit/_crate.cue":      "crate: \"kit\"\nversion: \"1.0.0\"\ntype: \"defkit\"\n",
		"crates/kit/go.mod":          "module example.com/kitcrate\n\ngo 1.27\n",
		"crates/kit/v1/_version.cue": "apiVersion: \"v1\"\n",
		"crates/kit/v1/web.go": `package v1

import "github.com/oam-dev/kubevela/pkg/definition/defkit"

// Web is the web component.
func Web() *defkit.ComponentDefinition {
	return defkit.NewComponent("web").Description("web")
}
`,
	}
}

func TestAnInlineDefKitCrateRendersCompiled(t *testing.T) {
	pkg, err := LoadLocalInstallPackage("kit", writeAddonDir(t, defkitAddon()))
	require.NoError(t, err, "an inline DefKit crate loads as its Go source")
	require.Len(t, pkg.InlineCrates, 1)
	require.Equal(t, crate.TypeDefKit, pkg.InlineCrates[0].Type)

	_, err = RenderInlineCrateComponents(pkg, nil, nil, "", nil, nil, nil, nil)
	assert.ErrorContains(t, err, "crate kit line v1 is DefKit Go with no compiled definitions", "vela-core never builds Go")

	compile := func(context.Context, *crate.Crate) (map[string][]byte, error) {
		return map[string][]byte{"v1/definitions/web.cue": []byte("web: {type: \"component\"}\ntemplate: output: {apiVersion: \"v1\", kind: \"ConfigMap\"}\n")}, nil
	}
	comps, err := RenderInlineCrateComponents(pkg, nil, nil, "", nil, nil, nil, NewCrateResolver(context.Background(), nil, compile))
	require.NoError(t, err)
	require.Len(t, comps, 1)
	raw, err := json.Marshal(comps[0].Properties)
	require.NoError(t, err)
	assert.Contains(t, string(raw), `"name":"kit-v1-web"`)
}

// TestLintCompilesAnInlineDefKitCrate compiles a defkit Go module, so it
// needs the Go toolchain and this checkout's module.
func TestLintCompilesAnInlineDefKitCrate(t *testing.T) {
	if testing.Short() {
		t.Skip("compiles a defkit Go module")
	}
	require.NoError(t, LintAddonDir(context.Background(), writeAddonDir(t, defkitAddon()), &bytes.Buffer{}, nil))

	broken := defkitAddon()
	broken["crates/kit/v1/web.go"] = "package v1\n\nimport \"github.com/oam-dev/kubevela/pkg/definition/defkit\"\n\n// Web does not compile.\nfunc Web() *defkit.ComponentDefinition {\n\treturn undefinedThing\n}\n"
	err := LintAddonDir(context.Background(), writeAddonDir(t, broken), &bytes.Buffer{}, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "crate kit: line v1: ")
	assert.Contains(t, err.Error(), "v1/web.go:")
}

// TestPackagingCompilesAnInlineDefKitCrate compiles a defkit Go module, so it
// needs the Go toolchain and this checkout's module.
func TestPackagingCompilesAnInlineDefKitCrate(t *testing.T) {
	if testing.Short() {
		t.Skip("compiles a defkit Go module")
	}
	src := writeAddonDir(t, defkitAddon())
	ch, err := addonChart(src, false)
	require.NoError(t, err)
	packaged := map[string]string{}
	for _, f := range ch.Files {
		packaged[f.Name] = string(f.Data)
	}
	assert.Contains(t, packaged, "crates/kit/v1/definitions/web.cue")
	assert.Contains(t, packaged["crates/kit/_crate.cue"], `type: "defkit"`, "the crate keeps its record")
	for name := range packaged {
		assert.False(t, strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "go.mod"), "no Go is packaged: %s", name)
	}
	_, err = os.Stat(filepath.Join(src, "crates", "kit", "v1", "definitions"))
	assert.True(t, os.IsNotExist(err), "the source is left as it is")

	// What vela-core installs from the packaged chart, building no Go.
	out := t.TempDir()
	for name, data := range packaged {
		p := filepath.Join(out, filepath.FromSlash(name))
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o750))
		require.NoError(t, os.WriteFile(p, []byte(data), 0o600))
	}
	pkg, err := LoadLocalInstallPackage("kit", out)
	require.NoError(t, err)
	comps, err := RenderInlineCrateComponents(pkg, nil, nil, "", nil, nil, nil, NewCrateResolver(context.Background(), nil, nil))
	require.NoError(t, err)
	raw, err := json.Marshal(comps[0].Properties)
	require.NoError(t, err)
	assert.Contains(t, string(raw), `"name":"kit-v1-web"`)
}
