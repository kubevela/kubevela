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

package appfile

import (
	"encoding/json"
	"slices"

	"github.com/kubevela/workflow/pkg/cue/process"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1alpha1"
	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/features"
)

// admissionNeutralPolicies are the policy types that change neither what a
// component renders nor where the controller renders it, other than the
// topology, whose namespaces admissionPlacements reads.
var admissionNeutralPolicies = map[string]bool{
	v1alpha1.TopologyPolicyType:       true,
	v1alpha1.GarbageCollectPolicyType: true,
	v1alpha1.ApplyOncePolicyType:      true,
	v1alpha1.SharedResourcePolicyType: true,
	v1alpha1.TakeOverPolicyType:       true,
	v1alpha1.ReadOnlyPolicyType:       true,
	v1alpha1.ResourceUpdatePolicyType: true,
	v1alpha1.DebugPolicyType:          true,
}

// admissionPlacements returns the namespaces the controller may render a's
// components for: its own and each one a topology policy names. ok is false
// when the admission render cannot stand for the controller's, and the
// output checks are left to the controller:
//
//   - a workflow step input or an override policy supplies parameters, traits
//     or types only at runtime;
//   - another policy (replication, env-binding, or one that is not built in,
//     an Application-scoped transform among them) may change the components
//     before they render;
//   - global policies may transform the Application before it renders;
//   - a topology policy's properties do not decode.
func admissionPlacements(a *Appfile) (namespaces []string, ok bool) {
	if utilfeature.DefaultMutableFeatureGate.Enabled(features.EnableGlobalPolicies) {
		return nil, false
	}
	for _, s := range a.WorkflowSteps {
		if len(s.Inputs) > 0 {
			return nil, false
		}
		for _, sub := range s.SubSteps {
			if len(sub.Inputs) > 0 {
				return nil, false
			}
		}
	}
	namespaces = []string{a.Namespace}
	for _, p := range a.Policies {
		if !admissionNeutralPolicies[p.Type] {
			return nil, false
		}
		if p.Type != v1alpha1.TopologyPolicyType {
			continue
		}
		spec := v1alpha1.TopologyPolicySpec{}
		if p.Properties != nil && len(p.Properties.Raw) > 0 {
			if err := json.Unmarshal(p.Properties.Raw, &spec); err != nil {
				return nil, false
			}
		}
		if spec.Namespace != "" && !slices.Contains(namespaces, spec.Namespace) {
			namespaces = append(namespaces, spec.Namespace)
		}
	}
	return namespaces, true
}

// confineAdmissionOutputs runs on the admission render of comp the checks the
// controller runs on every component it renders (confineTenantOutputs and
// confineSystemOutputs), so a refusal shows when the Application is admitted
// rather than as a deploy step that retries. Only objects the admission render
// produced in full are checked: one with a value known only at runtime (a
// source read, for one) is left to the controller, which checks it as it
// renders. The legacy flags apply as on the controller.
func confineAdmissionOutputs(pCtx process.Context, cli client.Client, comp *Component, placements []string) error {
	m := &types.ComponentManifest{}
	base, assists := pCtx.Output()
	if base != nil {
		if obj, err := base.Unstructured(); err == nil {
			m.ComponentOutput = obj
		}
	}
	m.ComponentOutputsAndTraits = make([]*unstructured.Unstructured, len(assists))
	for i, assist := range assists {
		if assist.Ins == nil {
			continue
		}
		if obj, err := assist.Ins.Unstructured(); err == nil {
			m.ComponentOutputsAndTraits[i] = obj
		}
	}
	if err := confineTenantOutputs(pCtx, cli, comp, placements, m, assists); err != nil {
		return err
	}
	return confineSystemOutputs(pCtx, comp, m, assists)
}
