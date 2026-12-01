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
	"io/fs"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const widgetYAML = "apiVersion: core.oam.dev/v1beta1\nkind: ComponentDefinition\nmetadata:\n  name: widget\n"

// sourceCrateFS is a crate whose line v2 names a module and whose line v1
// ships files.
func sourceCrateFS(v2 string, extra map[string]string) fstest.MapFS {
	fsys := fstest.MapFS{
		"_crate.cue":                 {Data: []byte("crate: \"kit\"\nversion: \"1.0.0\"\n")},
		"v1/_version.cue":            {Data: []byte("apiVersion: \"v1\"\n")},
		"v1/definitions/widget.yaml": {Data: []byte(widgetYAML)},
		"v2/_version.cue":            {Data: []byte(v2)},
	}
	for k, v := range extra {
		fsys[k] = &fstest.MapFile{Data: []byte(v)}
	}
	return fsys
}

func TestParseLineSource(t *testing.T) {
	t.Run("a line naming a module needs no definitions", func(t *testing.T) {
		parsed, err := ParseCrate(sourceCrateFS(`apiVersion: "v2"
source: {
	name:     "kit-defs"
	version:  "2.3.0"
	registry: "catalog"
}
`, nil))
		require.NoError(t, err)
		v2 := parsed.Lines["v2"]
		require.NotNil(t, v2.Source)
		assert.Equal(t, Source{Name: "kit-defs", Version: "2.3.0", Registry: "catalog"}, *v2.Source)
		assert.Empty(t, v2.Definitions)
		assert.Nil(t, parsed.Lines["v1"].Source)
	})

	t.Run("registry is optional", func(t *testing.T) {
		parsed, err := ParseCrate(sourceCrateFS("apiVersion: \"v2\"\nsource: {name: \"kit-defs\", version: \"2.3.0\"}\n", nil))
		require.NoError(t, err)
		assert.Equal(t, Source{Name: "kit-defs", Version: "2.3.0"}, *parsed.Lines["v2"].Source)
	})

	t.Run("a line may name a module and ship files", func(t *testing.T) {
		parsed, err := ParseCrate(sourceCrateFS("apiVersion: \"v2\"\nsource: {name: \"kit-defs\", version: \"2.3.0\"}\n",
			map[string]string{"v2/definitions/widget.yaml": widgetYAML}))
		require.NoError(t, err)
		assert.Len(t, parsed.Lines["v2"].Definitions, 1)
		assert.NotNil(t, parsed.Lines["v2"].Source)
	})

	t.Run("an empty definitions folder is fine beside a module", func(t *testing.T) {
		fsys := sourceCrateFS("apiVersion: \"v2\"\nsource: {name: \"kit-defs\", version: \"2.3.0\"}\n", nil)
		fsys["v2/definitions"] = &fstest.MapFile{Mode: fs.ModeDir | 0o755}
		_, err := ParseCrate(fsys)
		require.NoError(t, err)
	})

	t.Run("a line with neither a module nor definitions is refused", func(t *testing.T) {
		_, err := ParseCrate(sourceCrateFS("apiVersion: \"v2\"\n", nil))
		require.Error(t, err)
	})

	refused := map[string]struct{ src, want string }{
		"a version range":   {`source: {name: "kit-defs", version: "^2.3.0"}`, `not a valid semver`},
		"a v prefix":        {`source: {name: "kit-defs", version: "v2.3.0"}`, `not a valid semver`},
		"a partial version": {`source: {name: "kit-defs", version: "2.3"}`, `not a valid semver`},
		"no version":        {`source: {name: "kit-defs"}`, `source.version`},
		"no name":           {`source: {version: "2.3.0"}`, `source.name`},
		"a bad name":        {`source: {name: "Kit_Defs", version: "2.3.0"}`, `source.name "Kit_Defs"`},
		"an unknown field":  {`source: {name: "kit-defs", version: "2.3.0", oci: "x"}`, `unknown field "oci"`},
		"a list":            {`source: [{name: "kit-defs", version: "2.3.0"}]`, `source in v2/_version.cue must be`},
		"a number version":  {`source: {name: "kit-defs", version: 2}`, `source.version`},
		"an expression":     {`source: {name: parameter.x, version: "2.3.0"}`, `must be a literal`},
	}
	for name, tc := range refused {
		t.Run("refuses "+name, func(t *testing.T) {
			_, err := ParseCrate(sourceCrateFS("apiVersion: \"v2\"\n"+tc.src+"\n", nil))
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
		})
	}
}
