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
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/require"
)

// crateWithPlacement is a one-line crate whose _crate.cue holds the given
// placement and runtimeClusters fields.
func crateWithPlacement(fields string) fstest.MapFS {
	return fstest.MapFS{
		"_crate.cue":      {Data: []byte("crate: \"edge-kit\"\nversion: \"1.0.0\"\n" + fields + "\n")},
		"v1/_version.cue": {Data: []byte("apiVersion: \"v1\"\n")},
		"v1/definitions/widget.yaml": {Data: []byte(`apiVersion: core.oam.dev/v1beta1
kind: ComponentDefinition
metadata:
  name: widget
spec:
  workload:
    definition:
      apiVersion: v1
      kind: ConfigMap
`)},
	}
}

func TestParseCrate_ReadsRuntimeClustersFromPolicy(t *testing.T) {
	cases := map[string]struct {
		fields, class, fromPolicy string
	}{
		"a class only":         {`placement: "hub"`, "hub", ""},
		"a policy only":        {`runtimeClusters: fromPolicy: "spokes"`, "", "spokes"},
		"a class and a policy": {"placement: \"hub\"\nruntimeClusters: fromPolicy: \"spokes\"", "hub", "spokes"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			parsed, err := ParseCrate(crateWithPlacement(tc.fields))
			require.NoError(t, err)
			require.Equal(t, tc.class, parsed.Placement)
			require.Equal(t, tc.fromPolicy, parsed.FromPolicy)
		})
	}
}

func TestParseCrate_RejectsABadRuntimeClusters(t *testing.T) {
	cases := map[string]struct {
		fields, want string
	}{
		"placement as a struct": {`placement: {class: "hub", fromPolicy: "spokes"}`,
			`placement in _crate.cue is a class, "hub" or "runtime"; name a topology policy with runtimeClusters: fromPolicy`},
		"an empty policy": {`runtimeClusters: fromPolicy: ""`, `runtimeClusters.fromPolicy in _crate.cue must name a topology policy`},
		"clusters": {`runtimeClusters: clusters: ["spoke"]`,
			`runtimeClusters in _crate.cue takes fromPolicy only, not "clusters"; the installer chooses clusters`},
		"a non-string": {`runtimeClusters: fromPolicy: 3`, `runtimeClusters.fromPolicy in _crate.cue is not a string`},
		"a string":     {`runtimeClusters: "spokes"`, `runtimeClusters in _crate.cue is not a struct`},
		"a list":       {`placement: ["hub"]`, `field placement in _crate.cue is not a string`},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := ParseCrate(crateWithPlacement(tc.fields))
			require.ErrorContains(t, err, tc.want)
		})
	}
}

func TestParseCrate_RefusesAPolicyOnALine(t *testing.T) {
	fsys := crateWithPlacement(`placement: "hub"`)
	fsys["v1/_version.cue"] = &fstest.MapFile{Data: []byte("apiVersion: \"v1\"\nplacement: fromPolicy: \"spokes\"\n")}
	_, err := ParseCrate(fsys)
	require.ErrorContains(t, err, "field placement in v1/_version.cue is not a string")
}

func TestPackageCrate_RefusesAPolicyOfTheAddon(t *testing.T) {
	files := map[string]string{}
	for p, f := range crateWithPlacement(`runtimeClusters: fromPolicy: "spokes"`) {
		files[p] = string(f.Data)
	}
	_, err := PackageCrate(writeCrateTree(t, files), "")
	require.ErrorContains(t, err, `crate "edge-kit": runtimeClusters.fromPolicy names a topology policy of the addon that bundles the crate; a published crate has none, so its installer places it`)
}
