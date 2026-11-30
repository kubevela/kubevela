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
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	"k8s.io/client-go/discovery"
	fakediscovery "k8s.io/client-go/discovery/fake"
	clienttesting "k8s.io/client-go/testing"
	featuregatetesting "k8s.io/component-base/featuregate/testing"

	"github.com/oam-dev/kubevela/pkg/crate"
	"github.com/oam-dev/kubevela/pkg/crate/service/api"
	"github.com/oam-dev/kubevela/pkg/features"
)

func TestHubFacts(t *testing.T) {
	featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultMutableFeatureGate, features.EnableDefinitionInheritance, true)
	mapper := meta.NewDefaultRESTMapper([]schema.GroupVersion{{Group: "x.io", Version: "v1"}})
	mapper.Add(schema.GroupVersionKind{Group: "x.io", Version: "v1", Kind: "Thing"}, meta.RESTScopeNamespace)
	f := HubFacts(crate.Cluster{VelaVersion: "v1.12.0", KubernetesVersion: crate.Version{GitVersion: "v1.31.2"}}, mapper)

	assert.Equal(t, "v1.12.0", f.VelaVersion)
	assert.Equal(t, "v1.31.2", f.KubernetesVersion)
	on, known := f.Gate(string(features.EnableDefinitionInheritance))
	assert.True(t, on)
	assert.True(t, known)
	on, known = f.Gate(string(features.EnableCueValidation))
	assert.False(t, on)
	assert.True(t, known)
	_, known = f.Gate("EnableTimeTravel")
	assert.False(t, known)
	served, err := f.Serves("x.io", "Thing")
	require.NoError(t, err)
	assert.True(t, served)
	served, err = f.Serves("y.io", "Other")
	require.NoError(t, err)
	assert.False(t, served)
}

func TestRenderCrateRefusesUnmetRequirements(t *testing.T) {
	c := fixtureCrate()
	c.Requirements = crate.Requirements{APIs: []crate.APIRef{{Group: "y.io", Kind: "Other"}}}
	r := &rendererImpl{
		fetchFn:   func(context.Context, string, string, string) (*crate.Crate, error) { return c, nil },
		clusterFn: func() (crate.Cluster, error) { return crate.Cluster{}, nil },
		factsFn: func(crate.Cluster) crate.Facts {
			return crate.Facts{Serves: func(string, string) (bool, error) { return false, nil }}
		},
	}
	_, err := r.RenderCrate(context.Background(), api.CrateRequest{Crate: "s3"})
	require.Error(t, err)
	assert.True(t, errors.Is(err, crate.ErrRequirementNotMet))
	assert.Contains(t, err.Error(), "needs the API Other.y.io")
}

// gatewayDiscovery serves the Gateway API, or not once served is false; a
// group named in failing fails its discovery, as an aggregated API that is
// down does.
type gatewayDiscovery struct {
	*fakediscovery.FakeDiscovery
	failing string
}

func (d *gatewayDiscovery) ServerGroupsAndResources() ([]*metav1.APIGroup, []*metav1.APIResourceList, error) {
	groups, resources, err := d.FakeDiscovery.ServerGroupsAndResources()
	if err != nil || d.failing == "" {
		return groups, resources, err
	}
	gv := schema.GroupVersion{Group: d.failing, Version: "v1"}
	return groups, resources, &discovery.ErrGroupDiscoveryFailed{Groups: map[schema.GroupVersion]error{gv: errors.New("service unavailable")}}
}

func newGatewayDiscovery() *gatewayDiscovery {
	return &gatewayDiscovery{FakeDiscovery: &fakediscovery.FakeDiscovery{Fake: &clienttesting.Fake{Resources: []*metav1.APIResourceList{{
		GroupVersion: "gateway.networking.k8s.io/v1",
		APIResources: []metav1.APIResource{{Name: "gateways", Kind: "Gateway", Namespaced: true}},
	}}}}}
}

func TestDiscoveryMapperSeesWhatTheHubServesWhenItIsRead(t *testing.T) {
	dc := newGatewayDiscovery()
	serves := func(m meta.RESTMapper) bool {
		_, err := m.RESTMapping(schema.GroupKind{Group: "gateway.networking.k8s.io", Kind: "Gateway"})
		if meta.IsNoMatchError(err) {
			return false
		}
		require.NoError(t, err)
		return true
	}

	before := DiscoveryMapper(func() (discovery.DiscoveryInterface, error) { return dc, nil })
	assert.True(t, serves(before))

	dc.Resources = nil
	assert.True(t, serves(before), "one read is one snapshot")
	assert.False(t, serves(DiscoveryMapper(func() (discovery.DiscoveryInterface, error) { return dc, nil })), "the next read sees the CRD gone")
}

func TestDiscoveryMapperKeepsWhatAnAggregatedAPIThatIsDownLeaves(t *testing.T) {
	dc := newGatewayDiscovery()
	dc.failing = "cluster.core.oam.dev"
	m := DiscoveryMapper(func() (discovery.DiscoveryInterface, error) { return dc, nil })
	_, err := m.RESTMapping(schema.GroupKind{Group: "gateway.networking.k8s.io", Kind: "Gateway"})
	require.NoError(t, err)
}

func TestDiscoveryMapperReportsAClientItCannotMake(t *testing.T) {
	m := DiscoveryMapper(func() (discovery.DiscoveryInterface, error) { return nil, errors.New("no config") })
	_, err := m.RESTMapping(schema.GroupKind{Group: "gateway.networking.k8s.io", Kind: "Gateway"})
	require.ErrorContains(t, err, "no config")
}
