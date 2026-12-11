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

// Package kuberead serves `vela/kube` to SourceDefinitions with the writes
// removed.
//
// The upstream package offers #Get, #List, #Apply and #Patch under one name. A
// source is a cached, shared read - one resolution serves every Application with
// the same key - so #Apply from a source writes to the cluster on every cache
// miss, under the controller's identity, from something an author bound
// expecting a read. Restricting the package set is not enough when a single
// package carries both.
//
// The name is still "kube", so `import "vela/kube"` in a source template
// resolves here and `kube.#Apply` is an undefined field, refused when the
// definition is applied rather than on its first resolve.
package kuberead

import (
	"context"
	_ "embed"
	"fmt"

	"github.com/kubevela/pkg/cue/cuex/providers/kube"
	cuexruntime "github.com/kubevela/pkg/cue/cuex/runtime"
	"github.com/kubevela/pkg/multicluster"
	"github.com/kubevela/pkg/util/runtime"
	"github.com/kubevela/pkg/util/singleton"
	"github.com/kubevela/workflow/pkg/utils/httpguard"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/oam-dev/kubevela/pkg/cue/cuex/providers/readbudget"
)

// ProviderName is the name a source template imports as `vela/kube`.
const ProviderName = "kube"

// maxListItems is the most objects one #List may return. A variable so tests can lower it.
var maxListItems int64 = 1000

// listPageSize is the most objects one #List asks the API server for at a time. The client a
// source reads with (singleton.KubeClient) is not the controller's informer cache but a direct
// client, so every object listed is a fresh decode of the API server's response, held until the
// list is sized. Reading in pages, and stopping at the first page past the object or byte bound,
// keeps that to the byte bound plus one page, rather than maxListItems objects of any size. A
// variable so tests can lower it.
var listPageSize int64 = 50

//go:embed kube.cue
var template string

// Package is `vela/kube` with only the reading actions registered.
var Package = runtime.Must(cuexruntime.NewInternalPackage(ProviderName, template,
	map[string]cuexruntime.ProviderFn{
		"get":  cuexruntime.GenericProviderFn[kube.ResourceParams, kube.ResourceReturns](Get),
		"list": cuexruntime.GenericProviderFn[kube.ListParams, kube.ListReturns](List),
	}))

// Get is kube.#Get. The object read is charged (readbudget.Reserve) before CUE is handed it,
// as an HTTP response is: a caller that bounds what CUE parses (a source resolution) refuses
// it there.
func Get(ctx context.Context, params *kube.ResourceParams) (*kube.ResourceReturns, error) {
	ret, err := kube.Get(ctx, params)
	if err != nil {
		return nil, err
	}
	if err := readbudget.Reserve(ctx, readbudget.JSONSize(ret.Returns.Object)); err != nil {
		return nil, err
	}
	return ret, nil
}

// List is kube.#List, bounded: it returns at most maxListItems objects, and no more bytes, as
// JSON, than an HTTP response may hold (--max-workflow-http-response-bytes), which is what a
// source can read with vela/http. A larger list is refused, never cut short, since a partial
// list would read as the whole one. It reads in pages of listPageSize and refuses at the first
// page past either bound, so a list of many large objects is not read whole before it is
// refused. What it returns is charged like Get's object.
func List(ctx context.Context, listParams *kube.ListParams) (*kube.ListReturns, error) {
	params := listParams.Params
	if params.Resource == nil {
		return nil, fmt.Errorf("resource is required")
	}
	ctx = multicluster.WithCluster(ctx, params.Cluster)
	var filters []client.ListOption
	if params.Filter != nil && params.Filter.Namespace != "" {
		filters = append(filters, client.InNamespace(params.Filter.Namespace))
	}
	if params.Filter != nil && params.Filter.MatchingLabels != nil {
		filters = append(filters, client.MatchingLabels(params.Filter.MatchingLabels))
	}
	tooMany := func() error {
		return fmt.Errorf("listing %s %s returns more than %d objects, the most one list may return; narrow it with filter.namespace or filter.matchingLabels",
			params.Resource.GetAPIVersion(), params.Resource.GetKind(), maxListItems)
	}

	cli := singleton.KubeClient.Get()
	var items []unstructured.Unstructured
	var itemsSize int64
	var page *unstructured.UnstructuredList
	continueToken := ""
	for requests := int64(0); ; requests++ {
		// A server that keeps handing back a token with nothing under it would keep this
		// loop going; every page but the last holds at least one object, so this is past it.
		if requests > maxListItems {
			return nil, tooMany()
		}
		page = &unstructured.UnstructuredList{Object: map[string]interface{}{
			"apiVersion": params.Resource.GetAPIVersion(),
			"kind":       params.Resource.GetKind(),
		}}
		// Never more than one past the bound in all, to tell a list at the bound from a
		// longer one.
		limit := min(listPageSize, maxListItems+1-int64(len(items)))
		opts := append([]client.ListOption{client.Limit(limit), client.Continue(continueToken)}, filters...)
		if err := cli.List(ctx, page, opts...); err != nil {
			return nil, err
		}
		for i := range page.Items {
			itemsSize += readbudget.JSONSize(page.Items[i].Object) + 1
		}
		items = append(items, page.Items...)
		page.Items = nil
		if int64(len(items)) > maxListItems {
			return nil, tooMany()
		}
		if size := readbudget.JSONSize(page.Object) + itemsSize; size > httpguard.MaxResponseBytes {
			return nil, fmt.Errorf("listing %s %s returns more than %d bytes, the most one list may return (--max-workflow-http-response-bytes); narrow it with filter.namespace or filter.matchingLabels",
				params.Resource.GetAPIVersion(), params.Resource.GetKind(), httpguard.MaxResponseBytes)
		}
		if continueToken = page.GetContinue(); continueToken == "" {
			break
		}
	}
	page.Items = items
	if err := readbudget.Reserve(ctx, readbudget.JSONSize(page.Object)+itemsSize); err != nil {
		return nil, err
	}
	return &kube.ListReturns{Returns: page}, nil
}
