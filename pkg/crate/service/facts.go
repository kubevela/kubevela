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
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/restmapper"

	"github.com/oam-dev/kubevela/pkg/crate"
	"github.com/oam-dev/kubevela/pkg/features"
)

// HubFacts are what a crate's requirements are checked against inside
// vela-core: its own version and feature gates, and the kinds the hub serves.
func HubFacts(cluster crate.Cluster, mapper meta.RESTMapper) crate.Facts {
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
		Serves: func(group, kind string) (bool, error) {
			_, err := mapper.RESTMapping(schema.GroupKind{Group: group, Kind: kind})
			if meta.IsNoMatchError(err) {
				return false, nil
			}
			return err == nil, err
		},
	}
}

// DiscoveryMapper maps kinds from the hub's discovery, read once, when the
// mapper is first used. A long-lived client's own mapper only refreshes on a
// miss, so it keeps a kind served after its CRD is deleted: each read of the
// hub takes a new DiscoveryMapper instead. An API group whose discovery fails
// (an aggregated API that is down) is left out and the rest are kept.
func DiscoveryMapper(newClient func() (discovery.DiscoveryInterface, error)) meta.RESTMapper {
	return meta.NewLazyRESTMapperLoader(func() (meta.RESTMapper, error) {
		dc, err := newClient()
		if err != nil {
			return nil, err
		}
		groups, err := restmapper.GetAPIGroupResources(dc)
		if err != nil && !discovery.IsGroupDiscoveryFailedError(err) {
			return nil, err
		}
		return restmapper.NewDiscoveryRESTMapper(groups), nil
	})
}

// HubMapper is a DiscoveryMapper over config.
func HubMapper(config *rest.Config) meta.RESTMapper {
	return DiscoveryMapper(func() (discovery.DiscoveryInterface, error) {
		return discovery.NewDiscoveryClientForConfig(config)
	})
}
