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

// Package kuberead serves `vela/kube` with its reads confined to the hub
// Application's namespace and the namespaces that grant it read access
// (pkg/oam/renderscope).
//
// Package has the reads only: `kube.#Apply` is an undefined field there.
// DefaultPackage is the full upstream package with the reads confined and
// scoped writes checked.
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
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apiserver/pkg/endpoints/request"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/oam-dev/kubevela/pkg/auth"
	"github.com/oam-dev/kubevela/pkg/oam/renderscope"
	"github.com/oam-dev/kubevela/pkg/utils/kubeconfig"
)

// ProviderName is the name a template imports as `vela/kube`.
const ProviderName = "kube"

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
	if u, ok := request.UserFrom(ctx); !ok || u == nil || u.GetName() == "" {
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
// namespaces that grant it read access (renderscope.CheckRead). A render that
// records no Application namespace is refused.
func Get(ctx context.Context, p *kube.ResourceParams) (*kube.ResourceReturns, error) {
	if err := renderscope.CheckRead(ctx, renderscope.TargetOf(singleton.KubeClient.Get(), p.Params.Cluster, p.Params.Resource)); err != nil {
		return nil, err
	}
	return GetOnCluster(ctx, p)
}

// List is kube.#List confined like Get. A list across every namespace is
// refused.
func List(ctx context.Context, p *kube.ListParams) (*kube.ListReturns, error) {
	var ns string
	if p.Params.Filter != nil {
		ns = p.Params.Filter.Namespace
	}
	if err := renderscope.CheckRead(ctx, renderscope.ListTargetOf(singleton.KubeClient.Get(), p.Params.Cluster, p.Params.Resource, ns)); err != nil {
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
	return Get(ctx, p)
}

func listIfScoped(ctx context.Context, p *kube.ListParams) (*kube.ListReturns, error) {
	if _, ok := renderscope.From(ctx); !ok {
		if err := renderscope.CheckUnscoped(ctx, renderscope.Read, describe(p.Params.Resource)); err != nil {
			return nil, err
		}
		return ListOnCluster(ctx, p)
	}
	return List(ctx, p)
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
// with #Get and #List confined, and #Apply and #Patch held to the definition's
// write rule, whenever a render scope is recorded.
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
