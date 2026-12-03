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
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

// A plan prints a row per heading with something to say, its columns
// aligned, scenarios and why each entry applies named by label.
func TestDescribePlan(t *testing.T) {
	pkg := planPackage(t)
	plan, err := PlanAddon(context.Background(), pkg, map[string]any{"installWith": "flux"})
	require.NoError(t, err)
	plan.Crates["crossplane"] = CratePlan{Lines: plan.Crates["crossplane"].Lines, DeprecatedLines: map[string]string{"v1": "addon:crossplane@0.9.0"}}

	got := DescribePlan(plan, PlanView{Conditions: pkg.Conditions, Checked: true,
		Dependencies: map[string]string{"cert-manager": "enabled 1.17.0", "fluxcd": "will install"}})
	assert.Equal(t, strings.Join([]string{
		"Plan for crossplane 1.0.0",
		"  Scenarios     crossplane-2 (Crossplane 2.x or later), flux (Installed with Flux); not: argo, crossplane-1, issuers, llm, llm-without-gateway",
		"  Requirements  vela >=1.12.0 ok, kubernetes >=1.31.0 (Crossplane 2.x or later) ok",
		"  Dependencies  cert-manager enabled 1.17.0, fluxcd >=2.3.0 (Installed with Flux) will install",
		"  Crates        crossplane: line v2 (Crossplane 2.x or later); v1 not selected",
		"  Definitions   kserve/v1/llm-inference-service applies; left out: cert-manager-default-issuer",
		"  Deprecated    crossplane/v1 kept while in use, left out by addon crossplane@0.9.0",
	}, "\n"), strings.Join(got, "\n"))

	got = DescribePlan(plan, PlanView{})
	assert.Equal(t, strings.Join([]string{
		"Plan for crossplane 1.0.0",
		"  Scenarios     crossplane-2, flux; not: argo, crossplane-1, issuers, llm, llm-without-gateway",
		"  Requirements  vela >=1.12.0, kubernetes >=1.31.0 (crossplane-2)",
		"  Dependencies  cert-manager, fluxcd >=2.3.0 (flux)",
		"  Crates        crossplane: line v2; v1 not selected",
		"  Definitions   kserve/v1/llm-inference-service applies; left out: cert-manager-default-issuer",
		"  Deprecated    crossplane/v1 kept while in use, left out by addon crossplane@0.9.0",
	}, "\n"), strings.Join(got, "\n"), "a recorded plan, without the addon's metadata.cue")
}

// An addon with nothing conditional prints only what it has.
func TestDescribePlanOfAPlainAddon(t *testing.T) {
	plan := &Plan{Addon: "kit", Version: "1.0.0", Definitions: map[string]bool{"a": true, "b": true},
		Crates: map[string]CratePlan{"s3": {DeprecatedDefinitions: map[string]string{"v1/queue": "addon:kit@0.9.0"}}}}
	assert.Equal(t, []string{
		"Plan for kit 1.0.0",
		"  Definitions  all apply",
		"  Deprecated   s3/v1/queue kept while in use, left out by addon kit@0.9.0",
	}, DescribePlan(plan, PlanView{}))
	assert.Equal(t, []string{"Plan for kit 1.0.0"}, DescribePlan(&Plan{Addon: "kit", Version: "1.0.0"}, PlanView{}))
}

// A hidden scenario's entries are noted by its qualifier, what it says of them.
func TestDescribePlanNotesAHiddenScenarioByItsQualifier(t *testing.T) {
	doc := `scenarios: {
	llm: {label: "LLM serving", when: parameter.llm, example: parameter: llm: true}
	"llm-envoy-gateway": {hidden: true, qualifier: "unless gatewayAPI is existing", when: parameter.llm && parameter.gatewayAPI == "envoy-gateway", example: parameter: llm: true}
}
dependencies: [{name: "envoy-gateway", version: ">=1.0.0", scenario: "llm-envoy-gateway"}]`
	params := `parameter: {llm: *false | bool, gatewayAPI: *"envoy-gateway" | "existing"}`
	pkg := resourcesPackage("cb")
	pkg.Parameters = params
	pkg.Conditions = cbConditions(t, doc, params)

	plan, err := PlanAddon(context.Background(), pkg, map[string]any{"llm": true})
	require.NoError(t, err)
	assert.Contains(t, DescribePlan(plan, PlanView{Conditions: pkg.Conditions}),
		"  Dependencies  envoy-gateway >=1.0.0 (unless gatewayAPI is existing)")
}

// A dry run prints the plan, as YAML comments, ahead of the objects.
func TestDryRunPrintsThePlanFirst(t *testing.T) {
	doc := `scenarios: flux: {label: "the Flux installer", when: parameter.installWith == "flux", example: parameter: installWith: "flux"}
dependencies: [{name: "fluxcd", version: ">=2.3.0", scenario: "flux"}]`
	params := `parameter: {installWith: *"helm" | "flux"}`
	pkg := resourcesPackage("cb")
	pkg.Parameters = params
	pkg.Conditions = cbConditions(t, doc, params)

	h := icInstaller(icClient(interceptor.Funcs{}), nil, DryRunAddon, SkipValidateVersion)
	_, err := h.enableAddon(context.Background(), pkg)
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(h.dryRunBuff.String(), `# Plan for cb 1.0.0
#   Scenarios  none hold; not: flux
metadata:
`), h.dryRunBuff.String())
}

// A dry run says what the enable does with each dependency.
func TestDependencyStates(t *testing.T) {
	plan := &Plan{Dependencies: []PlannedDependency{{Name: "fluxcd"}, {Name: "kruise"}}}
	h := icInstaller(icClient(interceptor.Funcs{}, cbAddonApp("fluxcd", "2.4.0")), nil)
	states, err := h.dependencyStates(context.Background(), plan)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"fluxcd": "enabled 2.4.0", "kruise": "will install"}, states)
}
