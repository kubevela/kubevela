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
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"helm.sh/helm/v3/pkg/chart/loader"
)

// addonSource copies the example-legacy addon into a temp dir, with the
// given Chart.yaml, or none when chartYAML is empty.
func addonSource(t *testing.T, chartYAML string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "example-legacy")
	require.NoError(t, os.CopyFS(dir, os.DirFS("testdata/example-legacy")))
	require.NoError(t, os.Remove(filepath.Join(dir, "Chart.yaml")))
	if chartYAML != "" {
		require.NoError(t, os.WriteFile(filepath.Join(dir, "Chart.yaml"), []byte(chartYAML), 0o600))
	}
	return dir
}

// snapshot is every file under dir with its content.
func snapshot(t *testing.T, dir string) map[string]string {
	t.Helper()
	files := map[string]string{}
	require.NoError(t, filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(filepath.Clean(p))
		files[p] = string(b)
		return err
	}))
	return files
}

const staleChart = "apiVersion: v2\nname: example-legacy\nversion: 0.0.1\ndescription: stale\n"

func TestPackageAddonLeavesTheSourceAlone(t *testing.T) {
	for name, chartYAML := range map[string]string{"no Chart.yaml": "", "a stale Chart.yaml": staleChart} {
		t.Run(name, func(t *testing.T) {
			src := addonSource(t, chartYAML)
			before := snapshot(t, src)
			t.Chdir(t.TempDir())

			archive, err := PackageAddon(src)
			require.NoError(t, err)
			require.Equal(t, before, snapshot(t, src))

			ch, err := loader.Load(archive)
			require.NoError(t, err)
			require.Equal(t, "1.0.1", ch.Metadata.Version, "the chart metadata comes from metadata.yaml")
			require.Equal(t, "library", ch.Metadata.Type)
		})
	}
}

func TestAddonChart(t *testing.T) {
	t.Run("metadata.yaml replaces a stale Chart.yaml without writing it", func(t *testing.T) {
		src := addonSource(t, staleChart)
		before := snapshot(t, src)
		ch, err := addonChart(src, false)
		require.NoError(t, err)
		require.Equal(t, "1.0.1", ch.Metadata.Version)
		require.Equal(t, before, snapshot(t, src))
	})

	t.Run("a kept Chart.yaml is used as written", func(t *testing.T) {
		src := addonSource(t, staleChart)
		ch, err := addonChart(src, true)
		require.NoError(t, err)
		require.Equal(t, "0.0.1", ch.Metadata.Version)
	})

	t.Run("keeping asks for a Chart.yaml only if there is one", func(t *testing.T) {
		src := addonSource(t, "")
		ch, err := addonChart(src, true)
		require.NoError(t, err)
		require.Equal(t, "1.0.1", ch.Metadata.Version)
		require.NoFileExists(t, filepath.Join(src, "Chart.yaml"))
	})

	t.Run("a packaged chart is loaded as it is", func(t *testing.T) {
		ch, err := addonChart("testdata/charts/sample-1.0.1.tgz", false)
		require.NoError(t, err)
		require.Equal(t, "1.0.1", ch.Metadata.Version)
	})
}

func TestPushOCILeavesTheSourceAlone(t *testing.T) {
	src := addonSource(t, "")
	before := snapshot(t, src)
	p := &PushCmd{ChartName: src}
	err := p.pushOCI(&HelmSource{URL: "oci://127.0.0.1:1/addon"})
	require.ErrorContains(t, err, "failed to push OCI addon")
	require.Equal(t, before, snapshot(t, src))
}

func TestAddonChartLeavesOutTests(t *testing.T) {
	for name, keep := range map[string]bool{"a generated Chart.yaml": false, "a kept Chart.yaml": true} {
		t.Run(name, func(t *testing.T) {
			src := addonSource(t, staleChart)
			for _, f := range []string{
				"addon_test.cue",
				"tests/scenarios_test.cue",
				"tests/fixtures/app.yaml",
				"crates/kit/kit_test.cue",
				"crates/kit/v1/definitions/tag_test.cue",
				"crates/kit/tests/lines_test.cue",
				"crates/kit/tests/fixtures/app.yaml",
			} {
				require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(src, f)), 0o750))
				require.NoError(t, os.WriteFile(filepath.Join(src, f), []byte("import \"vela/test\"\n"), 0o600))
			}
			require.NoError(t, os.WriteFile(filepath.Join(src, "crates", "kit", "_crate.cue"), []byte("crate: \"kit\"\n"), 0o600))
			require.NoError(t, os.WriteFile(filepath.Join(src, "crates", "kit", "v1", "definitions", "tag.cue"), []byte("tag: {}\n"), 0o600))
			require.NoError(t, os.MkdirAll(filepath.Join(src, "resources", "tests"), 0o750))
			require.NoError(t, os.WriteFile(filepath.Join(src, "resources", "tests", "kept.yaml"), []byte("kind: ConfigMap\n"), 0o600))

			ch, err := addonChart(src, keep)
			require.NoError(t, err)
			var names []string
			for _, f := range ch.Raw {
				names = append(names, f.Name)
			}
			require.Contains(t, names, "crates/kit/_crate.cue")
			require.Contains(t, names, "crates/kit/v1/definitions/tag.cue")
			require.Contains(t, names, "resources/tests/kept.yaml", "only a top-level tests folder is left out")
			for _, n := range names {
				require.NotContains(t, n, "_test.cue")
				require.False(t, strings.HasPrefix(n, "tests/"), n)
				require.False(t, strings.HasPrefix(n, "crates/kit/tests/"), n)
			}
		})
	}
}
