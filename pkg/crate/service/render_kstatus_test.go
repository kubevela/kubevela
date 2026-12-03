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
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/oam-dev/kubevela/pkg/crate"
)

// tierKStatus is the kstatus property of the named component, nil when it has
// none.
func tierKStatus(t *testing.T, app map[string]interface{}, name string) interface{} {
	t.Helper()
	for _, c := range components(t, app) {
		if c["name"] == name {
			return c["properties"].(map[string]interface{})["kstatus"]
		}
	}
	t.Fatalf("no component %s", name)
	return nil
}

func TestRenderApplication_AuxiliaryTiersWaitOnKStatus(t *testing.T) {
	app, err := RenderApplication(fixtureCrate(), "", nil)
	require.NoError(t, err)
	on := map[string]interface{}{"enabled": true}
	require.Equal(t, on, tierKStatus(t, app, "s3-aux"))
	require.Equal(t, on, tierKStatus(t, app, "s3-v1-aux"))
	require.Nil(t, tierKStatus(t, app, "s3-v1-defs"), "definitions are healthy once applied")
}

func TestRenderApplication_TierKStatusFollowsItsScope(t *testing.T) {
	c := fixtureCrate()
	c.KStatus = crate.TierKStatus{Disabled: true}
	line := c.Lines["v1"]
	line.KStatus = crate.TierKStatus{Strict: true}
	c.Lines["v1"] = line

	app, err := RenderApplication(c, "", nil)
	require.NoError(t, err)
	require.Nil(t, tierKStatus(t, app, "s3-aux"), "a disabled tier is healthy once applied")
	require.Equal(t, map[string]interface{}{"enabled": true, "strict": true}, tierKStatus(t, app, "s3-v1-aux"))
}

func TestRenderApplication_MarkedObjectsAreExcluded(t *testing.T) {
	c := fixtureCrate()
	c.Auxiliary = append(c.Auxiliary, auxObject("Namespace", "buckets"))
	c.KStatus.Exclude = []crate.ObjectRef{{Group: "example.com", Kind: "Namespace", Name: "buckets"}}

	app, err := RenderApplication(c, "", nil)
	require.NoError(t, err)
	require.Equal(t, map[string]interface{}{
		"enabled": true,
		"exclude": []interface{}{map[string]interface{}{"group": "example.com", "kind": "Namespace", "name": "buckets"}},
	}, tierKStatus(t, app, "s3-aux"))
	require.Equal(t, map[string]interface{}{"enabled": true}, tierKStatus(t, app, "s3-v1-aux"), "a mark belongs to its own scope")
}

func TestRenderApplication_PartitionedTiersExcludeOnlyWhatTheyHold(t *testing.T) {
	c := storeCrate(true)
	c.KStatus.Exclude = []crate.ObjectRef{{Group: "example.com", Kind: "ConfigMap", Name: "store-defaults"}}

	app, err := RenderApplication(c, "", nil)
	require.NoError(t, err)
	found := false
	for _, comp := range components(t, app) {
		name := comp["name"].(string)
		ks, _ := comp["properties"].(map[string]interface{})["kstatus"].(map[string]interface{})
		if ks == nil {
			continue
		}
		if ex, ok := ks["exclude"]; ok {
			require.Equal(t, "store-aux", name, "only the tier holding the marked object lists it")
			require.Len(t, ex, 1)
			found = true
		}
	}
	require.True(t, found, "the marked object is excluded")
}
