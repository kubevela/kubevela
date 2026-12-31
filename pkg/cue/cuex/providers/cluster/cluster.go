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

// Package cluster serves `vela/cluster`: typed reads of the clusters KubeVela
// deploys to. Endpoints and credentials are never returned.
package cluster

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"sort"

	clustercommon "github.com/oam-dev/cluster-gateway/pkg/common"

	"github.com/kubevela/pkg/cue/cuex/providers"
	cuexruntime "github.com/kubevela/pkg/cue/cuex/runtime"
	"github.com/kubevela/pkg/util/runtime"
	"github.com/kubevela/pkg/util/singleton"
	"k8s.io/client-go/kubernetes/scheme"
	clusterv1 "open-cluster-management.io/api/cluster/v1"

	"github.com/oam-dev/kubevela/pkg/cue/cuex/providers/readbudget"
	"github.com/oam-dev/kubevela/pkg/multicluster"
	"github.com/oam-dev/kubevela/pkg/oam/renderscope"
)

// ProviderName is the name a template imports as `vela/cluster`.
const ProviderName = "cluster"

// maxListItems is the most clusters one call may return. A variable so tests
// can lower it.
var maxListItems = 500

// GetVars are the inputs of #Get.
type GetVars struct {
	Name string `json:"name"`
}

// ListVars are the inputs of #List.
type ListVars struct {
	Labels map[string]string `json:"labels,omitempty"`
}

// Cluster is one cluster KubeVela deploys to.
type Cluster struct {
	Name     string            `json:"name"`
	Alias    string            `json:"alias"`
	Labels   map[string]string `json:"labels"`
	Accepted bool              `json:"accepted"`
}

// GetResult is what #Get returns.
type GetResult struct {
	Cluster `json:",inline"`
	Found   bool `json:"found"`
}

// ListResult is what #List returns.
type ListResult struct {
	Clusters []Cluster `json:"clusters"`
}

type (
	// GetParams is the params of #Get.
	GetParams providers.Params[GetVars]
	// GetReturns is the returns of #Get.
	GetReturns providers.Returns[GetResult]
	// ListParams is the params of #List.
	ListParams providers.Params[ListVars]
	// ListReturns is the returns of #List.
	ListReturns providers.Returns[ListResult]
)

// The shared client reads by this scheme, and its clusters include Open Cluster
// Management's.
func init() {
	_ = clusterv1.Install(scheme.Scheme)
}

//go:embed cluster.cue
var template string

// GetTemplate returns the package's CUE template.
func GetTemplate() string { return template }

// GetProviders returns the package's functions.
func GetProviders() map[string]cuexruntime.ProviderFn {
	return map[string]cuexruntime.ProviderFn{
		"get":  cuexruntime.GenericProviderFn[GetParams, GetReturns](Get),
		"list": cuexruntime.GenericProviderFn[ListParams, ListReturns](List),
	}
}

// Package is `vela/cluster`.
var Package = runtime.Must(cuexruntime.NewInternalPackage(ProviderName, template, GetProviders()))

// Get reads one cluster.
func Get(ctx context.Context, p *GetParams) (*GetReturns, error) {
	if err := renderscope.RequirePlatform(ctx, "vela/cluster #Get"); err != nil {
		return nil, err
	}
	if p.Params.Name == "" {
		return nil, fmt.Errorf("name is required")
	}
	vc, err := multicluster.GetVirtualCluster(ctx, singleton.KubeClient.Get(), p.Params.Name)
	switch {
	case errors.Is(err, multicluster.ErrClusterNotExists):
		return &GetReturns{Returns: GetResult{Cluster: Cluster{Name: p.Params.Name, Labels: map[string]string{}}}}, nil
	case err != nil:
		return nil, fmt.Errorf("read cluster %s: %w", p.Params.Name, err)
	}
	out := GetResult{Cluster: describe(vc), Found: true}
	return &GetReturns{Returns: out}, readbudget.Reserve(ctx, readbudget.JSONSize(out))
}

// List reads the clusters that carry every label asked for, the hub first and
// the rest by name.
func List(ctx context.Context, p *ListParams) (*ListReturns, error) {
	if err := renderscope.RequirePlatform(ctx, "vela/cluster #List"); err != nil {
		return nil, err
	}
	clusters, err := multicluster.ListVirtualClusters(ctx, singleton.KubeClient.Get())
	if err != nil {
		return nil, err
	}
	out := ListResult{Clusters: make([]Cluster, 0, len(clusters))}
	for i := range clusters {
		if c := describe(&clusters[i]); carries(c.Labels, p.Params.Labels) {
			out.Clusters = append(out.Clusters, c)
		}
	}
	if len(out.Clusters) > maxListItems {
		return nil, fmt.Errorf("more than %d clusters match, the most one call may return; narrow it with labels", maxListItems)
	}
	sort.SliceStable(out.Clusters, func(i, j int) bool {
		a, b := out.Clusters[i].Name, out.Clusters[j].Name
		if (a == multicluster.ClusterLocalName) != (b == multicluster.ClusterLocalName) {
			return a == multicluster.ClusterLocalName
		}
		return a < b
	})
	return &ListReturns{Returns: out}, readbudget.Reserve(ctx, readbudget.JSONSize(out))
}

// describe leaves out the labels cluster-gateway keeps on the credential
// Secret, which say how the cluster is reached rather than what it is.
func describe(vc *multicluster.VirtualCluster) Cluster {
	c := Cluster{Name: vc.Name, Alias: vc.Alias, Labels: map[string]string{}, Accepted: vc.Accepted}
	for k, v := range vc.Labels {
		if k != clustercommon.LabelKeyClusterCredentialType && k != clustercommon.LabelKeyClusterEndpointType {
			c.Labels[k] = v
		}
	}
	return c
}

func carries(labels, want map[string]string) bool {
	for k, v := range want {
		if got, ok := labels[k]; !ok || got != v {
			return false
		}
	}
	return true
}
