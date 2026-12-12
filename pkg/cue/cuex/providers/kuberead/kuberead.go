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
	"strings"

	"github.com/kubevela/pkg/cue/cuex/providers/kube"
	cuexruntime "github.com/kubevela/pkg/cue/cuex/runtime"
	"github.com/kubevela/pkg/multicluster"
	"github.com/kubevela/pkg/util/runtime"
	"github.com/kubevela/pkg/util/singleton"
	"github.com/kubevela/workflow/pkg/utils/httpguard"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apiserver/pkg/endpoints/request"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/oam-dev/kubevela/pkg/auth"
	"github.com/oam-dev/kubevela/pkg/cue/cuex/providers/readbudget"
	"github.com/oam-dev/kubevela/pkg/oam/renderscope"
	"github.com/oam-dev/kubevela/pkg/utils/kubeconfig"
)

// ProviderName is the name a source template imports as `vela/kube`.
const ProviderName = "kube"

// maxListItems is the most objects one #List may return. A variable so tests can lower it.
var maxListItems int64 = 1000

// listPageSize is the most objects one #List asks the API server for at a time. The client a
// source reads with (singleton.KubeClient, or ClusterClient on a managed cluster) is not the
// controller's informer cache but a direct client, so every object listed is a fresh decode of
// the API server's response, held until the list is sized. Reading in pages, and stopping at
// the first page past the object or byte bound, keeps that to the byte bound plus one page,
// rather than maxListItems objects of any size. A variable so tests can lower it.
var listPageSize int64 = 50

// ClusterClient is the client a read of a managed cluster goes through. A hub read uses
// singleton.KubeClient, which in vela-core is a plain client on the hub's config: it ignores
// the cluster a read names (multicluster.WithCluster), so a read of a managed cluster through
// it is answered by the hub. This one routes a read that names a cluster through
// cluster-gateway, as the controller's own client does (--cluster-gateway-url included). A
// variable so a test harness can serve every cluster from its own client.
var ClusterClient = singleton.NewSingletonE[client.Client](newClusterClient)

// newClusterClient builds ClusterClient on the shared config. Without a usable kubeconfig (an
// offline vela dry-run) the shared config exits the process, so such a render keeps reading
// whatever singleton.KubeClient serves, as it did before.
func newClusterClient() (client.Client, error) {
	if !kubeconfig.Available() {
		return singleton.KubeClient.Get(), nil
	}
	return newGatewayClient(singleton.KubeConfig.Get(), multicluster.DefaultClusterGatewayClientOptions, multicluster.DefaultDisableRemoteClusterClient)
}

// newGatewayClient is a client on hub that sends a read of a managed cluster through
// cluster-gateway, as kubevela/pkg's multicluster.NewClient does for the controller, acting as
// the user on the read's context (auth.NewImpersonatingRoundTripper, as the controller's own
// config is wrapped). Under authentication cluster-gateway runs with ClientIdentityPenetration
// and passes the caller's identity on to the managed cluster, so a read sent as the
// controller's ServiceAccount arrives there as an identity the cluster grants nothing.
func newGatewayClient(hub *rest.Config, gateway multicluster.ClusterGatewayClientOptions, disableRemoteClusterClient bool) (client.Client, error) {
	cfg := rest.CopyConfig(hub)
	cfg.Wrap(auth.NewImpersonatingRoundTripper)
	return multicluster.NewClient(cfg, multicluster.ClientOptions{
		Options:                    client.Options{Scheme: scheme.Scheme},
		ClusterGateway:             gateway,
		DisableRemoteClusterClient: disableRemoteClusterClient,
	})
}

// clientFor is the client a read of cluster goes through, and the context to read with: the
// shared hub client for the hub, ClusterClient for any other, reading as the user the
// controller dispatches to that cluster as. That is the user on ctx (auth.ContextWithUserInfo,
// which the workflow sets), or else the Application's (auth.WithApplicationIdentity, which every
// reconcile records). With neither named, the read is the controller's own, as before.
func clientFor(ctx context.Context, cluster string) (context.Context, client.Client) {
	ctx = multicluster.WithCluster(ctx, cluster)
	if multicluster.IsLocal(cluster) {
		return ctx, singleton.KubeClient.Get()
	}
	if _, named := auth.NamedUserFrom(ctx); !named {
		if id, ok := auth.ApplicationIdentityFrom(ctx); ok && id.User != nil && id.User.GetName() != "" {
			ctx = request.WithUser(ctx, id.User)
		}
	}
	return ctx, ClusterClient.Get()
}

//go:embed kube.cue
var template string

// Package is `vela/kube` with only the reading actions registered.
var Package = runtime.Must(cuexruntime.NewInternalPackage(ProviderName, template,
	map[string]cuexruntime.ProviderFn{
		"get":  cuexruntime.GenericProviderFn[kube.ResourceParams, kube.ResourceReturns](Get),
		"list": cuexruntime.GenericProviderFn[kube.ListParams, kube.ListReturns](List),
	}))

// Get is kube.#Get confined to the hub Application's namespace and the
// namespaces that grant it read access (renderscope.CheckRead), and bounded
// like boundedGet. A render that records no Application namespace is refused.
func Get(ctx context.Context, p *kube.ResourceParams) (*kube.ResourceReturns, error) {
	if err := checkGet(ctx, p); err != nil {
		return nil, err
	}
	return boundedGet(ctx, p)
}

// List is kube.#List confined like Get, and bounded like boundedList. A list
// across every namespace is refused.
func List(ctx context.Context, p *kube.ListParams) (*kube.ListReturns, error) {
	if err := checkList(ctx, p); err != nil {
		return nil, err
	}
	return boundedList(ctx, p)
}

// checkGet holds a #Get to the read rule of the render's scope.
func checkGet(ctx context.Context, p *kube.ResourceParams) error {
	return renderscope.CheckRead(ctx, renderscope.TargetOf(singleton.KubeClient.Get(), p.Params.Cluster, p.Params.Resource))
}

// checkList holds a #List to the read rule of the render's scope.
func checkList(ctx context.Context, p *kube.ListParams) error {
	var ns string
	if p.Params.Filter != nil {
		ns = p.Params.Filter.Namespace
	}
	return renderscope.CheckRead(ctx, renderscope.ListTargetOf(singleton.KubeClient.Get(), p.Params.Cluster, p.Params.Resource, ns))
}

// workloadGet and workloadList are the upstream kube.#Get and kube.#List
// confined like Get and List, for the packages that serve component, trait,
// policy and step templates.
func workloadGet(ctx context.Context, p *kube.ResourceParams) (*kube.ResourceReturns, error) {
	if err := checkGet(ctx, p); err != nil {
		return nil, err
	}
	return GetOnCluster(ctx, p)
}

func workloadList(ctx context.Context, p *kube.ListParams) (*kube.ListReturns, error) {
	if err := checkList(ctx, p); err != nil {
		return nil, err
	}
	return ListOnCluster(ctx, p)
}

// getIfScoped and listIfScoped confine a read only when the call carries a
// render scope. The default compiler also serves callers that render no
// definition (CUE conversion, schema generation, the CLI's VelaQL views),
// which have none; in vela-core (renderscope.SetScopeRequired) such a read is
// refused instead.
func getIfScoped(ctx context.Context, p *kube.ResourceParams) (*kube.ResourceReturns, error) {
	if _, ok := renderscope.From(ctx); !ok {
		if err := renderscope.CheckUnscoped(ctx, renderscope.Read, describe(p.Params.Resource)); err != nil {
			return nil, err
		}
		return GetOnCluster(ctx, p)
	}
	return workloadGet(ctx, p)
}

func listIfScoped(ctx context.Context, p *kube.ListParams) (*kube.ListReturns, error) {
	if _, ok := renderscope.From(ctx); !ok {
		if err := renderscope.CheckUnscoped(ctx, renderscope.Read, describe(p.Params.Resource)); err != nil {
			return nil, err
		}
		return ListOnCluster(ctx, p)
	}
	return workloadList(ctx, p)
}

func applyIfScoped(ctx context.Context, p *kube.ResourceParams) (*kube.ResourceReturns, error) {
	if err := checkWriteIfScoped(ctx, p.Params.Cluster, p.Params.Resource); err != nil {
		return nil, err
	}
	return kube.Apply(ctx, p)
}

func patchIfScoped(ctx context.Context, p *kube.PatchParams) (*kube.ResourceReturns, error) {
	if err := checkWriteIfScoped(ctx, p.Params.Cluster, p.Params.Resource); err != nil {
		return nil, err
	}
	return kube.Patch(ctx, p)
}

// checkWriteIfScoped refuses an unscoped write in vela-core, and holds a scoped one to the
// write rule of the definition the scope records, as every other definition write is.
func checkWriteIfScoped(ctx context.Context, cluster string, obj *unstructured.Unstructured) error {
	if _, ok := renderscope.From(ctx); !ok {
		return renderscope.CheckUnscoped(ctx, renderscope.Write, describe(obj))
	}
	t := renderscope.TargetOf(singleton.KubeClient.Get(), cluster, obj)
	if t.Namespaced && t.Namespace == "" {
		t.Namespace = metav1.NamespaceDefault // as the kube provider writes it
	}
	return renderscope.CheckWrite(ctx, t)
}

// describe names obj for a refusal message.
func describe(obj *unstructured.Unstructured) string {
	if obj == nil {
		return "an object"
	}
	what := obj.GetKind()
	if ns := obj.GetNamespace(); ns != "" {
		what += " " + ns + "/" + obj.GetName()
	} else if obj.GetName() != "" {
		what += " " + obj.GetName()
	}
	return what
}

// DefaultPackage is `vela/kube` for the default compiler: the upstream package
// with #Get and #List confined whenever a render scope is recorded.
var DefaultPackage = runtime.Must(cuexruntime.NewInternalPackage(ProviderName, strings.Join(kube.Package.GetTemplates(), "\n"),
	map[string]cuexruntime.ProviderFn{
		"apply": cuexruntime.GenericProviderFn[kube.ResourceParams, kube.ResourceReturns](applyIfScoped),
		"patch": cuexruntime.GenericProviderFn[kube.PatchParams, kube.ResourceReturns](patchIfScoped),
		"get":   cuexruntime.GenericProviderFn[kube.ResourceParams, kube.ResourceReturns](getIfScoped),
		"list":  cuexruntime.GenericProviderFn[kube.ListParams, kube.ListReturns](listIfScoped),
	}))

// GetOnCluster is the upstream kube.#Get, unconfined, reading the cluster it names (see
// ClusterClient). The upstream provider reads through singleton.KubeClient, which reaches only
// the hub in vela-core.
func GetOnCluster(ctx context.Context, p *kube.ResourceParams) (*kube.ResourceReturns, error) {
	params := p.Params
	if params.Resource == nil {
		return nil, fmt.Errorf("resource is required")
	}
	ctx, cli := clientFor(ctx, params.Cluster)
	if err := cli.Get(ctx, client.ObjectKeyFromObject(params.Resource), params.Resource); err != nil {
		return nil, err
	}
	return &kube.ResourceReturns{Returns: params.Resource}, nil
}

// ListOnCluster is the upstream kube.#List, unconfined and unbounded, reading the cluster it
// names, as GetOnCluster does.
func ListOnCluster(ctx context.Context, p *kube.ListParams) (*kube.ListReturns, error) {
	params := p.Params
	if params.Resource == nil {
		return nil, fmt.Errorf("resource is required")
	}
	ctx, cli := clientFor(ctx, params.Cluster)
	var opts []client.ListOption
	if params.Filter != nil && params.Filter.Namespace != "" {
		opts = append(opts, client.InNamespace(params.Filter.Namespace))
	}
	if params.Filter != nil && params.Filter.MatchingLabels != nil {
		opts = append(opts, client.MatchingLabels(params.Filter.MatchingLabels))
	}
	ret := &kube.ListReturns{Returns: &unstructured.UnstructuredList{Object: params.Resource.Object}}
	if err := cli.List(ctx, ret.Returns, opts...); err != nil {
		return ret, err
	}
	return ret, nil
}

// boundedGet is kube.#Get. The object read is charged (readbudget.Reserve) before CUE is handed it,
// as an HTTP response is: a caller that bounds what CUE parses (a source resolution) refuses
// it there.
func boundedGet(ctx context.Context, params *kube.ResourceParams) (*kube.ResourceReturns, error) {
	ret, err := GetOnCluster(ctx, params)
	if err != nil {
		return nil, err
	}
	if err := readbudget.Reserve(ctx, readbudget.JSONSize(ret.Returns.Object)); err != nil {
		return nil, err
	}
	return ret, nil
}

// boundedList is kube.#List, bounded: it returns at most maxListItems objects, and no more bytes, as
// JSON, than an HTTP response may hold (--max-workflow-http-response-bytes), which is what a
// source can read with vela/http. A larger list is refused, never cut short, since a partial
// list would read as the whole one. It reads in pages of listPageSize and refuses at the first
// page past either bound, so a list of many large objects is not read whole before it is
// refused. What it returns is charged like Get's object.
func boundedList(ctx context.Context, listParams *kube.ListParams) (*kube.ListReturns, error) {
	params := listParams.Params
	if params.Resource == nil {
		return nil, fmt.Errorf("resource is required")
	}
	ctx, cli := clientFor(ctx, params.Cluster)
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
