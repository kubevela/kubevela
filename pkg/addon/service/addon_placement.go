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
	"fmt"

	"k8s.io/apimachinery/pkg/runtime"

	common2 "github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1alpha1"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	pkgaddon "github.com/oam-dev/kubevela/pkg/addon"
	"github.com/oam-dev/kubevela/pkg/policy/placement"
)

// addonPlacementPolicy is the base name of the topology policy a type: addon
// placement adds. A name the addon already uses gets a numeric suffix.
const addonPlacementPolicy = "addon-placement"

// applyAddonPlacement turns the installer's placement on a type: addon
// component into the addon's placement. The addon gets a topology policy built
// from it, and every imported crate that sets no placement of its own gets
// the same placement, so the crate's runtime objects follow the addon.
//
// An addon that defines its own topology policy decides where it goes, usually
// from its own parameters, so a placement request is refused rather than
// silently replacing or ignoring the author's topology. An addon that defines
// its own workflow is refused too: its deploy steps name their own policies,
// so the new topology would never take effect. A nil place changes nothing.
func applyAddonPlacement(app *v1beta1.Application, addonName string, place *v1alpha1.Placement, crateComps []common2.ApplicationComponent) error {
	if place == nil {
		return nil
	}
	used := make(map[string]bool, len(app.Spec.Policies))
	for _, p := range app.Spec.Policies {
		if p.Type == v1alpha1.TopologyPolicyType {
			return fmt.Errorf("addon %q places itself with its topology policy %q, so placement cannot be set; use the addon's own parameters instead", addonName, p.Name)
		}
		used[p.Name] = true
	}
	if wf := app.Spec.Workflow; wf != nil && (wf.Ref != "" || len(wf.Steps) > 0) {
		return fmt.Errorf("addon %q defines its own workflow, so placement cannot be set; use the addon's own parameters instead", addonName)
	}
	props := placement.TopologyProperties(*place)
	raw, err := json.Marshal(props)
	if err != nil {
		return fmt.Errorf("encode placement for addon %q: %w", addonName, err)
	}
	app.Spec.Policies = append(app.Spec.Policies, v1beta1.AppPolicy{
		Name:       pkgaddon.ClaimName(addonPlacementPolicy, used),
		Type:       v1alpha1.TopologyPolicyType,
		Properties: &runtime.RawExtension{Raw: raw},
	})

	for i := range crateComps {
		var compProps map[string]interface{}
		if crateComps[i].Properties != nil && len(crateComps[i].Properties.Raw) > 0 {
			if err := json.Unmarshal(crateComps[i].Properties.Raw, &compProps); err != nil {
				return fmt.Errorf("read crate component %q of addon %q: %w", crateComps[i].Name, addonName, err)
			}
		}
		if compProps == nil {
			compProps = map[string]interface{}{}
		}
		if _, own := compProps["placement"]; own {
			continue
		}
		compProps["placement"] = props
		b, err := json.Marshal(compProps)
		if err != nil {
			return fmt.Errorf("encode crate component %q of addon %q: %w", crateComps[i].Name, addonName, err)
		}
		crateComps[i].Properties = &runtime.RawExtension{Raw: b}
	}
	return nil
}
