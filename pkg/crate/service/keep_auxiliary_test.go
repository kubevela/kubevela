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
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1alpha1"
	"github.com/oam-dev/kubevela/pkg/crate"
	"github.com/oam-dev/kubevela/pkg/crate/service/api"
	"github.com/oam-dev/kubevela/pkg/oam"
)

// tier is the component named name in app, nil when there is none.
func tier(t *testing.T, app map[string]interface{}, name string) map[string]interface{} {
	t.Helper()
	for _, c := range components(t, app) {
		if c["name"] == name {
			return c
		}
	}
	return nil
}

func tierObjects(c map[string]interface{}) []interface{} {
	return c["properties"].(map[string]interface{})["objects"].([]interface{})
}

// withNamespace is obj as the renderer writes it into a tier.
func withNamespace(obj map[string]interface{}, ns string) map[string]interface{} {
	out := deepCopyMap(obj)
	out["metadata"].(map[string]interface{})["namespace"] = ns
	return out
}

func TestInstalledAuxiliaryReadsEachLinesTier(t *testing.T) {
	t.Run("flat: every object on the hub", func(t *testing.T) {
		c := fixtureCrate()
		c.Placement = oam.PlacementHub
		app, err := RenderApplication(c, "", nil)
		require.NoError(t, err)
		assert.Equal(t, []crate.Installed{{Line: "v1", Auxiliary: true, Placement: oam.PlacementHub,
			Object: withNamespace(auxObject("Composition", "xbuckets-v1"), "vela-system")}}, InstalledAuxiliary(app, "s3"),
			"the crate's own auxiliary tier is not a line's")
	})

	t.Run("partitioned: each object where it installed", func(t *testing.T) {
		c := fixtureCrate()
		hubObj := auxObject("ConfigMap", "on-hub")
		hubObj["metadata"].(map[string]interface{})["annotations"] = map[string]interface{}{oam.AnnotationPlacement: oam.PlacementHub}
		v1 := c.Lines["v1"]
		v1.Auxiliary = append(v1.Auxiliary, hubObj)
		c.Lines["v1"] = v1
		app, err := RenderApplication(c, "team-a", nil)
		require.NoError(t, err)
		assert.ElementsMatch(t, []crate.Installed{
			{Line: "v1", Auxiliary: true, Placement: oam.PlacementRuntime, Object: withNamespace(auxObject("Composition", "xbuckets-v1"), "team-a")},
			{Line: "v1", Auxiliary: true, Placement: oam.PlacementHub, Object: withNamespace(hubObj, "team-a")},
		}, InstalledAuxiliary(app, "s3"))
	})

	assert.Empty(t, InstalledAuxiliary(map[string]interface{}{}, "s3"), "no Application, nothing installed")
}

func TestInstalledCrateAuxiliaryReadsTheCratesOwnTier(t *testing.T) {
	t.Run("flat: every object on the hub", func(t *testing.T) {
		c := fixtureCrate()
		c.Placement = oam.PlacementHub
		app, err := RenderApplication(c, "", nil)
		require.NoError(t, err)
		assert.Equal(t, []crate.Installed{{Auxiliary: true, Placement: oam.PlacementHub,
			Object: withNamespace(auxObject("CompositeResourceDefinition", "xbuckets.aws.platform.io"), "vela-system")}}, InstalledCrateAuxiliary(app, "s3"),
			"a line's auxiliary tier is not the crate's")
	})

	t.Run("partitioned: each object where it installed", func(t *testing.T) {
		c := fixtureCrate()
		hubObj := auxObject("ConfigMap", "on-hub")
		hubObj["metadata"].(map[string]interface{})["annotations"] = map[string]interface{}{oam.AnnotationPlacement: oam.PlacementHub}
		c.Auxiliary = append(c.Auxiliary, hubObj)
		app, err := RenderApplication(c, "team-a", nil)
		require.NoError(t, err)
		assert.ElementsMatch(t, []crate.Installed{
			{Auxiliary: true, Placement: oam.PlacementRuntime, Object: withNamespace(auxObject("CompositeResourceDefinition", "xbuckets.aws.platform.io"), "team-a")},
			{Auxiliary: true, Placement: oam.PlacementHub, Object: withNamespace(hubObj, "team-a")},
		}, InstalledCrateAuxiliary(app, "s3"))
	})

	assert.Empty(t, InstalledCrateAuxiliary(map[string]interface{}{}, "s3"), "no Application, nothing installed")
}

func TestInstalledPlacementReadsTheRuntimeTopology(t *testing.T) {
	place := &v1alpha1.Placement{ClusterLabelSelector: map[string]string{"tier": "edge"}}
	app, err := RenderApplication(fixtureCrate(), "", place)
	require.NoError(t, err)
	assert.Equal(t, place, InstalledPlacement(app))

	c := fixtureCrate()
	c.Placement = oam.PlacementHub
	flat, err := RenderApplication(c, "", nil)
	require.NoError(t, err)
	assert.Nil(t, InstalledPlacement(flat), "a flat crate Application records no placement")
}

// The crate render service keeps a dropped line's auxiliary objects with its
// definitions while an Application uses them, as the last render installed
// them.
func TestRenderCrateKeepsADroppedLinesAuxiliaryObjects(t *testing.T) {
	previous := fixtureCrate()
	previous.Lines = map[string]crate.Line{"v0": {APIVersion: "v0", Enabled: true,
		Auxiliary: []map[string]interface{}{auxObject("Composition", "xbuckets-v0")}, Definitions: []map[string]interface{}{definition("bucket")}}}
	last, err := RenderApplication(previous, "", nil)
	require.NoError(t, err)
	held := tierObjects(tier(t, last, "s3-v0-defs"))[0].(map[string]interface{})

	for _, used := range []bool{true, false} {
		r := &rendererImpl{clusterFn: hubCluster, fetchFn: func(context.Context, string, string, string) (*crate.Crate, error) { return fixtureCrate(), nil },
			installedFn: func(context.Context, string) ([]crate.Installed, error) {
				return append([]crate.Installed{{Line: "v0", Member: "bucket", Object: held, Used: used}}, InstalledAuxiliary(last, "s3")...), nil
			}}
		res, err := r.RenderCrate(context.Background(), api.CrateRequest{Crate: "s3", Version: "1.0.0"})
		require.NoError(t, err)
		if !used {
			assert.Nil(t, tier(t, res.Application, "s3-v0-aux"), "unused: the auxiliary objects go with the line")
			continue
		}
		require.NotNil(t, tier(t, res.Application, "s3-v0-defs"))
		assert.Equal(t, tier(t, last, "s3-v0-aux"), tier(t, res.Application, "s3-v0-aux"), "kept as the last render installed them")
	}
}
