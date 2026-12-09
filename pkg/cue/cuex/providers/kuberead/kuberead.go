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
	"strings"

	"github.com/kubevela/pkg/cue/cuex/providers/kube"
	cuexruntime "github.com/kubevela/pkg/cue/cuex/runtime"
	"github.com/kubevela/pkg/util/runtime"
	"github.com/kubevela/pkg/util/singleton"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/oam-dev/kubevela/pkg/oam/renderscope"
)

// ProviderName is the name a source template imports as `vela/kube`.
const ProviderName = "kube"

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
	return kube.Get(ctx, p)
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
	return kube.List(ctx, p)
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
		return kube.Get(ctx, p)
	}
	return Get(ctx, p)
}

func listIfScoped(ctx context.Context, p *kube.ListParams) (*kube.ListReturns, error) {
	if _, ok := renderscope.From(ctx); !ok {
		if err := renderscope.CheckUnscoped(ctx, renderscope.Read, describe(p.Params.Resource)); err != nil {
			return nil, err
		}
		return kube.List(ctx, p)
	}
	return List(ctx, p)
}

// WorkloadPackage is `vela/kube` for component, trait and policy templates:
// the upstream package with #Get and #List confined like Package's.
var WorkloadPackage = runtime.Must(cuexruntime.NewInternalPackage(ProviderName, strings.Join(kube.Package.GetTemplates(), "\n"),
	map[string]cuexruntime.ProviderFn{
		"apply": kube.Package.GetProviderFn("apply"),
		"patch": kube.Package.GetProviderFn("patch"),
		"get":   cuexruntime.GenericProviderFn[kube.ResourceParams, kube.ResourceReturns](Get),
		"list":  cuexruntime.GenericProviderFn[kube.ListParams, kube.ListReturns](List),
	}))

func applyIfScoped(ctx context.Context, p *kube.ResourceParams) (*kube.ResourceReturns, error) {
	if err := renderscope.CheckUnscoped(ctx, renderscope.Write, describe(p.Params.Resource)); err != nil {
		return nil, err
	}
	return kube.Apply(ctx, p)
}

func patchIfScoped(ctx context.Context, p *kube.PatchParams) (*kube.ResourceReturns, error) {
	if err := renderscope.CheckUnscoped(ctx, renderscope.Write, describe(p.Params.Resource)); err != nil {
		return nil, err
	}
	return kube.Patch(ctx, p)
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
