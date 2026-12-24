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
// Package configread serves the reads of `vela/config`: Configs and the
// ConfigTemplates they are made from. Workflow steps import the same package
// with the writes added (pkg/workflow/providers/config).
package configread

import (
	"context"
	_ "embed"
	"fmt"
	"sort"

	"github.com/kubevela/pkg/cue/cuex/providers"
	cuexruntime "github.com/kubevela/pkg/cue/cuex/runtime"
	"github.com/kubevela/pkg/util/runtime"

	"github.com/oam-dev/kubevela/pkg/cue/cuex/providers/readbudget"
	"github.com/oam-dev/kubevela/pkg/cue/cuex/providers/velaconfig"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/oam/renderscope"
	"github.com/oam-dev/kubevela/pkg/registry"
)

// ProviderName is the name a template imports as `vela/config`.
const ProviderName = "config"

// MaxListItems is the most objects one call may return. A variable so tests
// can lower it.
var MaxListItems = 500

// The phases of a Config and of a ConfigTemplate.
const (
	// PhaseAvailable is a Config rendered for its current spec, or a template
	// ready to use.
	PhaseAvailable = "Available"
	// PhaseError is one the controller could not render or read.
	PhaseError = "Error"
	// PhasePending is one the controller has not reached yet.
	PhasePending = "Pending"
)

// GetVars are the inputs of #Get and #Template.
type GetVars struct {
	Name      string `json:"name"`
	Namespace string `json:"namespace,omitempty"`
}

// ListVars are the inputs of #List.
type ListVars struct {
	Namespace string `json:"namespace,omitempty"`
	// Template is "name" or "namespace/name".
	Template string `json:"template,omitempty"`
}

// TemplatesVars are the inputs of #Templates.
type TemplatesVars struct {
	Namespace string `json:"namespace,omitempty"`
}

// Summary is what every read of a Config says of it.
type Summary struct {
	Name        string                 `json:"name"`
	Namespace   string                 `json:"namespace"`
	Alias       string                 `json:"alias"`
	Description string                 `json:"description"`
	Phase       string                 `json:"phase"`
	Template    velaconfig.TemplateRef `json:"template"`
	// Properties are empty until the phase is Available.
	Properties map[string]any `json:"properties"`
}

// GetResult is what #Get returns.
type GetResult struct {
	Summary `json:",inline"`
	Found   bool   `json:"found"`
	Message string `json:"message"`
	// Output is absent until the phase is Available.
	Output  *velaconfig.ObjectRef           `json:"output,omitempty"`
	Outputs map[string]velaconfig.ObjectRef `json:"outputs"`
}

// ListItem is one Config of a list.
type ListItem struct {
	Summary `json:",inline"`
	// Sensitive is a Config whose properties are left out.
	Sensitive bool `json:"sensitive"`
}

// ListResult is what #List returns.
type ListResult struct {
	Configs []ListItem `json:"configs"`
}

// Template is one ConfigTemplate.
type Template struct {
	Name        string `json:"name"`
	Namespace   string `json:"namespace"`
	Alias       string `json:"alias"`
	Description string `json:"description"`
	Scope       string `json:"scope"`
	Sensitive   bool   `json:"sensitive"`
	Phase       string `json:"phase"`
}

// TemplateResult is what #Template returns.
type TemplateResult struct {
	Template `json:",inline"`
	Found    bool   `json:"found"`
	Message  string `json:"message"`
	// Schema is the OpenAPI schema of the properties, absent until the phase
	// is Available.
	Schema map[string]any `json:"schema,omitempty"`
}

// TemplatesResult is what #Templates returns.
type TemplatesResult struct {
	Templates []Template `json:"templates"`
}

// Reader reads Configs and ConfigTemplates, and decides who may: for the
// Application velaconfig.WithConsumerNamespace records in ctx. pkg/config
// reaches back into pkg/cue/cuex, which imports this package, so the
// implementation is registered at startup.
type Reader interface {
	// Get returns nil when there is no such Config.
	Get(ctx context.Context, in GetVars) (*GetResult, error)
	List(ctx context.Context, in ListVars) ([]ListItem, error)
	// Template returns nil when there is no such template.
	Template(ctx context.Context, in GetVars) (*TemplateResult, error)
	Templates(ctx context.Context, in TemplatesVars) ([]Template, error)
}

type (
	// GetParams is the params of #Get and #Template.
	GetParams providers.Params[GetVars]
	// GetReturns is the returns of #Get.
	GetReturns providers.Returns[GetResult]
	// ListParams is the params of #List.
	ListParams providers.Params[ListVars]
	// ListReturns is the returns of #List.
	ListReturns providers.Returns[ListResult]
	// TemplateReturns is the returns of #Template.
	TemplateReturns providers.Returns[TemplateResult]
	// TemplatesParams is the params of #Templates.
	TemplatesParams providers.Params[TemplatesVars]
	// TemplatesReturns is the returns of #Templates.
	TemplatesReturns providers.Returns[TemplatesResult]
)

//go:embed config.cue
var template string

// GetTemplate returns the reads' CUE template.
func GetTemplate() string { return template }

// GetProviders returns the reads.
func GetProviders() map[string]cuexruntime.ProviderFn {
	return map[string]cuexruntime.ProviderFn{
		"get-config":     cuexruntime.GenericProviderFn[GetParams, GetReturns](Get),
		"list-configs":   cuexruntime.GenericProviderFn[ListParams, ListReturns](List),
		"get-template":   cuexruntime.GenericProviderFn[GetParams, TemplateReturns](GetConfigTemplate),
		"list-templates": cuexruntime.GenericProviderFn[TemplatesParams, TemplatesReturns](ListConfigTemplates),
	}
}

// Package is `vela/config` with its reads only.
var Package = runtime.Must(cuexruntime.NewInternalPackage(ProviderName, template, GetProviders()))

// Get reads one Config.
func Get(ctx context.Context, p *GetParams) (*GetReturns, error) {
	in := p.Params
	if in.Name == "" {
		return nil, fmt.Errorf("name is required")
	}
	ctx, r, err := reader(ctx, "Config", &in.Namespace, in.Name)
	if err != nil {
		return nil, err
	}
	out, err := r.Get(ctx, in)
	if err != nil {
		return nil, fmt.Errorf("config %s/%s: %w", in.Namespace, in.Name, err)
	}
	if out == nil {
		out = &GetResult{Summary: Summary{Name: in.Name, Namespace: in.Namespace}}
	}
	fill(&out.Summary)
	if out.Outputs == nil {
		out.Outputs = map[string]velaconfig.ObjectRef{}
	}
	// The Reader charged the properties, before anything compiled them.
	rest := *out
	rest.Properties = nil
	return &GetReturns{Returns: *out}, readbudget.Reserve(ctx, readbudget.JSONSize(rest))
}

// List reads the Configs of one namespace, by name.
func List(ctx context.Context, p *ListParams) (*ListReturns, error) {
	in := p.Params
	ctx, r, err := reader(ctx, "Config", &in.Namespace, "")
	if err != nil {
		return nil, err
	}
	items, err := r.List(ctx, in)
	if err != nil {
		return nil, fmt.Errorf("list configs in namespace %s: %w", in.Namespace, err)
	}
	out := ListResult{Configs: append([]ListItem{}, items...)}
	for i := range out.Configs {
		fill(&out.Configs[i].Summary)
	}
	sort.Slice(out.Configs, func(i, j int) bool { return out.Configs[i].Name < out.Configs[j].Name })
	return &ListReturns{Returns: out}, readbudget.Reserve(ctx, readbudget.JSONSize(out))
}

// GetConfigTemplate reads one ConfigTemplate.
func GetConfigTemplate(ctx context.Context, p *GetParams) (*TemplateReturns, error) {
	in := p.Params
	if in.Name == "" {
		return nil, fmt.Errorf("name is required")
	}
	if in.Namespace == "" {
		in.Namespace = oam.SystemDefinitionNamespace
	}
	ctx, r, err := reader(ctx, "ConfigTemplate", &in.Namespace, in.Name)
	if err != nil {
		return nil, err
	}
	out, err := r.Template(ctx, in)
	if err != nil {
		return nil, err
	}
	if out == nil {
		out = &TemplateResult{Template: Template{Name: in.Name, Namespace: in.Namespace}}
	}
	return &TemplateReturns{Returns: *out}, readbudget.Reserve(ctx, readbudget.JSONSize(out))
}

// ListConfigTemplates reads the ConfigTemplates of one namespace, by name.
func ListConfigTemplates(ctx context.Context, p *TemplatesParams) (*TemplatesReturns, error) {
	in := p.Params
	if in.Namespace == "" {
		in.Namespace = oam.SystemDefinitionNamespace
	}
	ctx, r, err := reader(ctx, "ConfigTemplate", &in.Namespace, "")
	if err != nil {
		return nil, err
	}
	items, err := r.Templates(ctx, in)
	if err != nil {
		return nil, err
	}
	out := TemplatesResult{Templates: append([]Template{}, items...)}
	sort.Slice(out.Templates, func(i, j int) bool { return out.Templates[i].Name < out.Templates[j].Name })
	return &TemplatesReturns{Returns: out}, readbudget.Reserve(ctx, readbudget.JSONSize(out))
}

// fill gives a template something to range over and compare where the Config
// had nothing.
func fill(s *Summary) {
	if s.Properties == nil {
		s.Properties = map[string]any{}
	}
}

// reader returns the registered Reader, and ctx with the calling Application
// recorded as the consumer the Reader decides for. namespace defaults to that
// Application's.
func reader(ctx context.Context, kind string, namespace *string, name string) (context.Context, Reader, error) {
	scope, scoped := renderscope.From(ctx)
	if *namespace == "" {
		*namespace = scope.AppNamespace
	}
	if *namespace == "" {
		return ctx, nil, fmt.Errorf("namespace is required outside an Application")
	}
	if scoped {
		ctx = velaconfig.WithConsumerNamespace(ctx, scope.AppNamespace)
	} else if err := renderscope.CheckUnscoped(ctx, renderscope.Read, kind+" "+*namespace+"/"+name); err != nil {
		return ctx, nil, err
	}
	r, ok := registry.Get[Reader]()
	if !ok {
		return ctx, nil, fmt.Errorf("vela/config cannot read here: nothing reads Configs; cmd/core/app/bootstrap.go registers what does")
	}
	return ctx, r, nil
}
