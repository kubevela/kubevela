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
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/oam-dev/kubevela/pkg/features"
	"github.com/oam-dev/kubevela/pkg/oam"
	httpoption "github.com/oam-dev/kubevela/pkg/utils/common"
)

const gatesParams = "parameter: namespaceIssuers: *false | bool\n"

const gatesDoc = `scenarios: issuers: {label: "Namespace issuers", when: parameter.namespaceIssuers, example: parameter: namespaceIssuers: true}
system: conditional: [{featureGates: ["EnableGlobalPolicies"], scenario: "issuers"}]
`

func gatesPackage(t *testing.T, doc string) *InstallPackage {
	t.Helper()
	return &InstallPackage{Meta: Meta{Name: "cb", Conditions: cbConditions(t, doc, gatesParams)}, Parameters: gatesParams}
}

func TestParseConditionsReadsFeatureGates(t *testing.T) {
	c := cbConditions(t, gatesDoc, gatesParams)
	require.Len(t, c.Requirements, 1)
	assert.Equal(t, ConditionalRequirement{
		FeatureGates: []string{"EnableGlobalPolicies"},
		Conditional:  Conditional{Path: "system.conditional[0]", Scenarios: []string{"issuers"}},
	}, c.Requirements[0])
}

func TestParseConditionsRefusesMalformedFeatureGates(t *testing.T) {
	cases := map[string]struct {
		doc     string
		wantErr string
	}{
		"a single gate written as a string": {
			doc:     `system: conditional: [{featureGates: "EnableGlobalPolicies"}]`,
			wantErr: "addon cb: metadata.cue: system.conditional[0]: featureGates must be a list of strings",
		},
		"a gate that is not a string": {
			doc:     `system: conditional: [{featureGates: [true]}]`,
			wantErr: "addon cb: metadata.cue: system.conditional[0]: featureGates must be a list of strings",
		},
		"an empty gate": {
			doc:     `system: conditional: [{featureGates: [""]}]`,
			wantErr: "addon cb: metadata.cue: system.conditional[0]: featureGates[0] is empty",
		},
		"no gates": {
			doc:     `system: conditional: [{featureGates: []}]`,
			wantErr: "addon cb: metadata.cue: system.conditional[0]: set one of vela, kubernetes or featureGates",
		},
		"gates on another entry": {
			doc:     `dependencies: [{name: "fluxcd", featureGates: ["EnableGlobalPolicies"]}]`,
			wantErr: `addon cb: metadata.cue: dependencies[0]: unknown field "featureGates"`,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := ParseConditions("cb", tc.doc, gatesParams)
			require.Error(t, err)
			assert.Equal(t, tc.wantErr, err.Error())
		})
	}
}

func TestPlanAddonCarriesConditionalFeatureGates(t *testing.T) {
	pkg := gatesPackage(t, gatesDoc)
	plan, err := PlanAddon(context.Background(), pkg, map[string]any{"namespaceIssuers": true})
	require.NoError(t, err)
	require.Len(t, plan.Requirements, 1)
	assert.Equal(t, PlannedRequirement{FeatureGates: []string{"EnableGlobalPolicies"}, From: "system.conditional[0]", Scenarios: []string{"issuers"}}, plan.Requirements[0])
	assert.Equal(t, "featureGates EnableGlobalPolicies (system.conditional[0])", plan.Requirements[0].String())

	plan, err = PlanAddon(context.Background(), pkg, nil)
	require.NoError(t, err)
	assert.Empty(t, plan.Requirements, "the gate applies only in its scenario")
}

func TestCheckPlannedRequirementsChecksConditionalFeatureGates(t *testing.T) {
	pkg := &InstallPackage{Meta: Meta{Name: "cb"}}
	plan := &Plan{Requirements: []PlannedRequirement{{FeatureGates: []string{"EnableGlobalPolicies"}, From: "system.conditional[0]", Scenarios: []string{"issuers"}}}}

	require.NoError(t, CheckPlannedRequirements(pkg, plan, factsWith("", "", map[string]bool{"EnableGlobalPolicies": true})))

	err := CheckPlannedRequirements(pkg, plan, factsWith("", "", map[string]bool{"EnableGlobalPolicies": false}))
	require.Error(t, err)
	assert.True(t, errors.Is(err, ErrVersionMismatch))
	assert.Contains(t, err.Error(), "needs feature gate EnableGlobalPolicies, which is off in vela-core (system.conditional[0])")

	err = CheckPlannedRequirements(pkg, plan, factsWith("", "", nil))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "needs feature gate EnableGlobalPolicies, which vela-core does not have (system.conditional[0])")
}

func TestCheckConditionalRequirementsChecksFeatureGates(t *testing.T) {
	pkg := gatesPackage(t, gatesDoc)
	plan := &Plan{Requirements: []PlannedRequirement{{FeatureGates: []string{"EnableGlobalPolicies"}, From: "system.conditional[0]", Scenarios: []string{"issuers"}}}}
	published := func(state string) client.Client {
		cm := &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Namespace: oam.SystemDefinitionNamespace, Name: features.FeatureGatesConfigMapName},
			Data:       map[string]string{"EnableGlobalPolicies": state},
		}
		return fake.NewClientBuilder().WithScheme(httpoption.Scheme).WithObjects(cm).Build()
	}

	err := CheckConditionalRequirements(context.Background(), published("false"), nil, pkg, plan)
	require.Error(t, err)
	assert.True(t, errors.Is(err, ErrVersionMismatch))
	assert.Contains(t, err.Error(), "addon cb requires feature gates EnableGlobalPolicies for Namespace issuers: ")
	assert.Contains(t, err.Error(), "feature gate EnableGlobalPolicies is off in vela-core")

	require.NoError(t, CheckConditionalRequirements(context.Background(), published("true"), nil, pkg, plan))

	plan.Requirements[0].FeatureGates = nil
	require.NoError(t, CheckConditionalRequirements(context.Background(), published("false"), nil, pkg, plan), "a requirement with no gates reads none")
}

func TestLintAddonRefusesAnUnknownConditionalFeatureGate(t *testing.T) {
	pkg := gatesPackage(t, `scenarios: issuers: {label: "Namespace issuers", when: parameter.namespaceIssuers, example: parameter: namespaceIssuers: true}
system: conditional: [{featureGates: ["EnableGlobalPolicys"], scenario: "issuers"}]
`)
	pkg.SystemRequirements = &SystemRequirements{VelaVersion: ">=1.12.0"}
	findings, err := LintAddon(context.Background(), pkg)
	require.NoError(t, err)
	assert.Equal(t, []LintFinding{{Severity: LintError, Path: "metadata.cue: system.conditional[0].featureGates",
		Message: "EnableGlobalPolicys is not a KubeVela feature gate"}}, findings)

	pkg = gatesPackage(t, gatesDoc)
	pkg.SystemRequirements = &SystemRequirements{VelaVersion: ">=1.12.0"}
	findings, err = LintAddon(context.Background(), pkg)
	require.NoError(t, err)
	assert.Empty(t, findings)
}
