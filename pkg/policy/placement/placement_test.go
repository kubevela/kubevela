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

package placement

import (
	"testing"

	pkgmulticluster "github.com/kubevela/pkg/multicluster"
	"github.com/stretchr/testify/require"

	v1alpha1 "github.com/oam-dev/kubevela/apis/core.oam.dev/v1alpha1"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/workflow/step"
)

func obj(name, class string) map[string]interface{} {
	o := map[string]interface{}{
		"metadata": map[string]interface{}{"name": name},
	}
	if class != "" {
		o["metadata"].(map[string]interface{})["annotations"] = map[string]interface{}{
			oam.AnnotationPlacement: class,
		}
	}
	return o
}

func TestClass(t *testing.T) {
	got, err := Class(obj("plain", ""))
	require.NoError(t, err)
	require.Equal(t, oam.PlacementRuntime, got, "an object with no mark and no default follows the installer's placement")

	marked, err := Marked(obj("plain", ""))
	require.NoError(t, err)
	require.False(t, marked)
	marked, err = Marked(obj("marked", oam.PlacementHub))
	require.NoError(t, err)
	require.True(t, marked)

	got, err = Class(obj("marked", oam.PlacementHub))
	require.NoError(t, err)
	require.Equal(t, oam.PlacementHub, got)

	got, err = Class(obj("explicit", oam.PlacementRuntime), oam.PlacementHub)
	require.NoError(t, err)
	require.Equal(t, oam.PlacementRuntime, got, "an object's own annotation wins over an inherited default")

	got, err = Class(obj("inherited", ""), oam.PlacementHub)
	require.NoError(t, err)
	require.Equal(t, oam.PlacementHub, got)

	got, err = Class(obj("line-wins", ""), oam.PlacementRuntime, oam.PlacementHub)
	require.NoError(t, err)
	require.Equal(t, oam.PlacementRuntime, got, "the first inherited default wins")

	_, err = Class(obj("bad", "spoke"))
	require.Error(t, err)
	require.Contains(t, err.Error(), "bad")
	require.Contains(t, err.Error(), "spoke")

	empty := map[string]interface{}{
		"metadata": map[string]interface{}{
			"name": "blank",
			"annotations": map[string]interface{}{
				oam.AnnotationPlacement: "",
			},
		},
	}
	_, err = Class(empty)
	require.Error(t, err)
	require.Contains(t, err.Error(), "blank")
	require.Contains(t, err.Error(), "empty")
}

func TestSplitAux(t *testing.T) {
	groups, err := SplitAux("store-aux", []map[string]interface{}{
		obj("defaults", ""),
		obj("admission", oam.PlacementHub),
		obj("also-runtime", oam.PlacementRuntime),
	})
	require.NoError(t, err)
	require.Len(t, groups, 2)
	require.Equal(t, "store-aux", groups[0].Name)
	require.Equal(t, oam.PlacementRuntime, groups[0].Class)
	require.Equal(t, []string{"defaults", "also-runtime"}, names(groups[0].Objects))
	require.Equal(t, "store-aux-hub", groups[1].Name)
	require.Equal(t, oam.PlacementHub, groups[1].Class)
	require.Equal(t, []string{"admission"}, names(groups[1].Objects))

	onlyHub, err := SplitAux("store-v1-aux", []map[string]interface{}{obj("controller", oam.PlacementHub)})
	require.NoError(t, err)
	require.Len(t, onlyHub, 1)
	require.Equal(t, "store-v1-aux-hub", onlyHub[0].Name)

	none, err := SplitAux("store-aux", nil)
	require.NoError(t, err)
	require.Empty(t, none)
}

var crateTopologies = Topologies{Hub: "crate-hub", Runtime: "crate-runtime"}

func crateStages() []Stage {
	return []Stage{
		{Step: "deploy-crate-hub", Override: "crate-hub-override", Class: oam.PlacementHub, Components: []string{"store-aux-hub"}},
		{Step: "deploy-crate-runtime", Override: "crate-runtime-override", Class: oam.PlacementRuntime, Components: []string{"store-aux"},
			After: []string{"deploy-crate-hub"}},
		{Step: "deploy-crate-v1-definitions", Override: "crate-v1-definitions-override", Class: oam.PlacementHub, Components: []string{"store-v1-defs"},
			After: []string{"deploy-crate-hub", "deploy-crate-runtime"}},
	}
}

func TestAssembleSendsRuntimeToEveryClusterUntilAsked(t *testing.T) {
	policies, steps := Assemble(crateStages(), nil, crateTopologies)
	require.Len(t, policies, 5)
	require.Equal(t, "crate-hub", policies[0]["name"])
	require.Equal(t, []interface{}{pkgmulticluster.Local}, policies[0]["properties"].(map[string]interface{})["clusters"])
	require.Equal(t, "crate-runtime", policies[1]["name"])
	require.Equal(t, map[string]interface{}{"clusterLabelSelector": map[string]interface{}{}}, policies[1]["properties"],
		"an empty selector matches every cluster, the hub included, and clusters that join later")
	require.Equal(t, "crate-hub-override", policies[2]["name"])
	require.Equal(t, []interface{}{"store-aux-hub"}, selector(policies[2]))
	require.Equal(t, []interface{}{"store-aux"}, selector(policies[3]))
	require.Equal(t, []interface{}{"store-v1-defs"}, selector(policies[4]))

	require.Len(t, steps, 3)
	require.Equal(t, step.DeployWorkflowStep, steps[0]["type"])
	require.Equal(t, []interface{}{"crate-hub", "crate-hub-override"}, stepPolicies(steps[0]))
	require.NotContains(t, steps[0], "dependsOn")
	require.Equal(t, []interface{}{"crate-runtime", "crate-runtime-override"}, stepPolicies(steps[1]))
	require.Equal(t, []interface{}{"deploy-crate-hub"}, steps[1]["dependsOn"])
	require.Equal(t, []interface{}{"crate-hub", "crate-v1-definitions-override"}, stepPolicies(steps[2]),
		"definitions install on the hub, after the runtime step")
	require.Equal(t, []interface{}{"deploy-crate-hub", "deploy-crate-runtime"}, steps[2]["dependsOn"])
}

func TestAssembleSkipsEmptyStages(t *testing.T) {
	stages := crateStages()
	stages[0].Components = nil

	policies, steps := Assemble(stages, nil, crateTopologies)
	require.Equal(t, []string{"crate-hub", "crate-runtime", "crate-runtime-override", "crate-v1-definitions-override"}, policyNames(policies),
		"the hub topology stays for the definitions, the empty stage's override goes")
	require.Len(t, steps, 2)
	require.Equal(t, "deploy-crate-runtime", steps[0]["name"])
	require.NotContains(t, steps[0], "dependsOn")
	require.Equal(t, []interface{}{"deploy-crate-runtime"}, steps[1]["dependsOn"])

	stages = crateStages()
	stages[1].Components = nil
	policies, steps = Assemble(stages, nil, crateTopologies)
	require.Equal(t, []string{"crate-hub", "crate-hub-override", "crate-v1-definitions-override"}, policyNames(policies),
		"no runtime stage, no runtime topology")
	require.Len(t, steps, 2)
	require.Equal(t, []interface{}{"deploy-crate-hub"}, steps[1]["dependsOn"])
}

func TestAssembleCopiesThePlacementRequest(t *testing.T) {
	stages := []Stage{{Step: "deploy-crate-runtime", Override: "crate-runtime-override", Class: oam.PlacementRuntime, Components: []string{"store-aux"}}}

	first, steps := Assemble(stages, &v1alpha1.Placement{Clusters: []string{"spoke-a", "spoke-b"}}, crateTopologies)
	second, _ := Assemble(stages, &v1alpha1.Placement{
		ClusterLabelSelector: map[string]string{"tier": "runtime"},
		AllowEmpty:           true,
	}, crateTopologies)
	emptySelector, _ := Assemble(stages, &v1alpha1.Placement{
		ClusterLabelSelector: map[string]string{},
	}, crateTopologies)

	require.Equal(t, []interface{}{"crate-runtime", "crate-runtime-override"}, stepPolicies(steps[0]))
	firstProps := first[0]["properties"].(map[string]interface{})
	require.Equal(t, []interface{}{"spoke-a", "spoke-b"}, firstProps["clusters"])
	_, hasSelector := firstProps["clusterLabelSelector"]
	require.False(t, hasSelector)

	props := second[0]["properties"].(map[string]interface{})
	_, hasClusters := props["clusters"]
	require.False(t, hasClusters)
	require.Equal(t, map[string]interface{}{"tier": "runtime"}, props["clusterLabelSelector"])
	require.Equal(t, true, props["allowEmpty"])
	_, hasNamespace := props["namespace"]
	require.False(t, hasNamespace)

	emptyProps := emptySelector[0]["properties"].(map[string]interface{})
	require.Empty(t, emptyProps["clusterLabelSelector"])
	_, hasClusters = emptyProps["clusters"]
	require.False(t, hasClusters)
}

func policyNames(policies []map[string]interface{}) []string {
	out := make([]string, len(policies))
	for i, p := range policies {
		out[i] = p["name"].(string)
	}
	return out
}

func stepPolicies(s map[string]interface{}) []interface{} {
	return s["properties"].(map[string]interface{})["policies"].([]interface{})
}

func names(objs []map[string]interface{}) []string {
	out := make([]string, len(objs))
	for i, o := range objs {
		out[i] = o["metadata"].(map[string]interface{})["name"].(string)
	}
	return out
}

func selector(policy map[string]interface{}) []interface{} {
	return policy["properties"].(map[string]interface{})["selector"].([]interface{})
}
