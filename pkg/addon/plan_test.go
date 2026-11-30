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

package addon

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/oam-dev/kubevela/pkg/crate"
)

func def(name string) map[string]interface{} {
	return map[string]interface{}{"kind": "ComponentDefinition", "metadata": map[string]interface{}{"name": name}}
}

// planPackage is an addon shaped like the KEP's examples: Flux and Argo CD
// installers, an LLM path, and Crossplane's two majors as crate lines.
func planPackage(t *testing.T) *InstallPackage {
	t.Helper()
	c, err := ParseConditions("crossplane", conditionsDoc, conditionsParams)
	require.NoError(t, err)
	return &InstallPackage{
		Meta: Meta{
			Name: "crossplane", Version: "1.0.0",
			Dependencies:       []*Dependency{{Name: "cert-manager"}},
			SystemRequirements: &SystemRequirements{VelaVersion: ">=1.12.0"},
			Conditions:         c,
		},
		Parameters:  conditionsParams,
		Definitions: []ElementFile{{Name: "issuer.yaml", Data: "apiVersion: core.oam.dev/v1beta1\nkind: ComponentDefinition\nmetadata:\n  name: cert-manager-default-issuer\n"}},
		InlineCrates: []*crate.Crate{
			{Name: "crossplane", Lines: map[string]crate.Line{"v1": {APIVersion: "v1"}, "v2": {APIVersion: "v2"}}},
			{Name: "kserve", Lines: map[string]crate.Line{"v1": {APIVersion: "v1", Definitions: []map[string]interface{}{def("llm-inference-service"), def("inference-service")}}}},
		},
	}
}

func TestPlanAddon(t *testing.T) {
	gatewayServed := map[string]bool{"gateway": true, "argocd": false}
	noGateway := map[string]bool{"gateway": false, "argocd": false}
	cases := map[string]struct {
		args      map[string]any
		apis      map[string]bool
		scenarios []string
		deps      []string
		reqs      []string
		defs      map[string]bool
		lines     map[string]bool
	}{
		"defaults: vela installer, Crossplane 2": {
			apis:      noGateway,
			scenarios: []string{"crossplane-2"},
			deps:      []string{"cert-manager"},
			reqs:      []string{"vela >=1.12.0 (metadata.yaml)", "kubernetes >=1.31.0 (system.conditional[0])"},
			defs:      map[string]bool{"cert-manager-default-issuer": false, "kserve/v1/llm-inference-service": false},
			lines:     map[string]bool{"v1": false, "v2": true},
		},
		"flux": {
			args:      map[string]any{"installWith": "flux"},
			apis:      noGateway,
			scenarios: []string{"crossplane-2", "flux"},
			deps:      []string{"cert-manager", "fluxcd >=2.3.0"},
			reqs:      []string{"vela >=1.12.0 (metadata.yaml)", "kubernetes >=1.31.0 (system.conditional[0])"},
			defs:      map[string]bool{"cert-manager-default-issuer": false, "kserve/v1/llm-inference-service": true},
			lines:     map[string]bool{"v1": false, "v2": true},
		},
		"llm on a cluster with no Gateway API": {
			args:      map[string]any{"llm": true},
			apis:      noGateway,
			scenarios: []string{"crossplane-2", "llm", "llm-without-gateway"},
			deps:      []string{"cert-manager", "envoy-gateway"},
			reqs:      []string{"vela >=1.12.0 (metadata.yaml)", "kubernetes >=1.31.0 (system.conditional[0])"},
			defs:      map[string]bool{"cert-manager-default-issuer": false, "kserve/v1/llm-inference-service": true},
			lines:     map[string]bool{"v1": false, "v2": true},
		},
		"llm where Gateway API is served": {
			args:      map[string]any{"llm": true},
			apis:      gatewayServed,
			scenarios: []string{"crossplane-2", "llm"},
			deps:      []string{"cert-manager"},
			reqs:      []string{"vela >=1.12.0 (metadata.yaml)", "kubernetes >=1.31.0 (system.conditional[0])"},
			defs:      map[string]bool{"cert-manager-default-issuer": false, "kserve/v1/llm-inference-service": true},
			lines:     map[string]bool{"v1": false, "v2": true},
		},
		"argo, Crossplane 1, namespace issuers": {
			args:      map[string]any{"installWith": "argo", "version": "1.20.0", "namespaceIssuers": true},
			apis:      noGateway,
			scenarios: []string{"argo", "crossplane-1", "issuers"},
			deps:      []string{"cert-manager"},
			reqs:      []string{"vela >=1.12.0 (metadata.yaml)", "api argocd (system.conditional[1])"},
			defs:      map[string]bool{"cert-manager-default-issuer": true, "kserve/v1/llm-inference-service": false},
			lines:     map[string]bool{"v1": true, "v2": false},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			plan, err := PlanAddon(context.Background(), planPackage(t), tc.args, tc.apis)
			require.NoError(t, err)

			var active []string
			for _, s := range sortedKeys(plan.Scenarios) {
				if plan.Scenarios[s] {
					active = append(active, s)
				}
			}
			assert.Equal(t, tc.scenarios, active)
			assert.Len(t, plan.Scenarios, 7, "every scenario is recorded, on or off")

			var deps []string
			for _, d := range plan.Dependencies {
				deps = append(deps, d.String())
			}
			assert.Equal(t, tc.deps, deps)

			var reqs []string
			for _, r := range plan.Requirements {
				reqs = append(reqs, r.String())
			}
			assert.Equal(t, tc.reqs, reqs)

			assert.Equal(t, tc.defs, plan.Definitions)
			assert.Equal(t, tc.lines, plan.Crates["crossplane"].Lines)
			assert.Equal(t, tc.apis, plan.APIs)
		})
	}
}

func TestPlanAddonWithoutMetadataCUE(t *testing.T) {
	pkg := &InstallPackage{Meta: Meta{Name: "plain", Version: "1.0.0", Dependencies: []*Dependency{{Name: "fluxcd", Version: ">=2"}}}}
	plan, err := PlanAddon(context.Background(), pkg, map[string]any{"anything": 1}, nil)
	require.NoError(t, err)
	assert.Equal(t, []string{"fluxcd >=2"}, func() []string {
		var out []string
		for _, d := range plan.Dependencies {
			out = append(out, d.String())
		}
		return out
	}())
	assert.Empty(t, plan.Scenarios)
}

func TestPlanAddonRefuses(t *testing.T) {
	noGateway := map[string]bool{"gateway": false, "argocd": false}
	cases := map[string]struct {
		mutate  func(*InstallPackage)
		args    map[string]any
		apis    map[string]bool
		wantErr string
	}{
		"an argument the parameters refuse, before anything else": {
			args:    map[string]any{"installWith": "helm"},
			apis:    noGateway,
			wantErr: "addon crossplane: parameter installWith:",
		},
		"a declared API that was not looked up": {
			apis:    map[string]bool{"argocd": false},
			wantErr: "addon crossplane: system.apis.gateway was not looked up",
		},
		"a selection naming a line the crate does not have": {
			mutate: func(p *InstallPackage) {
				p.InlineCrates[0] = &crate.Crate{Name: "crossplane", Lines: map[string]crate.Line{"v2": {APIVersion: "v2"}}}
			},
			apis:    noGateway,
			wantErr: "addon crossplane: metadata.cue: crates.crossplane.lines[0] selects line v1, which crate crossplane does not have; it has v2",
		},
		"a selection naming a member no line has": {
			mutate: func(p *InstallPackage) {
				p.InlineCrates[1] = &crate.Crate{Name: "kserve", Lines: map[string]crate.Line{"v1": {APIVersion: "v1", Definitions: []map[string]interface{}{def("inference-service")}}}}
			},
			apis:    noGateway,
			wantErr: "addon crossplane: metadata.cue: definitions[1] names kserve/v1/llm-inference-service, which the addon does not ship",
		},
		"a member of a crate the addon neither ships nor imports": {
			mutate:  func(p *InstallPackage) { p.InlineCrates = p.InlineCrates[:1] },
			apis:    noGateway,
			wantErr: "addon crossplane: metadata.cue: definitions[1] names kserve/v1/llm-inference-service, which the addon does not ship",
		},
		"a definition the addon does not ship": {
			mutate:  func(p *InstallPackage) { p.Definitions = nil },
			apis:    noGateway,
			wantErr: "addon crossplane: metadata.cue: definitions[0] names cert-manager-default-issuer, which the addon does not ship",
		},
		"a crate member by its short name": {
			mutate:  func(p *InstallPackage) { p.Conditions.Definitions[1].Name = "llm-inference-service" },
			apis:    noGateway,
			wantErr: "definitions[1] names llm-inference-service, which the addon does not ship; crate members: kserve/v1/llm-inference-service",
		},
		"a glob that matches no line": {
			mutate:  func(p *InstallPackage) { p.Conditions.Definitions[1].Name = "kserve/*/metrics" },
			apis:    noGateway,
			wantErr: "definitions[1] names kserve/*/metrics, which no line of crate kserve defines",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			pkg := planPackage(t)
			if tc.mutate != nil {
				tc.mutate(pkg)
			}
			_, err := PlanAddon(context.Background(), pkg, tc.args, tc.apis)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.wantErr)
		})
	}
}

func TestPlanAddonChecksImportedCratesOnlyByName(t *testing.T) {
	pkg := planPackage(t)
	pkg.InlineCrates = pkg.InlineCrates[:1]
	pkg.Imports = []CrateImport{{Crate: "kserve", Enabled: true}}
	plan, err := PlanAddon(context.Background(), pkg, nil, map[string]bool{"gateway": false, "argocd": false})
	require.NoError(t, err, "an imported crate's lines are checked when it is fetched and decided")
	assert.Equal(t, false, plan.Definitions["kserve/v1/llm-inference-service"], "kept as written until the crate is fetched")
}

// crate/*/name selects that member in every line of the crate that has it.
func TestPlanAddonExpandsALineGlob(t *testing.T) {
	pkg := planPackage(t)
	pkg.InlineCrates[0] = &crate.Crate{Name: "crossplane", Lines: map[string]crate.Line{
		"v1": {APIVersion: "v1", Definitions: []map[string]interface{}{def("metrics"), def("bucket")}},
		"v2": {APIVersion: "v2", Definitions: []map[string]interface{}{def("metrics")}},
	}}
	pkg.Conditions.Definitions[1].Name = "crossplane/*/metrics"
	plan, err := PlanAddon(context.Background(), pkg, map[string]any{"installWith": "flux"}, map[string]bool{"gateway": false, "argocd": false})
	require.NoError(t, err)
	assert.Equal(t, map[string]bool{
		"cert-manager-default-issuer": false,
		"crossplane/v1/metrics":       true,
		"crossplane/v2/metrics":       true,
	}, plan.Definitions)

	pkg.Imports = []CrateImport{{Crate: "kserve", Enabled: true}}
	pkg.InlineCrates = pkg.InlineCrates[:1]
	pkg.Conditions.Definitions[1].Name = "kserve/*/llm-inference-service"
	plan, err = PlanAddon(context.Background(), pkg, nil, map[string]bool{"gateway": false, "argocd": false})
	require.NoError(t, err)
	assert.Contains(t, plan.Definitions, "kserve/*/llm-inference-service", "an imported crate's glob is expanded when it is fetched")
}

func TestCrateSelection(t *testing.T) {
	p := &Plan{
		Crates:      map[string]CratePlan{"crossplane": {Lines: map[string]bool{"v1": false, "v2": true}}},
		Definitions: map[string]bool{"crossplane/v2/metrics": false, "crossplane/*/usage": true, "kserve/v1/x": false, "issuer": true},
	}
	lines, members := p.CrateSelection("crossplane")
	assert.Equal(t, map[string]bool{"v1": false, "v2": true}, lines)
	assert.Equal(t, map[string]bool{"v2/metrics": false, "*/usage": true}, members)
	lines, members = p.CrateSelection("cert-manager")
	assert.Nil(t, lines)
	assert.Nil(t, members)
}
