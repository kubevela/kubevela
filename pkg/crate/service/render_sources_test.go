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
	"encoding/json"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/require"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/crate"
	"github.com/oam-dev/kubevela/pkg/definition/cachekey"
	"github.com/oam-dev/kubevela/pkg/utils"
)

// sourceCrateFS is a kit crate whose v1 line ships one source, in CUE.
func sourceCrateFS() fstest.MapFS {
	return fstest.MapFS{
		"_crate.cue":      {Data: []byte("crate: \"kit\"\nversion: \"1.0.0\"\n")},
		"v1/_version.cue": {Data: []byte("apiVersion: \"v1\"\n")},
		"v1/definitions/lookup.cue": {Data: []byte(`lookup: {
	type: "source"
}
template: {
	schema: value: string
	storage: storageTTL: "5m"
	parameter: name: string
	output: value: parameter.name
}
`)},
	}
}

// A source shipped in a crate installs under its crate identity, with a cache
// key that admission verifies against the installed name.
func TestRenderApplication_StampsASourceDefinition(t *testing.T) {
	parsed, err := crate.ParseCrate(sourceCrateFS())
	require.NoError(t, err)
	app, err := RenderApplication(parsed, "", nil)
	require.NoError(t, err)

	var defs []interface{}
	for _, c := range components(t, app) {
		if c["name"] == "kit-v1-defs" {
			defs = c["properties"].(map[string]interface{})["objects"].([]interface{})
		}
	}
	require.Len(t, defs, 1)
	raw, err := json.Marshal(defs[0])
	require.NoError(t, err)
	sd := &v1beta1.SourceDefinition{}
	require.NoError(t, utils.StrictUnmarshal(raw, sd), "the stamped source is a valid SourceDefinition")

	require.Equal(t, "SourceDefinition", sd.Kind)
	require.Equal(t, "kit-v1-lookup", sd.Name)
	require.Equal(t, "kit", sd.Spec.Crate)
	require.Equal(t, "v1", sd.Spec.APIVersion)
	require.NoError(t, cachekey.Verify(sd.Name, sd.Spec.Schematic.CUE.Template, sd.Annotations[cachekey.RulesAnnotation]))
}
