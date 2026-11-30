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
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime/schema"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	"k8s.io/component-base/featuregate"

	"github.com/oam-dev/kubevela/pkg/crate"
	"github.com/oam-dev/kubevela/pkg/features"
)

// HubFacts are what a crate's requirements are checked against inside
// vela-core: its own version and feature gates, and the kinds the hub serves.
func HubFacts(cluster crate.Cluster, mapper meta.RESTMapper) crate.Facts {
	known := map[string]bool{}
	for _, f := range features.KubeVelaFeatures() {
		known[string(f)] = true
	}
	return crate.Facts{
		VelaVersion:       cluster.VelaVersion,
		KubernetesVersion: cluster.KubernetesVersion.GitVersion,
		Gate: func(name string) (bool, bool) {
			if !known[name] {
				return false, false
			}
			return utilfeature.DefaultMutableFeatureGate.Enabled(featuregate.Feature(name)), true
		},
		Serves: func(group, kind string) (bool, error) {
			_, err := mapper.RESTMapping(schema.GroupKind{Group: group, Kind: kind})
			if meta.IsNoMatchError(err) {
				return false, nil
			}
			return err == nil, err
		},
	}
}
