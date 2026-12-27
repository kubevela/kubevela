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
	"strings"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1alpha1"
	"github.com/oam-dev/kubevela/pkg/crate"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/policy/placement"
)

// InstalledAuxiliary reads the auxiliary objects of each line from app, the
// crate Application RenderApplication last rendered for crateName, with where
// each installed. A line's tier is <crate>-<line>-aux. A flat render installs
// it on the hub; a partitioned one, which carries a workflow, installs it on
// the runtime clusters and its <crate>-<line>-aux-hub tier on the hub.
func InstalledAuxiliary(app map[string]interface{}, crateName string) []crate.Installed {
	spec, _ := app["spec"].(map[string]interface{})
	comps, _ := spec["components"].([]interface{})
	_, partitioned := spec["workflow"]
	var out []crate.Installed
	for _, c := range comps {
		comp, _ := c.(map[string]interface{})
		name, _ := comp["name"].(string)
		tier, ok := strings.CutPrefix(name, crateName+"-")
		if !ok {
			continue
		}
		line, class := auxiliaryTierLine(tier, partitioned)
		if line == "" {
			continue
		}
		props, _ := comp["properties"].(map[string]interface{})
		objects, _ := props["objects"].([]interface{})
		for _, o := range objects {
			if obj, ok := o.(map[string]interface{}); ok {
				out = append(out, crate.Installed{Line: line, Auxiliary: true, Placement: class, Object: deepCopyMap(obj)})
			}
		}
	}
	return out
}

// InstalledCrateAuxiliary reads the crate-level auxiliary objects from app,
// the crate Application RenderApplication last rendered for crateName, with
// where each installed. Its tier is <crate>-aux: on the hub in a flat render,
// on the runtime clusters in a partitioned one, whose <crate>-aux-hub tier
// installs on the hub.
func InstalledCrateAuxiliary(app map[string]interface{}, crateName string) []crate.Installed {
	spec, _ := app["spec"].(map[string]interface{})
	comps, _ := spec["components"].([]interface{})
	_, partitioned := spec["workflow"]
	var out []crate.Installed
	for _, c := range comps {
		comp, _ := c.(map[string]interface{})
		name, _ := comp["name"].(string)
		var class string
		switch {
		case partitioned && name == crateName+"-aux"+placement.HubSuffix:
			class = oam.PlacementHub
		case partitioned && name == crateName+"-aux":
			class = oam.PlacementRuntime
		case name == crateName+"-aux":
			class = oam.PlacementHub
		default:
			continue
		}
		props, _ := comp["properties"].(map[string]interface{})
		objects, _ := props["objects"].([]interface{})
		for _, o := range objects {
			if obj, ok := o.(map[string]interface{}); ok {
				out = append(out, crate.Installed{Auxiliary: true, Placement: class, Object: deepCopyMap(obj)})
			}
		}
	}
	return out
}

// InstalledPlacement is the placement app, a crate Application
// RenderApplication rendered, put its runtime objects at, read from its
// runtime topology policy; nil when it has none.
func InstalledPlacement(app map[string]interface{}) *v1alpha1.Placement {
	spec, _ := app["spec"].(map[string]interface{})
	policies, _ := spec["policies"].([]interface{})
	for _, p := range policies {
		policy, _ := p.(map[string]interface{})
		if policy["name"] != crateTopologies.Runtime || policy["type"] != v1alpha1.TopologyPolicyType {
			continue
		}
		raw, err := json.Marshal(policy["properties"])
		if err != nil {
			return nil
		}
		place := &v1alpha1.Placement{}
		if json.Unmarshal(raw, place) != nil {
			return nil
		}
		return place
	}
	return nil
}

// auxiliaryTierLine is the line a tier named <line>-aux, or <line>-aux-hub,
// below the crate's name installs the auxiliary objects of, and where it
// installs them; empty for any other tier.
func auxiliaryTierLine(tier string, partitioned bool) (line, class string) {
	if l, ok := strings.CutSuffix(tier, "-aux"+placement.HubSuffix); ok && partitioned {
		return l, oam.PlacementHub
	}
	l, ok := strings.CutSuffix(tier, "-aux")
	if !ok {
		return "", ""
	}
	if partitioned {
		return l, oam.PlacementRuntime
	}
	return l, oam.PlacementHub
}
