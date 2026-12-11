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

// Package crate provides the CueX `crate.#Render` provider, which fetches a
// crate and renders its owned Application via the injected render
// service.
package crate

import (
	"context"
	_ "embed"
	"fmt"

	"github.com/kubevela/pkg/cue/cuex/providers"
	cuexruntime "github.com/kubevela/pkg/cue/cuex/runtime"
	"github.com/kubevela/pkg/util/runtime"
	utilfeature "k8s.io/apiserver/pkg/util/feature"

	v1alpha1 "github.com/oam-dev/kubevela/apis/core.oam.dev/v1alpha1"
	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/crate/naming"
	"github.com/oam-dev/kubevela/pkg/crate/service/api"
	"github.com/oam-dev/kubevela/pkg/cue/cuex/providers/validation"
	"github.com/oam-dev/kubevela/pkg/features"
	"github.com/oam-dev/kubevela/pkg/policy/placement"
)

// ProviderName is the CUE #provider value.
const ProviderName = "crate"

//go:embed crate.cue
var template string

// RenderVars is the $params shape.
type RenderVars struct {
	Crate     string `json:"crate"`
	Registry  string `json:"registry"`
	Namespace string `json:"namespace"`
	// Version selects the crate package version (the published tag), or is a
	// semver range resolved to the highest matching one; empty means latest.
	// Not the API line.
	Version string `json:"version"`
	// RuntimeClusters is the installer's cluster request. Nil means they did
	// not ask. Objects marked runtime follow it; hub objects stay on the hub.
	RuntimeClusters *v1alpha1.Placement `json:"runtimeClusters,omitempty"`
	// Placement is 1.12.0-alpha.3's spelling of RuntimeClusters, still read
	// from stored Applications. Deprecated: removed in v1.13.
	Placement *v1alpha1.Placement `json:"placement,omitempty"`
	// Parameters are values for the crate's own parameters.
	Parameters map[string]interface{} `json:"parameters,omitempty"`
	// OnlyLines installs these lines and no other, each only if the crate
	// enables it.
	OnlyLines []string `json:"onlyLines,omitempty"`
	// SkipLines leaves these lines out.
	SkipLines []string `json:"skipLines,omitempty"`
	// Lines is refused, naming OnlyLines and SkipLines.
	Lines map[string]bool `json:"lines,omitempty"`
	// DeprecatedLines are lines kept deprecated, each with the addon version
	// that first left it out.
	DeprecatedLines map[string]string `json:"deprecatedLines,omitempty"`
	// Auxiliary set false installs only the crate's definitions. Nil installs
	// its auxiliary objects too.
	Auxiliary *bool `json:"auxiliary,omitempty"`
}

// ResultVars is the $returns shape.
type ResultVars struct {
	Application map[string]interface{} `json:"application"`
}

// RenderParams is the params for the render action.
type RenderParams providers.Params[RenderVars]

// RenderReturns is the returns for the render action.
type RenderReturns providers.Returns[ResultVars]

// Render fetches the crate and renders its owned Application via the injected
// render service.
func Render(ctx context.Context, params *RenderParams) (*RenderReturns, error) {
	// This package is registered on the compilers unconditionally, because the crate
	// ComponentDefinition imports vela/crate and could not compile otherwise. The
	// gate is therefore checked here rather than at registration. When it is off no
	// renderer is wired up either, but the nil-renderer error below does not say what
	// to do about it, so report the gate explicitly.
	if !utilfeature.DefaultMutableFeatureGate.Enabled(features.EnableCrateComponent) {
		return nil, fmt.Errorf("crate-as-component is disabled; enable the EnableCrateComponent feature gate to use type: crate components")
	}
	p := params.Params
	clusters, err := runtimeClusters(p)
	if err != nil {
		return nil, err
	}
	if p.Lines != nil {
		return nil, fmt.Errorf("lines is not a crate component property; list the lines to install in onlyLines, or the lines to leave out in skipLines")
	}
	lines, err := naming.SelectLines(p.OnlyLines, p.SkipLines)
	if err != nil {
		return nil, err
	}
	if err := naming.CheckRegistryRef(p.Registry, "the crate component"); err != nil {
		return nil, err
	}
	if err := naming.CheckVersion(p.Version, "the crate component"); err != nil {
		return nil, err
	}
	// At admission the crate webhook checks the name, explicit or defaulted, with
	// its field path; checking it here as well would report one cause twice.
	if validation.IsValidationOnly(ctx) {
		return placeholderReturns(p), nil
	}
	if err := naming.CheckCrateName(p.Crate, "the crate component"); err != nil {
		return nil, err
	}
	r := api.DefaultRenderer()
	if r == nil {
		return nil, fmt.Errorf("crate renderer not initialized")
	}
	res, err := r.RenderCrate(ctx, api.CrateRequest{
		Crate:         p.Crate,
		Registry:      p.Registry,
		Namespace:     p.Namespace,
		Version:       p.Version,
		Placement:     clusters,
		Parameters:    p.Parameters,
		Lines:         lines,
		Deprecated:    p.DeprecatedLines,
		SkipAuxiliary: p.Auxiliary != nil && !*p.Auxiliary,
	})
	if err != nil {
		return nil, err
	}
	if res == nil {
		return nil, fmt.Errorf("crate renderer returned no result")
	}
	return &RenderReturns{Returns: ResultVars{Application: res.Application}}, nil
}

// runtimeClusters is the installer's cluster request, read from the alpha.3
// placement property when only that is set, and named in an error by the
// field the author wrote. It is checked before the validation-only return,
// so admission rejects a bad request with the same message a render would
// give.
func runtimeClusters(p RenderVars) (*v1alpha1.Placement, error) {
	clusters, field := p.RuntimeClusters, "runtimeClusters"
	if p.Placement != nil {
		if clusters != nil {
			return nil, fmt.Errorf("placement is the older spelling of runtimeClusters; set runtimeClusters only")
		}
		clusters, field = p.Placement, "placement"
	}
	if err := placement.ValidateField(field, clusters); err != nil {
		return nil, err
	}
	return clusters, nil
}

// placeholderReturns is what Render yields under a validation-only context: an
// Application shaped like the one the crate would have rendered, but with no
// components, because filling those in is exactly the remote fetch that must
// not happen during admission. It keeps `output: _render.$returns.application`
// in the crate ComponentDefinition satisfiable, so the component's CUE and
// parameters are still typechecked. See validation.WithValidationOnly.
//
// The name, namespace and crate label match RenderApplication in
// pkg/crate/service, so anything reading those during admission sees the real
// values. Two things deliberately diverge: spec.components is empty, and it
// carries no annotations, since the real ones (crates.oam.dev/version,
// app.oam.dev/publishVersion and the other crates.oam.dev records) come from
// the fetched crate and cannot be known without fetching it.
// Traits on a type: crate component would evaluate against this placeholder,
// so ValidateCUESchematicAppfile skips them during admission.
func placeholderReturns(p RenderVars) *RenderReturns {
	return &RenderReturns{Returns: ResultVars{
		Application: map[string]interface{}{
			"apiVersion": "core.oam.dev/v1beta1",
			"kind":       "Application",
			"metadata": map[string]interface{}{
				"name":      "crate-" + p.Crate,
				"namespace": types.DefaultKubeVelaNS,
				"labels": map[string]interface{}{
					types.LabelDefinitionCrate: p.Crate,
				},
			},
			"spec": map[string]interface{}{
				"components": []interface{}{},
			},
		},
	}}
}

// GetTemplate returns the CUE template.
func GetTemplate() string {
	return template
}

// GetProviders returns the CUE providers.
func GetProviders() map[string]cuexruntime.ProviderFn {
	return map[string]cuexruntime.ProviderFn{
		"render": cuexruntime.GenericProviderFn[RenderParams, RenderReturns](Render),
	}
}

// Package is the internal CueX package registered on the WorkloadCompiler.
var Package = runtime.Must(cuexruntime.NewInternalPackage(ProviderName, GetTemplate(), GetProviders()))
