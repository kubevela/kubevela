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
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io/fs"
	"path/filepath"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCrateType(t *testing.T) {
	cases := map[string]struct {
		header string
		want   string
		err    string
	}{
		"absent is cue": {header: "", want: TypeCUE},
		"cue":           {header: `type: "cue"` + "\n", want: TypeCUE},
		"defkit":        {header: `type: "defkit"` + "\n", want: TypeDefKit},
		"other":         {header: `type: "helm"` + "\n", err: `field type in _crate.cue must be "cue" or "defkit", not "helm"`},
		"not a string":  {header: "type: 1\n", err: "field type in _crate.cue is not a string"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			m := minimalCrateFS()
			m["_crate.cue"] = &fstest.MapFile{Data: []byte("crate: \"minimal\"\nversion: \"1.0.0\"\n" + tc.header)}
			h, herr := ReadHeader(m)
			c, perr := ParseCrate(m)
			if tc.err != "" {
				assert.ErrorContains(t, herr, tc.err)
				assert.ErrorContains(t, perr, tc.err)
				return
			}
			require.NoError(t, herr)
			require.NoError(t, perr)
			assert.Equal(t, Header{Name: "minimal", Type: tc.want}, h)
			assert.Equal(t, tc.want, c.Type)
		})
	}
}

// kitFS is a DefKit crate: v1 a Go package beside a hand-written trait, v2 a
// Go package alone, v3 CUE files only.
func kitFS() fstest.MapFS {
	return fstest.MapFS{
		"_crate.cue":                {Data: []byte("crate: \"kit\"\nversion: \"1.0.0\"\ntype: \"defkit\"\n")},
		"go.mod":                    {Data: []byte("module example.com/kit\n")},
		"v1/_version.cue":           {Data: []byte("apiVersion: \"v1\"\n")},
		"v1/web.go":                 {Data: []byte("package v1\n")},
		"v1/definitions/scaler.cue": {Data: []byte("scaler: {type: \"trait\"}\ntemplate: patch: {}\n")},
		"v2/_version.cue":           {Data: []byte("apiVersion: \"v2\"\n")},
		"v2/web.go":                 {Data: []byte("package v2\n")},
		"v3/_version.cue":           {Data: []byte("apiVersion: \"v3\"\n")},
		"v3/definitions/scaler.cue": {Data: []byte("scaler: {type: \"trait\"}\ntemplate: patch: {}\n")},
		"v1/web_test.cue":           {Data: []byte("tests: {}\n")},
		".git/HEAD":                 {Data: []byte("ref\n")},
	}
}

const goWebCUE = "web: {type: \"component\"}\ntemplate: output: {apiVersion: \"v1\", kind: \"ConfigMap\"}\n"

func TestParseDefKitCrate(t *testing.T) {
	m := kitFS()
	h, err := ReadHeader(m)
	require.NoError(t, err)
	assert.Equal(t, Header{Name: "kit", Type: TypeDefKit}, h)

	c, err := ParseCrate(m)
	require.NoError(t, err)
	assert.Equal(t, "v1", c.Lines["v1"].GoPackage)
	assert.Equal(t, "v2", c.Lines["v2"].GoPackage)
	assert.Empty(t, c.Lines["v3"].GoPackage)
	assert.Len(t, c.Lines["v1"].Definitions, 1)
	assert.Empty(t, c.Lines["v2"].Definitions)
	require.NotNil(t, c.DefKit)

	dir := t.TempDir()
	require.NoError(t, ExtractDefKitSource(c.DefKit.Archive, dir))
	var got []string
	require.NoError(t, filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			rel, _ := filepath.Rel(dir, p)
			got = append(got, filepath.ToSlash(rel))
		}
		return err
	}))
	assert.Equal(t, []string{"_crate.cue", "go.mod", "v1/_version.cue", "v1/definitions/scaler.cue", "v1/web.go",
		"v2/_version.cue", "v2/web.go", "v3/_version.cue", "v3/definitions/scaler.cue"}, got)

	again, err := ParseCrate(kitFS())
	require.NoError(t, err)
	assert.Equal(t, c.DefKit.Digest, again.DefKit.Digest, "the same tree is the same digest")

	t.Run("a CUE crate's Go is not a line package", func(t *testing.T) {
		m := kitFS()
		m["_crate.cue"] = &fstest.MapFile{Data: []byte("crate: \"kit\"\nversion: \"1.0.0\"\n")}
		_, err := ParseCrate(m)
		assert.ErrorContains(t, err, "v2/definitions")
	})
}

func TestResolveDefKit(t *testing.T) {
	parsed, err := ParseCrate(kitFS())
	require.NoError(t, err)
	compiled := map[string][]byte{"v1/definitions/web.cue": []byte(goWebCUE), "v2/definitions/web.cue": []byte(goWebCUE)}
	compiler := func(calls *int, files map[string][]byte, err error) DefKitCompiler {
		return func(_ context.Context, c *Crate) (map[string][]byte, error) {
			*calls++
			return files, err
		}
	}

	t.Run("each Go line takes its compiled definitions after its own", func(t *testing.T) {
		calls := 0
		got, err := ResolveDefKit(context.Background(), parsed, compiler(&calls, compiled, nil))
		require.NoError(t, err)
		assert.Equal(t, 1, calls)
		assert.Equal(t, []string{"scaler", "web"}, memberNames(got, "v1"))
		assert.Equal(t, []string{"web"}, memberNames(got, "v2"))
		assert.Equal(t, []string{"scaler"}, memberNames(got, "v3"))
		assert.Empty(t, parsed.Lines["v2"].Definitions, "parsed is not changed")
	})
	t.Run("a CUE crate is returned as it is", func(t *testing.T) {
		c := &Crate{Name: "x", Type: TypeCUE}
		got, err := ResolveDefKit(context.Background(), c, nil)
		require.NoError(t, err)
		assert.Same(t, c, got)
	})
	t.Run("no installing Go line compiles nothing", func(t *testing.T) {
		off := *parsed
		off.Lines = map[string]Line{}
		for k, l := range parsed.Lines {
			l.Enabled = l.GoPackage == ""
			off.Lines[k] = l
		}
		got, err := ResolveDefKit(context.Background(), &off, nil)
		require.NoError(t, err)
		assert.Same(t, &off, got)
	})
	t.Run("where nothing compiles, Go lines install what the vela CLI compiled into them", func(t *testing.T) {
		built := *parsed
		built.Lines = map[string]Line{}
		for k, l := range parsed.Lines {
			if k == "v2" {
				l.Definitions = []map[string]interface{}{{"kind": "ComponentDefinition", "metadata": map[string]interface{}{"name": "web"}}}
			}
			built.Lines[k] = l
		}
		got, err := ResolveDefKit(context.Background(), &built, nil)
		require.NoError(t, err)
		assert.Same(t, &built, got)
	})
	cases := map[string]struct {
		compile DefKitCompiler
		want    string
	}{
		"a Go line nothing compiled, where nothing compiles": {nil, "crate kit line v2 is DefKit Go with no compiled definitions; " +
			"vela-core does not build Go, so publish the crate with vela crate publish"},
		"a failed compile": {func(context.Context, *Crate) (map[string][]byte, error) {
			return nil, errors.New("line v2: v2/web.go: undefined: x")
		}, "crate kit: line v2: v2/web.go: undefined: x"},
		"a name defined twice": {func(context.Context, *Crate) (map[string][]byte, error) {
			return map[string][]byte{"v1/definitions/scaler.cue": []byte("scaler: {type: \"trait\"}\ntemplate: patch: {}\n"), "v2/definitions/web.cue": []byte(goWebCUE)}, nil
		}, "crate kit line v1: TraitDefinition scaler is defined twice: in the line's definitions/ and in its Go package"},
		"a Go line with none": {func(context.Context, *Crate) (map[string][]byte, error) {
			return map[string][]byte{"v1/definitions/web.cue": []byte(goWebCUE)}, nil
		}, "crate kit line v2: its Go package compiles to no definitions"},
		"a compiled file that does not render": {func(context.Context, *Crate) (map[string][]byte, error) {
			return map[string][]byte{"v1/definitions/web.cue": []byte("web: {"), "v2/definitions/web.cue": []byte(goWebCUE)}, nil
		}, "crate kit line v1: compiled render definition web.cue"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := ResolveDefKit(context.Background(), parsed, tc.compile)
			assert.ErrorContains(t, err, tc.want)
		})
	}
}

func TestExtractDefKitSourceRefusesEscapes(t *testing.T) {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	require.NoError(t, tw.WriteHeader(&tar.Header{Name: "../evil.go", Mode: 0o644, Size: 1, Typeflag: tar.TypeReg}))
	_, _ = tw.Write([]byte("x"))
	require.NoError(t, tw.Close())
	require.NoError(t, gz.Close())
	assert.ErrorContains(t, ExtractDefKitSource(buf.Bytes(), t.TempDir()), "../evil.go is not a file inside the crate")
	assert.ErrorContains(t, ExtractDefKitSource([]byte("not gzip"), t.TempDir()), "read DefKit source")
}
