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

package service

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/crate"
	"github.com/oam-dev/kubevela/pkg/crate/defkitcrate"
	"github.com/oam-dev/kubevela/pkg/crate/service/api"
	"github.com/oam-dev/kubevela/pkg/definition/cachekey"
	"github.com/oam-dev/kubevela/pkg/utils"
)

// stampKitGo is line v1 of a DefKit crate: a component and a source.
const stampKitGo = `package v1

import "github.com/oam-dev/kubevela/pkg/definition/defkit"

func Web() *defkit.ComponentDefinition {
	image := defkit.String("image")
	return defkit.NewComponent("web").
		Workload("v1", "ConfigMap").
		Params(image).
		Template(func(tpl *defkit.Template) {
			tpl.Output(defkit.NewResource("v1", "ConfigMap").Set("data.image", image))
		})
}

func LookupSource() *defkit.SourceDefinition {
	return defkit.NewSource("lookup").
		Description("Echoes its name.").
		Schema(defkit.String("value")).
		StorageTTL("5m").
		Params(defkit.String("name")).
		TemplateBody("output: value: parameter.name")
}
`

// A DefKit crate the vela CLI compiled installs each definition under the
// crate identity vela-core stamps; its compiled CUE names no crate or line.
func TestRenderCrateStampsACompiledDefKitCrate(t *testing.T) {
	if testing.Short() {
		t.Skip("compiles a defkit Go module")
	}
	src := filepath.Join(t.TempDir(), "kit")
	for rel, content := range map[string]string{
		"_crate.cue":      "crate: \"kit\"\nversion: \"1.0.0\"\ntype: \"defkit\"\n",
		"go.mod":          "module example.com/stampkit\n\ngo 1.27\n",
		"v1/_version.cue": "apiVersion: \"v1\"\n",
		"v1/kit.go":       stampKitGo,
	} {
		full := filepath.Join(src, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o750))
		require.NoError(t, os.WriteFile(full, []byte(content), 0o600))
	}
	// What vela crate publish pushes.
	dir, written, cleanup, err := defkitcrate.BuildTemp(context.Background(), src)
	require.NoError(t, err)
	defer cleanup()
	require.Equal(t, []string{"v1/definitions/lookup.cue", "v1/definitions/web.cue"}, written)
	for _, p := range written {
		data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(p)))
		require.NoError(t, err)
		assert.NotContains(t, string(data), "crate", "the compiled CUE names no crate: %s", p)
	}
	parsed, err := crate.ParseCrateDir(dir)
	require.NoError(t, err)

	r := &rendererImpl{clusterFn: hubCluster,
		fetchFn: func(context.Context, string, string, string) (*crate.Crate, error) { return parsed, nil }}
	res, err := r.RenderCrate(context.Background(), api.CrateRequest{Crate: "kit"})
	require.NoError(t, err)

	defs := map[string]map[string]interface{}{}
	for _, c := range components(t, res.Application) {
		props, _ := c["properties"].(map[string]interface{})
		objs, _ := props["objects"].([]interface{})
		for _, o := range objs {
			obj := o.(map[string]interface{})
			if kind, _ := obj["kind"].(string); kind == v1beta1.ComponentDefinitionKind || kind == v1beta1.SourceDefinitionKind {
				defs[kind] = obj
			}
		}
	}
	require.Len(t, defs, 2)
	for kind, short := range map[string]string{v1beta1.ComponentDefinitionKind: "web", v1beta1.SourceDefinitionKind: "lookup"} {
		def := defs[kind]
		meta := def["metadata"].(map[string]interface{})
		assert.Equal(t, "kit-v1-"+short, meta["name"], kind)
		assert.Equal(t, map[string]interface{}{
			types.LabelDefinitionCrate: "kit", types.LabelDefinitionCrateAPIVersion: "v1", types.LabelDefinitionName: short,
		}, pick(meta["labels"], types.LabelDefinitionCrate, types.LabelDefinitionCrateAPIVersion, types.LabelDefinitionName), kind)
		assert.Equal(t, "kit-v1-"+short, meta["annotations"].(map[string]interface{})[types.AnnoDefinitionCrateFullName], kind)
		spec := def["spec"].(map[string]interface{})
		assert.Equal(t, "kit", spec["crate"], kind)
		assert.Equal(t, "v1", spec["apiVersion"], kind)
	}

	raw, err := json.Marshal(defs[v1beta1.SourceDefinitionKind])
	require.NoError(t, err)
	sd := &v1beta1.SourceDefinition{}
	require.NoError(t, utils.StrictUnmarshal(raw, sd), "the stamped source is a valid SourceDefinition")
	assert.NotEmpty(t, sd.Annotations[cachekey.RulesVersionAnnotation])
	require.NoError(t, cachekey.Verify(sd.Name, sd.Spec.Schematic.CUE.Template, sd.Annotations[cachekey.RulesAnnotation]),
		"the cache key is re-keyed for the stamped name")
}

// pick returns the keys of m, a metadata map, that are among keys.
func pick(m interface{}, keys ...string) map[string]interface{} {
	out := map[string]interface{}{}
	src, _ := m.(map[string]interface{})
	for _, k := range keys {
		if v, ok := src[k]; ok {
			out[k] = v
		}
	}
	return out
}

// vela-core builds no Go: a DefKit crate whose Go line holds no compiled
// definitions, as a raw checkout would, fails the render naming the line.
func TestRenderCrateRefusesAnUncompiledDefKitCrate(t *testing.T) {
	parsed, err := crate.ParseCrate(fstest.MapFS{
		"_crate.cue":      {Data: []byte("crate: \"kit\"\nversion: \"1.0.0\"\ntype: \"defkit\"\n")},
		"go.mod":          {Data: []byte("module example.com/kit\n\ngo 1.27\n")},
		"v1/_version.cue": {Data: []byte("apiVersion: \"v1\"\n")},
		"v1/kit.go":       {Data: []byte(stampKitGo)},
	})
	require.NoError(t, err)
	r := &rendererImpl{clusterFn: hubCluster,
		fetchFn: func(context.Context, string, string, string) (*crate.Crate, error) { return parsed, nil }}
	_, err = r.RenderCrate(context.Background(), api.CrateRequest{Crate: "kit"})
	assert.ErrorContains(t, err, "crate kit line v1 is DefKit Go with no compiled definitions; vela-core does not build Go, "+
		"so publish the crate with vela crate publish, or package its addon with vela addon package or vela addon push")
}
