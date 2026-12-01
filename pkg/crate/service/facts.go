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
	utilfeature "k8s.io/apiserver/pkg/util/feature"

	"github.com/oam-dev/kubevela/pkg/crate"
	"github.com/oam-dev/kubevela/pkg/features"
)

// HubFacts are what a crate's requirements are checked against inside
// vela-core: its own version and feature gates, and the hub's version.
func HubFacts(cluster crate.Cluster) crate.Facts {
	gates := map[string]bool{}
	for _, f := range features.KubeVelaFeatures() {
		gates[string(f)] = utilfeature.DefaultMutableFeatureGate.Enabled(f)
	}
	return crate.Facts{
		VelaVersion:       cluster.VelaVersion,
		KubernetesVersion: cluster.KubernetesVersion.GitVersion,
		FeatureGates:      gates,
		Gate: func(name string) (bool, bool) {
			on, known := gates[name]
			return on, known
		},
	}
}
