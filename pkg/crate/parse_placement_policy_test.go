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

// crateWithPlacement is a one-line crate whose _crate.cue sets placement to
// the given CUE.
func crateWithPlacement(placement string) fstest.MapFS {
	return fstest.MapFS{
		"_crate.cue":      {Data: []byte("crate: \"edge-kit\"\nversion: \"1.0.0\"\nplacement: " + placement + "\n")},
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

func TestParseCrate_ReadsPlacementFromPolicy(t *testing.T) {
	cases := map[string]struct {
		placement, class, fromPolicy string
	}{
		"a class only":           {`"hub"`, "hub", ""},
		"a policy only":          {`fromPolicy: "spokes"`, "", "spokes"},
		"a class and a policy":   {`{class: "hub", fromPolicy: "spokes"}`, "hub", "spokes"},
		"a class in struct form": {`{class: "runtime"}`, "runtime", ""},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			parsed, err := ParseCrate(crateWithPlacement(tc.placement))
			require.NoError(t, err)
			require.Equal(t, tc.class, parsed.Placement)
			require.Equal(t, tc.fromPolicy, parsed.FromPolicy)
		})
	}
}

func TestParseCrate_RejectsABadPlacementStruct(t *testing.T) {
	cases := map[string]struct {
		placement, want string
	}{
		"an empty policy": {`fromPolicy: ""`, `placement.fromPolicy in _crate.cue must name a topology policy`},
		"a bad class":     {`{class: "spoke", fromPolicy: "spokes"}`, `_crate.cue: placement "spoke" is invalid`},
		"clusters":        {`{clusters: ["spoke"]}`, `placement in _crate.cue takes class and fromPolicy only, not "clusters"`},
		"a non-string":    {`fromPolicy: 3`, `placement.fromPolicy in _crate.cue is not a string`},
		"a list":          {`["hub"]`, `field placement in _crate.cue is not a string or a struct`},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := ParseCrate(crateWithPlacement(tc.placement))
			require.ErrorContains(t, err, tc.want)
		})
	}
}

func TestParseCrate_RefusesAPolicyOnALine(t *testing.T) {
	fsys := crateWithPlacement(`"hub"`)
	fsys["v1/_version.cue"] = &fstest.MapFile{Data: []byte("apiVersion: \"v1\"\nplacement: fromPolicy: \"spokes\"\n")}
	_, err := ParseCrate(fsys)
	require.ErrorContains(t, err, "field placement in v1/_version.cue is not a string")
}

func TestPackageCrate_RefusesAPolicyOfTheAddon(t *testing.T) {
	files := map[string]string{}
	for p, f := range crateWithPlacement(`{class: "hub", fromPolicy: "spokes"}`) {
		files[p] = string(f.Data)
	}
	_, err := PackageCrate(writeCrateTree(t, files), "")
	require.ErrorContains(t, err, `crate "edge-kit": placement.fromPolicy names a topology policy of the addon that bundles the crate; a published crate has none, so its installer places it`)
}
