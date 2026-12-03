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

	v1alpha1 "github.com/oam-dev/kubevela/apis/core.oam.dev/v1alpha1"
	"github.com/oam-dev/kubevela/pkg/crate"
	"github.com/oam-dev/kubevela/pkg/oam"
)

// storeCrate is the in-memory shape of the store crate published from the
// crate registry: crate-level and v1 auxiliary objects of both classes, a
// v1beta1 line with definitions and no auxiliary, and a v2 line with both.
// explicit controls whether the runtime objects carry placement: runtime and
// the hub objects carry placement: hub. With explicit false, every auxiliary
// object is unmarked and therefore runtime.
// A line with no definitions is not a publishable crate, so that case is
// built inline in TestRenderApplication_LineWithoutDefinitionsHasNoDefsTier.
func storeCrate(explicit bool) *crate.Crate {
	hub, runtime := "", ""
	if explicit {
		hub = oam.PlacementHub
		runtime = oam.PlacementRuntime
	}
	return &crate.Crate{
		Name:    "store",
		Version: "1.0.0",
		Auxiliary: []map[string]interface{}{
			placed("store-defaults", runtime),
			placed("store-admission", hub),
		},
		Lines: map[string]crate.Line{
			"v1": {
				APIVersion: "v1",
				Enabled:    true,
				Auxiliary: []map[string]interface{}{
					placed("store-v1-defaults", runtime),
					placed("store-v1-controller", hub),
				},
				Definitions: []map[string]interface{}{definition("bucket")},
			},
			"v1beta1": {
				APIVersion:  "v1beta1",
				Enabled:     true,
				Definitions: []map[string]interface{}{definition("preview")},
			},
			"v2": {
				APIVersion:  "v2",
				Enabled:     true,
				Auxiliary:   []map[string]interface{}{placed("store-v2-migration", runtime)},
				Definitions: []map[string]interface{}{definition("bucket")},
			},
		},
	}
}

func placed(name, class string) map[string]interface{} {
	obj := auxObject("ConfigMap", name)
	if class == "" {
		return obj
	}
	obj["metadata"].(map[string]interface{})["annotations"] = map[string]interface{}{
		oam.AnnotationPlacement: class,
	}
	return obj
}

func componentNames(t *testing.T, app map[string]interface{}) []string {
	t.Helper()
	comps := components(t, app)
	names := make([]string, len(comps))
	for i, c := range comps {
		names[i] = c["name"].(string)
	}
	return names
}

func TestRenderApplication_UnmarkedStoreGoesToEveryCluster(t *testing.T) {
	app, err := RenderApplication(storeCrate(false), "", nil)
	require.NoError(t, err)
	require.Equal(t, []string{
		"store-aux",
		"store-v1-aux",
		"store-v1-defs",
		"store-v1beta1-defs",
		"store-v2-aux",
		"store-v2-defs",
	}, componentNames(t, app))
	require.Equal(t, []interface{}{"store-aux", "store-v1-aux", "store-v2-aux"}, classTiers(t, app, "crate-runtime"))
	require.Equal(t, []interface{}{"store-v1-defs", "store-v1beta1-defs", "store-v2-defs"}, classTiers(t, app, "crate-hub"))
	require.Equal(t, map[string]interface{}{}, policyProp(t, app, "crate-runtime", "clusterLabelSelector"),
		"with no placement asked for, runtime objects go to every cluster, the hub included")
	require.Nil(t, policyProp(t, app, "crate-runtime", "clusters"))
}

func TestRenderApplication_NoAuxiliaryStaysFlat(t *testing.T) {
	parsed := &crate.Crate{
		Name:    "store",
		Version: "1.0.0",
		Lines: map[string]crate.Line{
			"v1": {APIVersion: "v1", Enabled: true, Definitions: []map[string]interface{}{definition("bucket")}},
		},
	}
	app, err := RenderApplication(parsed, "", nil)
	require.NoError(t, err)
	require.Equal(t, []string{"store-v1-defs"}, componentNames(t, app))
	spec := app["spec"].(map[string]interface{})
	require.Len(t, spec["policies"].([]interface{}), 1)
	_, hasWorkflow := spec["workflow"]
	require.False(t, hasWorkflow)
}

func TestRenderApplication_HubMarkerPartitionsWithoutARequest(t *testing.T) {
	app, err := RenderApplication(storeCrate(true), "", nil)
	require.NoError(t, err)
	require.Equal(t, []string{
		"store-aux",
		"store-aux-hub",
		"store-v1-aux",
		"store-v1-aux-hub",
		"store-v1-defs",
		"store-v1beta1-defs",
		"store-v2-aux",
		"store-v2-defs",
	}, componentNames(t, app))

	for _, c := range components(t, app) {
		require.NotContains(t, c, "dependsOn", "%s: steps order the tiers, not dependsOn", c["name"])
	}

	spec := app["spec"].(map[string]interface{})
	require.Equal(t, []string{
		"crate-state-keep",
		"crate-hub",
		"crate-runtime",
		"crate-hub-override",
		"crate-runtime-override",
		"crate-v1-hub-override",
		"crate-v1-runtime-override",
		"crate-v1-definitions-override",
		"crate-v1beta1-definitions-override",
		"crate-v2-runtime-override",
		"crate-v2-definitions-override",
	}, policyNames(spec["policies"].([]interface{})))
	workflow := spec["workflow"].(map[string]interface{})
	require.Equal(t, map[string]interface{}{"steps": "DAG"}, workflow["mode"])

	hubFirst := []interface{}{"deploy-crate-hub"}
	crateTiers := []interface{}{"deploy-crate-hub", "deploy-crate-runtime"}
	require.Equal(t, []plannedStep{
		{"deploy-crate-hub", "crate-hub", []interface{}{"store-aux-hub"}, nil},
		{"deploy-crate-runtime", "crate-runtime", []interface{}{"store-aux"}, hubFirst},
		{"deploy-crate-v1-hub", "crate-hub", []interface{}{"store-v1-aux-hub"}, hubFirst},
		{"deploy-crate-v1-runtime", "crate-runtime", []interface{}{"store-v1-aux"},
			[]interface{}{"deploy-crate-hub", "deploy-crate-runtime", "deploy-crate-v1-hub"}},
		{"deploy-crate-v1-definitions", "crate-hub", []interface{}{"store-v1-defs"},
			[]interface{}{"deploy-crate-hub", "deploy-crate-runtime", "deploy-crate-v1-hub", "deploy-crate-v1-runtime"}},
		{"deploy-crate-v1beta1-definitions", "crate-hub", []interface{}{"store-v1beta1-defs"}, crateTiers},
		{"deploy-crate-v2-runtime", "crate-runtime", []interface{}{"store-v2-aux"}, crateTiers},
		{"deploy-crate-v2-definitions", "crate-hub", []interface{}{"store-v2-defs"},
			[]interface{}{"deploy-crate-hub", "deploy-crate-runtime", "deploy-crate-v2-runtime"}},
	}, stepPlan(t, app), "definitions install last, after their line's and the crate's tiers of both classes, and each line waits only for its own")
}

func TestRenderApplication_OnlyRuntimeAuxiliarySkipsTheHubSteps(t *testing.T) {
	parsed := &crate.Crate{
		Name:      "store",
		Version:   "1.0.0",
		Auxiliary: []map[string]interface{}{auxObject("ConfigMap", "store-defaults")},
		Lines: map[string]crate.Line{
			"v1": {APIVersion: "v1", Enabled: true, Definitions: []map[string]interface{}{definition("bucket")}},
		},
	}
	app, err := RenderApplication(parsed, "", nil)
	require.NoError(t, err)
	require.Equal(t, []plannedStep{
		{"deploy-crate-runtime", "crate-runtime", []interface{}{"store-aux"}, nil},
		{"deploy-crate-v1-definitions", "crate-hub", []interface{}{"store-v1-defs"}, []interface{}{"deploy-crate-runtime"}},
	}, stepPlan(t, app))
}

func TestRenderApplication_PlacementRequestSetsRuntimeClusters(t *testing.T) {
	ask := func(clusters ...string) map[string]interface{} {
		app, err := RenderApplication(storeCrate(true), "", &v1alpha1.Placement{Clusters: clusters})
		require.NoError(t, err)
		return app
	}
	first := ask("spoke-a", "spoke-b")
	second := ask("spoke-c")

	require.Equal(t, componentNames(t, first), componentNames(t, second))
	require.Equal(t, []interface{}{"spoke-a", "spoke-b"}, policyProp(t, first, "crate-runtime", "clusters"))
	require.Equal(t, []interface{}{"spoke-c"}, policyProp(t, second, "crate-runtime", "clusters"))

	require.Equal(t, stepPlan(t, first), stepPlan(t, second), "the request changes the runtime topology, not the steps")
}

func TestRenderApplication_PlacementRequestTakesUnmarkedObjects(t *testing.T) {
	app, err := RenderApplication(storeCrate(false), "", &v1alpha1.Placement{Clusters: []string{"spoke-a"}})
	require.NoError(t, err)
	require.Equal(t, []string{
		"store-aux",
		"store-v1-aux",
		"store-v1-defs",
		"store-v1beta1-defs",
		"store-v2-aux",
		"store-v2-defs",
	}, componentNames(t, app))
	require.Equal(t, []interface{}{"store-aux", "store-v1-aux", "store-v2-aux"}, classTiers(t, app, "crate-runtime"))
	require.Equal(t, []interface{}{
		"store-v1-defs",
		"store-v1beta1-defs",
		"store-v2-defs",
	}, classTiers(t, app, "crate-hub"))
	require.Equal(t, []interface{}{"spoke-a"}, policyProp(t, app, "crate-runtime", "clusters"))
}

func TestRenderApplication_LineWithoutDefinitionsHasNoDefsTier(t *testing.T) {
	parsed := &crate.Crate{
		Name:    "store",
		Version: "1.0.0",
		Lines: map[string]crate.Line{
			"v1": {
				APIVersion: "v1",
				Enabled:    true,
				Auxiliary:  []map[string]interface{}{placed("store-v1-controller", oam.PlacementHub)},
			},
		},
	}
	app, err := RenderApplication(parsed, "", nil)
	require.NoError(t, err)
	require.Equal(t, []string{"store-v1-aux-hub"}, componentNames(t, app))
}

func TestRenderApplication_ExplicitHubDefaultStaysFlat(t *testing.T) {
	parsed := storeCrate(false)
	parsed.Placement = oam.PlacementHub
	for version, line := range parsed.Lines {
		line.Placement = oam.PlacementHub
		parsed.Lines[version] = line
	}
	app, err := RenderApplication(parsed, "", nil)
	require.NoError(t, err)
	require.Equal(t, []string{
		"store-aux",
		"store-v1-aux",
		"store-v1-defs",
		"store-v1beta1-defs",
		"store-v2-aux",
		"store-v2-defs",
	}, componentNames(t, app))
	spec := app["spec"].(map[string]interface{})
	_, hasWorkflow := spec["workflow"]
	require.False(t, hasWorkflow)
}

func TestRenderApplication_DisabledLineDoesNotPartition(t *testing.T) {
	parsed := &crate.Crate{
		Name:    "store",
		Version: "1.0.0",
		Lines: map[string]crate.Line{
			"v1": {
				APIVersion: "v1",
				Enabled:    false,
				Placement:  oam.PlacementRuntime,
				Auxiliary:  []map[string]interface{}{placed("store-v1-defaults", oam.PlacementRuntime)},
				Definitions: []map[string]interface{}{
					definition("bucket"),
				},
			},
			"v2": {
				APIVersion:  "v2",
				Enabled:     true,
				Placement:   oam.PlacementHub,
				Auxiliary:   []map[string]interface{}{auxObject("ConfigMap", "store-v2-defaults")},
				Definitions: []map[string]interface{}{definition("bucket")},
			},
		},
	}
	app, err := RenderApplication(parsed, "", nil)
	require.NoError(t, err)
	require.Equal(t, []string{"store-v2-aux", "store-v2-defs"}, componentNames(t, app))
	spec := app["spec"].(map[string]interface{})
	_, hasWorkflow := spec["workflow"]
	require.False(t, hasWorkflow)
}

func TestRenderApplication_DisabledLineInvalidMarkerStillFails(t *testing.T) {
	parsed := &crate.Crate{
		Name:    "store",
		Version: "1.0.0",
		Lines: map[string]crate.Line{
			"v1": {
				APIVersion: "v1",
				Enabled:    false,
				Auxiliary:  []map[string]interface{}{placed("store-v1-defaults", "spoke")},
				Definitions: []map[string]interface{}{
					definition("bucket"),
				},
			},
		},
	}
	_, err := RenderApplication(parsed, "", nil)
	require.Error(t, err)
	require.Contains(t, err.Error(), "store-v1-defaults")
}

func TestRenderApplication_InvalidPlacementClassFails(t *testing.T) {
	parsed := storeCrate(false)
	parsed.Auxiliary[0] = placed("store-defaults", "spoke")
	_, err := RenderApplication(parsed, "", nil)
	require.Error(t, err)
	require.Contains(t, err.Error(), "store-defaults")
}

func TestRenderApplication_LineDefaultRuntimeYieldsToHubLabel(t *testing.T) {
	parsed := &crate.Crate{
		Name:      "store",
		Version:   "1.0.0",
		Placement: oam.PlacementRuntime,
		Auxiliary: []map[string]interface{}{auxObject("ConfigMap", "store-defaults")},
		Lines: map[string]crate.Line{
			"v1": {
				APIVersion: "v1",
				Enabled:    true,
				Placement:  oam.PlacementRuntime,
				Auxiliary: []map[string]interface{}{
					auxObject("ConfigMap", "store-v1-defaults"),
					placed("store-v1-controller", oam.PlacementHub),
				},
				Definitions: []map[string]interface{}{definition("bucket")},
			},
		},
	}
	app, err := RenderApplication(parsed, "", &v1alpha1.Placement{Clusters: []string{"spoke"}})
	require.NoError(t, err)
	require.Equal(t, []string{
		"store-aux",
		"store-v1-aux",
		"store-v1-aux-hub",
		"store-v1-defs",
	}, componentNames(t, app))
	require.Equal(t, []interface{}{"store-aux", "store-v1-aux"}, classTiers(t, app, "crate-runtime"))
	require.Equal(t, []interface{}{"store-v1-aux-hub", "store-v1-defs"}, classTiers(t, app, "crate-hub"))
	require.Equal(t, []interface{}{"spoke"}, policyProp(t, app, "crate-runtime", "clusters"))
}

func TestRenderApplication_LineDefaultBeatsCrateDefault(t *testing.T) {
	parsed := &crate.Crate{
		Name:      "store",
		Version:   "1.0.0",
		Placement: oam.PlacementRuntime,
		Auxiliary: []map[string]interface{}{auxObject("ConfigMap", "store-defaults")},
		Lines: map[string]crate.Line{
			"v1": {
				APIVersion: "v1",
				Enabled:    true,
				Placement:  oam.PlacementHub,
				Auxiliary: []map[string]interface{}{
					auxObject("ConfigMap", "store-v1-defaults"),
					placed("store-v1-extra", oam.PlacementRuntime),
				},
				Definitions: []map[string]interface{}{definition("bucket")},
			},
		},
	}
	app, err := RenderApplication(parsed, "", &v1alpha1.Placement{Clusters: []string{"spoke"}})
	require.NoError(t, err)
	require.Equal(t, []interface{}{"store-aux", "store-v1-aux"}, classTiers(t, app, "crate-runtime"))
	require.Equal(t, []interface{}{"store-v1-aux-hub", "store-v1-defs"}, classTiers(t, app, "crate-hub"))
}

func policyNames(policies []interface{}) []string {
	out := make([]string, len(policies))
	for i, p := range policies {
		out[i] = p.(map[string]interface{})["name"].(string)
	}
	return out
}

// plannedStep is one deploy step of a partitioned Application: the topology
// it binds to, the tiers its override selects and the steps it waits for.
type plannedStep struct {
	Step      string
	Topology  string
	Tiers     []interface{}
	DependsOn []interface{}
}

func stepPlan(t *testing.T, app map[string]interface{}) []plannedStep {
	t.Helper()
	spec := app["spec"].(map[string]interface{})
	var out []plannedStep
	for _, raw := range spec["workflow"].(map[string]interface{})["steps"].([]interface{}) {
		st := raw.(map[string]interface{})
		policies := st["properties"].(map[string]interface{})["policies"].([]interface{})
		require.Len(t, policies, 2, "%s binds one topology and one override", st["name"])
		var deps []interface{}
		if d, ok := st["dependsOn"]; ok {
			deps = d.([]interface{})
		}
		out = append(out, plannedStep{
			Step:      st["name"].(string),
			Topology:  policies[0].(string),
			Tiers:     policyProp(t, app, policies[1].(string), "selector").([]interface{}),
			DependsOn: deps,
		})
	}
	return out
}

// classTiers are the tiers the steps bound to topology install, in step order.
func classTiers(t *testing.T, app map[string]interface{}, topology string) []interface{} {
	t.Helper()
	var out []interface{}
	for _, st := range stepPlan(t, app) {
		if st.Topology == topology {
			out = append(out, st.Tiers...)
		}
	}
	return out
}

func policyProp(t *testing.T, app map[string]interface{}, policyName, key string) interface{} {
	t.Helper()
	for _, p := range app["spec"].(map[string]interface{})["policies"].([]interface{}) {
		pol := p.(map[string]interface{})
		if pol["name"] != policyName {
			continue
		}
		return pol["properties"].(map[string]interface{})[key]
	}
	t.Fatalf("no policy %s", policyName)
	return nil
}
