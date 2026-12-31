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

// Package platform serves `vela/platform`: typed reads of what a KubeVela
// installation offers: its version and feature gates, and the definitions,
// addons and crates installed on it.
package platform

import (
	"context"
	_ "embed"
	"fmt"
	"sort"

	"github.com/kubevela/pkg/cue/cuex/providers"
	cuexruntime "github.com/kubevela/pkg/cue/cuex/runtime"
	"github.com/kubevela/pkg/util/runtime"
	"github.com/kubevela/pkg/util/singleton"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/cue/cuex/providers/readbudget"
	"github.com/oam-dev/kubevela/pkg/features"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/oam/appstatus"
	"github.com/oam-dev/kubevela/pkg/oam/renderscope"
	"github.com/oam-dev/kubevela/pkg/registry"
	"github.com/oam-dev/kubevela/version"
)

// ProviderName is the name a template imports as `vela/platform`.
const ProviderName = "platform"

// MaxListItems is the most objects one call may return. A variable so tests
// can lower it.
var MaxListItems = 500

// Info is what #Info returns.
type Info struct {
	Version      string          `json:"version"`
	Revision     string          `json:"revision"`
	Namespace    string          `json:"namespace"`
	FeatureGates map[string]bool `json:"featureGates"`
}

// DefinitionsVars are the inputs of #Definitions.
type DefinitionsVars struct {
	Type      string            `json:"type"`
	Namespace string            `json:"namespace,omitempty"`
	Labels    map[string]string `json:"labels,omitempty"`
}

// DefinitionVars are the inputs of #Definition.
type DefinitionVars struct {
	Type      string `json:"type"`
	Name      string `json:"name"`
	Namespace string `json:"namespace,omitempty"`
}

// Definition is one installed definition.
type Definition struct {
	Name        string            `json:"name"`
	ObjectName  string            `json:"objectName"`
	Type        string            `json:"type"`
	Namespace   string            `json:"namespace"`
	Labels      map[string]string `json:"labels"`
	Description string            `json:"description"`
	Version     string            `json:"version"`
	Revision    string            `json:"revision"`
	Deprecated  bool              `json:"deprecated"`
}

// DefinitionsResult is what #Definitions returns.
type DefinitionsResult struct {
	Definitions []Definition `json:"definitions"`
}

// DefinitionResult is what #Definition returns.
type DefinitionResult struct {
	Definition `json:",inline"`
	Found      bool `json:"found"`
	// Parameters is the JSON Schema of the parameters, absent when it could
	// not be read, and Message then says why.
	Parameters map[string]any `json:"parameters,omitempty"`
	Required   []string       `json:"required"`
	Message    string         `json:"message"`
}

// AddonVars are the inputs of #Addon.
type AddonVars struct {
	Name string `json:"name"`
}

// Addon is one enabled addon.
type Addon struct {
	Name     string `json:"name"`
	Version  string `json:"version"`
	Registry string `json:"registry"`
	Phase    string `json:"phase"`
	Healthy  bool   `json:"healthy"`
}

// AddonResult is what #Addon returns.
type AddonResult struct {
	Addon `json:",inline"`
	Found bool `json:"found"`
}

// AddonsResult is what #Addons returns.
type AddonsResult struct {
	Addons []Addon `json:"addons"`
}

// CrateLine is one line of an installed crate.
type CrateLine struct {
	APIVersion  string   `json:"apiVersion"`
	State       string   `json:"state"`
	Definitions []string `json:"definitions"`
}

// Crate is one installed crate.
type Crate struct {
	Name     string      `json:"name"`
	Version  string      `json:"version"`
	Registry string      `json:"registry"`
	Addon    string      `json:"addon"`
	Lines    []CrateLine `json:"lines"`
}

// CratesResult is what #Crates returns.
type CratesResult struct {
	Crates []Crate `json:"crates"`
}

// Catalogue reads the installed definitions and crates. The packages that
// read them import pkg/cue/cuex, which imports this one, so the
// implementation is registered at startup.
type Catalogue interface {
	Definitions(ctx context.Context, in DefinitionsVars) ([]Definition, error)
	// Definition returns nil when there is no such definition.
	Definition(ctx context.Context, in DefinitionVars) (*DefinitionResult, error)
	Crates(ctx context.Context) ([]Crate, error)
}

type (
	// NoParams is the params of a function that takes none.
	NoParams providers.Params[struct{}]
	// InfoReturns is the returns of #Info.
	InfoReturns providers.Returns[Info]
	// DefinitionsParams is the params of #Definitions.
	DefinitionsParams providers.Params[DefinitionsVars]
	// DefinitionsReturns is the returns of #Definitions.
	DefinitionsReturns providers.Returns[DefinitionsResult]
	// DefinitionParams is the params of #Definition.
	DefinitionParams providers.Params[DefinitionVars]
	// DefinitionReturns is the returns of #Definition.
	DefinitionReturns providers.Returns[DefinitionResult]
	// AddonParams is the params of #Addon.
	AddonParams providers.Params[AddonVars]
	// AddonReturns is the returns of #Addon.
	AddonReturns providers.Returns[AddonResult]
	// AddonsReturns is the returns of #Addons.
	AddonsReturns providers.Returns[AddonsResult]
	// CratesReturns is the returns of #Crates.
	CratesReturns providers.Returns[CratesResult]
)

//go:embed platform.cue
var template string

// GetTemplate returns the package's CUE template.
func GetTemplate() string { return template }

// GetProviders returns the package's functions.
func GetProviders() map[string]cuexruntime.ProviderFn {
	return map[string]cuexruntime.ProviderFn{
		"info":        cuexruntime.GenericProviderFn[NoParams, InfoReturns](GetInfo),
		"definitions": cuexruntime.GenericProviderFn[DefinitionsParams, DefinitionsReturns](ListDefinitions),
		"definition":  cuexruntime.GenericProviderFn[DefinitionParams, DefinitionReturns](GetDefinition),
		"addons":      cuexruntime.GenericProviderFn[NoParams, AddonsReturns](ListAddons),
		"addon":       cuexruntime.GenericProviderFn[AddonParams, AddonReturns](GetAddon),
		"crates":      cuexruntime.GenericProviderFn[NoParams, CratesReturns](ListCrates),
	}
}

// Package is `vela/platform`.
var Package = runtime.Must(cuexruntime.NewInternalPackage(ProviderName, template, GetProviders()))

// GetInfo describes the running binary: in a cluster, the controller.
func GetInfo(ctx context.Context, _ *NoParams) (*InfoReturns, error) {
	if err := renderscope.RequirePlatform(ctx, "vela/platform #Info"); err != nil {
		return nil, err
	}
	out := Info{Version: version.VelaVersion, Revision: version.GitRevision, Namespace: oam.SystemDefinitionNamespace, FeatureGates: map[string]bool{}}
	for _, f := range features.KubeVelaFeatures() {
		out.FeatureGates[string(f)] = utilfeature.DefaultMutableFeatureGate.Enabled(f)
	}
	return &InfoReturns{Returns: out}, readbudget.Reserve(ctx, readbudget.JSONSize(out))
}

// ListDefinitions reads the definitions of one type in one namespace.
func ListDefinitions(ctx context.Context, p *DefinitionsParams) (*DefinitionsReturns, error) {
	cat, err := catalogue(ctx, "vela/platform #Definitions")
	if err != nil {
		return nil, err
	}
	in := p.Params
	if in.Namespace, err = definitionNamespace(ctx, in.Type, in.Namespace, ""); err != nil {
		return nil, err
	}
	defs, err := cat.Definitions(ctx, in)
	if err != nil {
		return nil, err
	}
	out := DefinitionsResult{Definitions: append([]Definition{}, defs...)}
	return &DefinitionsReturns{Returns: out}, readbudget.Reserve(ctx, readbudget.JSONSize(out))
}

// GetDefinition reads one definition and the schema of its parameters.
func GetDefinition(ctx context.Context, p *DefinitionParams) (*DefinitionReturns, error) {
	cat, err := catalogue(ctx, "vela/platform #Definition")
	if err != nil {
		return nil, err
	}
	in := p.Params
	if in.Name == "" {
		return nil, fmt.Errorf("name is required")
	}
	if in.Namespace, err = definitionNamespace(ctx, in.Type, in.Namespace, in.Name); err != nil {
		return nil, err
	}
	def, err := cat.Definition(ctx, in)
	if err != nil {
		return nil, err
	}
	if def == nil {
		def = &DefinitionResult{Definition: Definition{Name: in.Name, Type: in.Type, Namespace: in.Namespace, Labels: map[string]string{}}}
	}
	if def.Required == nil {
		def.Required = []string{}
	}
	return &DefinitionReturns{Returns: *def}, readbudget.Reserve(ctx, readbudget.JSONSize(def))
}

// ListAddons reads the enabled addons, by name.
func ListAddons(ctx context.Context, _ *NoParams) (*AddonsReturns, error) {
	if err := renderscope.RequirePlatform(ctx, "vela/platform #Addons"); err != nil {
		return nil, err
	}
	addons, err := readAddons(ctx, client.HasLabels{oam.LabelAddonName, oam.LabelAddonVersion})
	if err != nil {
		return nil, err
	}
	out := AddonsResult{Addons: addons}
	return &AddonsReturns{Returns: out}, readbudget.Reserve(ctx, readbudget.JSONSize(out))
}

// GetAddon reads one enabled addon.
func GetAddon(ctx context.Context, p *AddonParams) (*AddonReturns, error) {
	if err := renderscope.RequirePlatform(ctx, "vela/platform #Addon"); err != nil {
		return nil, err
	}
	if p.Params.Name == "" {
		return nil, fmt.Errorf("name is required")
	}
	addons, err := readAddons(ctx, client.HasLabels{oam.LabelAddonVersion}, client.MatchingLabels{oam.LabelAddonName: p.Params.Name})
	if err != nil {
		return nil, err
	}
	out := AddonResult{Addon: Addon{Name: p.Params.Name}}
	if len(addons) > 0 {
		out = AddonResult{Addon: addons[0], Found: true}
	}
	return &AddonReturns{Returns: out}, readbudget.Reserve(ctx, readbudget.JSONSize(out))
}

// ListCrates reads the installed crates, by name.
func ListCrates(ctx context.Context, _ *NoParams) (*CratesReturns, error) {
	cat, err := catalogue(ctx, "vela/platform #Crates")
	if err != nil {
		return nil, err
	}
	crates, err := cat.Crates(ctx)
	if err != nil {
		return nil, err
	}
	if len(crates) > MaxListItems {
		return nil, fmt.Errorf("more than %d crates are installed, the most one call may return", MaxListItems)
	}
	out := CratesResult{Crates: append([]Crate{}, crates...)}
	return &CratesReturns{Returns: out}, readbudget.Reserve(ctx, readbudget.JSONSize(out))
}

// catalogue returns the registered Catalogue once the caller is allowed what.
func catalogue(ctx context.Context, what string) (Catalogue, error) {
	if err := renderscope.RequirePlatform(ctx, what); err != nil {
		return nil, err
	}
	cat, ok := registry.Get[Catalogue]()
	if !ok {
		return nil, fmt.Errorf("%s is not available here: nothing reads the installed definitions; cmd/core/app/bootstrap.go registers what does", what)
	}
	return cat, nil
}

// definitionKinds are the kinds of the definition types.
var definitionKinds = map[string]string{
	"component":     v1beta1.ComponentDefinitionKind,
	"trait":         v1beta1.TraitDefinitionKind,
	"policy":        v1beta1.PolicyDefinitionKind,
	"workflow-step": v1beta1.WorkflowStepDefinitionKind,
	"source":        v1beta1.SourceDefinitionKind,
}

// KindOf returns the kind of a definition type, such as TraitDefinition for
// trait.
func KindOf(defType string) (string, error) {
	kind, ok := definitionKinds[defType]
	if !ok {
		return "", fmt.Errorf("unknown definition type %q: use component, trait, policy, workflow-step or source", defType)
	}
	return kind, nil
}

// definitionNamespace returns the namespace a read of definitions is of: the
// system namespace unless one is named. Any other is read as every definition
// reads it, so it is the Application's own or one that grants the read.
func definitionNamespace(ctx context.Context, defType, namespace, name string) (string, error) {
	kind, err := KindOf(defType)
	if err != nil {
		return "", err
	}
	if namespace == "" || namespace == oam.SystemDefinitionNamespace {
		return oam.SystemDefinitionNamespace, nil
	}
	if _, scoped := renderscope.From(ctx); !scoped {
		return namespace, nil
	}
	return namespace, renderscope.CheckRead(ctx, renderscope.Target{
		Namespace: namespace, Name: name, Namespaced: true, List: name == "",
		GroupKind: v1beta1.SchemeGroupVersion.WithKind(kind).GroupKind(),
	})
}

// readAddons reads the Applications addons install, as vela addon list does.
func readAddons(ctx context.Context, opts ...client.ListOption) ([]Addon, error) {
	apps := &v1beta1.ApplicationList{}
	opts = append(opts, client.InNamespace(oam.SystemDefinitionNamespace), client.Limit(int64(MaxListItems)))
	if err := singleton.KubeClient.Get().List(ctx, apps, opts...); err != nil {
		return nil, fmt.Errorf("list addons: %w", err)
	}
	if apps.GetContinue() != "" {
		return nil, fmt.Errorf("more than %d addons are enabled, the most one call may return", MaxListItems)
	}
	out := make([]Addon, 0, len(apps.Items))
	for i := range apps.Items {
		app := &apps.Items[i]
		if app.Labels[oam.LabelAddonName] == "" {
			continue
		}
		out = append(out, Addon{
			Name: app.Labels[oam.LabelAddonName], Version: app.Labels[oam.LabelAddonVersion], Registry: app.Labels[oam.LabelAddonRegistry],
			Phase: string(app.Status.Phase), Healthy: appstatus.Healthy(app),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}
