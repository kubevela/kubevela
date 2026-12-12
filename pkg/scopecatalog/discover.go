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

package scopecatalog

import (
	"context"
	"strings"
	"time"

	"github.com/kubevela/pkg/multicluster"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
	"k8s.io/klog/v2"
)

var crdResource = schema.GroupVersionResource{Group: "apiextensions.k8s.io", Version: "v1", Resource: "customresourcedefinitions"}

// discoveryTimeout bounds each request of a discovery, which runs during a render: discovery
// calls take no context, so a cluster that does not answer would otherwise hold the render.
var discoveryTimeout = 30 * time.Second

// NewDiscoverer returns a Discoverer that asks each cluster's API server,
// the hub directly and a managed cluster through cluster-gateway, with cfg.
func NewDiscoverer(cfg *rest.Config) Discoverer {
	return func(ctx context.Context, cluster string) (map[schema.GroupKind]Entry, error) {
		c := rest.CopyConfig(cfg)
		if c.Timeout == 0 || c.Timeout > discoveryTimeout {
			c.Timeout = discoveryTimeout
		}
		if !multicluster.IsLocal(cluster) {
			c.Wrap(multicluster.NewTransportWrapper(multicluster.ForCluster(cluster)))
		}
		dc, err := discovery.NewDiscoveryClientForConfig(c)
		if err != nil {
			return nil, err
		}
		lists, err := dc.ServerPreferredResources()
		if err != nil && !discovery.IsGroupDiscoveryFailedError(err) {
			return nil, err
		}
		if err != nil {
			// Groups that answered are still right; one that did not (an
			// unavailable aggregated API) is retried on the next refresh.
			klog.V(4).InfoS("scope catalogue: some API groups could not be discovered", "cluster", cluster, "err", err)
		}
		out := map[schema.GroupKind]Entry{}
		for _, list := range lists {
			gv, perr := schema.ParseGroupVersion(list.GroupVersion)
			if perr != nil {
				continue
			}
			for _, r := range list.APIResources {
				if strings.Contains(r.Name, "/") || r.Kind == "" {
					continue
				}
				out[schema.GroupKind{Group: gv.Group, Kind: r.Kind}] = Entry{Namespaced: r.Namespaced}
			}
		}
		addCRDUIDs(ctx, c, cluster, out)
		return out, nil
	}
}

// addCRDUIDs records the uid of each discovered kind's CRD. Without access
// to CRDs the kinds are kept without uids, so a recreated CRD is noticed
// only when its kind changes scope in discovery.
func addCRDUIDs(ctx context.Context, cfg *rest.Config, cluster string, kinds map[schema.GroupKind]Entry) {
	dyn, err := dynamic.NewForConfig(cfg)
	if err != nil {
		return
	}
	list, err := dyn.Resource(crdResource).List(ctx, metav1.ListOptions{})
	if err != nil {
		klog.V(4).InfoS("scope catalogue: cannot list CRDs", "cluster", cluster, "err", err)
		return
	}
	for _, item := range list.Items {
		group, _, _ := unstructured.NestedString(item.Object, "spec", "group")
		kind, _, _ := unstructured.NestedString(item.Object, "spec", "names", "kind")
		gk := schema.GroupKind{Group: group, Kind: kind}
		if e, ok := kinds[gk]; ok {
			e.CRDUID = string(item.GetUID())
			kinds[gk] = e
		}
	}
}
