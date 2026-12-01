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
	"os"
	"path/filepath"
	"testing"

	"github.com/oam-dev/kubevela/pkg/crate"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func writeAddonDir(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "kit")
	for name, data := range files {
		p := filepath.Join(dir, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
		require.NoError(t, os.WriteFile(p, []byte(data), 0o600))
	}
	return dir
}

func TestLintAddonDir(t *testing.T) {
	importing := map[string]string{
		"metadata.yaml":       "name: kit\nversion: 1.0.0\n",
		"template.cue":        "output: {apiVersion: \"core.oam.dev/v1beta1\", kind: \"Application\", spec: components: []}\n",
		"crates/_imports.cue": "imports: [{crate: \"widget-kit\", sources: [{registry: \"crates\", version: \"1.0.0\"}]}]\n",
	}

	t.Run("an error finding refuses the addon", func(t *testing.T) {
		var out bytes.Buffer
		err := LintAddonDir(context.Background(), writeAddonDir(t, importing), &out, nil)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "addon kit fails its lint")
		assert.Contains(t, err.Error(), "metadata.yaml: system.featureGates: the addon imports crates")
	})
	t.Run("a clean addon passes quietly", func(t *testing.T) {
		files := map[string]string{}
		for k, v := range importing {
			files[k] = v
		}
		files["metadata.yaml"] = "name: kit\nversion: 1.0.0\nsystem:\n  featureGates: [EnableCrateComponent]\n"
		var out bytes.Buffer
		require.NoError(t, LintAddonDir(context.Background(), writeAddonDir(t, files), &out, nil))
		assert.Empty(t, out.String())
	})
	t.Run("a warning is printed and passes", func(t *testing.T) {
		files := map[string]string{
			"metadata.yaml": "name: kit\nversion: 1.0.0\nsystem:\n  vela: \">=1.12.0\"\n",
			"template.cue":  "output: {apiVersion: \"core.oam.dev/v1beta1\", kind: \"Application\", spec: components: []}\n",
			"parameter.cue": "parameter: {extras: *false | bool}\n",
			"metadata.cue":  "scenarios: extras: {when: parameter.extras, example: parameter: extras: true}\n",
		}
		var out bytes.Buffer
		require.NoError(t, LintAddonDir(context.Background(), writeAddonDir(t, files), &out, nil))
		assert.Contains(t, out.String(), "warning: ")
	})
	t.Run("a directory that is not an addon", func(t *testing.T) {
		require.Error(t, LintAddonDir(context.Background(), t.TempDir(), &bytes.Buffer{}, nil))
	})
}

func TestPushLintsAnAddonDirectory(t *testing.T) {
	dir := writeAddonDir(t, map[string]string{
		"metadata.yaml":       "name: kit\nversion: 1.0.0\n",
		"template.cue":        "output: {apiVersion: \"core.oam.dev/v1beta1\", kind: \"Application\", spec: components: []}\n",
		"crates/_imports.cue": "imports: [{crate: \"widget-kit\", sources: [{registry: \"crates\", version: \"1.0.0\"}]}]\n",
	})
	pushed := false
	p := &PushCmd{RepoName: "oci://registry.example.com/addons", ChartName: dir,
		ociPushFn: func(context.Context, *HelmSource, bool) error { pushed = true; return nil }}
	err := p.Push(context.Background())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "fails its lint")
	assert.False(t, pushed)
}

func TestPushSkipLint(t *testing.T) {
	dir := writeAddonDir(t, map[string]string{
		"metadata.yaml":       "name: kit\nversion: 1.0.0\n",
		"template.cue":        "output: {apiVersion: \"core.oam.dev/v1beta1\", kind: \"Application\", spec: components: []}\n",
		"crates/_imports.cue": "imports: [{crate: \"widget-kit\", sources: [{registry: \"crates\", version: \"1.0.0\"}]}]\n",
	})
	pushed := false
	p := &PushCmd{RepoName: "oci://registry.example.com/addons", ChartName: dir, SkipLint: true,
		ociPushFn: func(context.Context, *HelmSource, bool) error { pushed = true; return nil }}
	require.NoError(t, p.Push(context.Background()))
	assert.True(t, pushed)
}

func TestLintAddonDirFetchesTheModulesCrateLinesName(t *testing.T) {
	files := map[string]string{
		"metadata.yaml":              "name: kit\nversion: 1.0.0\n",
		"template.cue":               "output: {apiVersion: \"core.oam.dev/v1beta1\", kind: \"Application\", spec: components: []}\n",
		"crates/kit/_crate.cue":      "crate: \"kit\"\nversion: \"1.0.0\"\n",
		"crates/kit/v2/_version.cue": "apiVersion: \"v2\"\nsource: {name: \"kit-defs\", version: \"2.3.0\"}\n",
		"crates/_imports.cue":        "imports: [{crate: \"micro\", sources: [{name: \"micro-defs\", version: \"1.0.0\", apiLine: \"v1\"}]}]\n",
	}
	t.Run("without a registry it names the module", func(t *testing.T) {
		err := LintAddonDir(context.Background(), writeAddonDir(t, files), &bytes.Buffer{}, nil)
		require.ErrorContains(t, err, "installs module kit-defs@2.3.0")
	})
	t.Run("with one it reads every module", func(t *testing.T) {
		var asked []crate.Source
		require.NoError(t, LintAddonDir(context.Background(), writeAddonDir(t, files), &bytes.Buffer{}, fetchMicroservice(&asked)))
		assert.ElementsMatch(t, []crate.Source{{Name: "kit-defs", Version: "2.3.0"}, {Name: "micro-defs", Version: "1.0.0"}}, asked)
	})
}
