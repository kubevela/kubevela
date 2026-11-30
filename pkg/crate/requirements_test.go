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

package crate

import (
	"context"
	"errors"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func requirementsCrateFS(crateCue, v1Cue, v2Cue string) fstest.MapFS {
	return fstest.MapFS{
		"_crate.cue":                 {Data: []byte("crate: \"kit\"\nversion: \"1.0.0\"\n" + crateCue)},
		"v1/_version.cue":            {Data: []byte("apiVersion: \"v1\"\n" + v1Cue)},
		"v1/definitions/widget.yaml": {Data: []byte("apiVersion: core.oam.dev/v1beta1\nkind: ComponentDefinition\nmetadata:\n  name: widget\n")},
		"v2/_version.cue":            {Data: []byte("apiVersion: \"v2\"\n" + v2Cue)},
		"v2/definitions/widget.yaml": {Data: []byte("apiVersion: core.oam.dev/v1beta1\nkind: ComponentDefinition\nmetadata:\n  name: widget\n")},
	}
}

func TestParseRequirements(t *testing.T) {
	c, err := ParseCrate(requirementsCrateFS(
		"system: {\n\tvela: \">=1.12.0\"\n\tfeatureGates: [\"EnableDefinitionInheritance\"]\n\tapis: [{group: \"apiextensions.crossplane.io\", kind: \"CompositeResourceDefinition\"}]\n}\n",
		"",
		"system: kubernetes: \">=1.31.0\"\n"))
	require.NoError(t, err)
	assert.Equal(t, Requirements{
		Vela:         ">=1.12.0",
		FeatureGates: []string{"EnableDefinitionInheritance"},
		APIs:         []APIRef{{Group: "apiextensions.crossplane.io", Kind: "CompositeResourceDefinition"}},
	}, c.Requirements)
	assert.Equal(t, Requirements{}, c.Lines["v1"].Requirements)
	assert.Equal(t, Requirements{Kubernetes: ">=1.31.0"}, c.Lines["v2"].Requirements)
}

func TestParseRequirementsRefusesBadBlocks(t *testing.T) {
	for name, tc := range map[string]struct{ system, want string }{
		"unknown field":       {"system: helm: \">=3\"\n", `unknown field "helm"`},
		"bad constraint":      {"system: vela: \"newest\"\n", "system.vela"},
		"api without kind":    {"system: apis: [{group: \"x.io\"}]\n", "system.apis[0] must be {group, kind}"},
		"empty gate":          {"system: featureGates: [\"\"]\n", "system.featureGates[0] is empty"},
		"not a struct":        {"system: \"new\"\n", "_crate.cue: system"},
		"not a literal value": {"system: vela: parameter.v\n", "must be a literal"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := ParseCrate(requirementsCrateFS(tc.system, "", ""))
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
		})
	}
	_, err := ParseCrate(requirementsCrateFS("", "", "system: kubernetes: \"soon\"\n"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "v2/_version.cue")
}

func TestEnabledConditionIgnoresTheSystemBlock(t *testing.T) {
	parsed, err := ParseCrate(requirementsCrateFS(
		"system: apis: [{group: \"x.io\", kind: \"Thing\"}]\nenabled: context.cluster.kubernetesVersion.minor >= 30\n", "", ""))
	require.NoError(t, err)
	decided, err := Decide(context.Background(), parsed, Install{Cluster: cluster(31)}, nil)
	require.NoError(t, err)
	assert.True(t, decided.Lines["v1"].Enabled)
}

type facts struct {
	vela, kubernetes string
	gates            map[string]bool
	served           map[string]bool
	err              error
}

func (f facts) Facts() Facts {
	return Facts{
		VelaVersion:       f.vela,
		KubernetesVersion: f.kubernetes,
		Gate: func(name string) (bool, bool) {
			on, known := f.gates[name]
			return on, known
		},
		Serves: func(group, kind string) (bool, error) {
			return f.served[group+"/"+kind], f.err
		},
	}
}

func TestCheckRequirements(t *testing.T) {
	ok := facts{vela: "v1.12.0", kubernetes: "v1.31.2", gates: map[string]bool{"EnableDefinitionInheritance": true, "EnableCueValidation": false},
		served: map[string]bool{"x.io/Thing": true}}
	decide := func(t *testing.T, crateCue, v2Cue string, lines map[string]bool) *Crate {
		t.Helper()
		parsed, err := ParseCrate(requirementsCrateFS(crateCue, "", v2Cue))
		require.NoError(t, err)
		decided, err := Decide(context.Background(), parsed, Install{Cluster: cluster(31), Lines: lines}, nil)
		require.NoError(t, err)
		return decided
	}

	t.Run("met", func(t *testing.T) {
		c := decide(t, "system: {vela: \">=1.12.0\", kubernetes: \">=1.30.0\", featureGates: [\"EnableDefinitionInheritance\"], apis: [{group: \"x.io\", kind: \"Thing\"}]}\n", "", nil)
		require.NoError(t, CheckRequirements(c, ok.Facts()))
	})
	t.Run("every unmet requirement is named, crate and line", func(t *testing.T) {
		c := decide(t,
			"system: {vela: \">=1.13.0\", featureGates: [\"EnableCueValidation\", \"EnableTimeTravel\"], apis: [{group: \"y.io\", kind: \"Other\"}]}\n",
			"system: kubernetes: \">=1.32.0\"\n", nil)
		err := CheckRequirements(c, ok.Facts())
		require.Error(t, err)
		assert.True(t, errors.Is(err, ErrRequirementNotMet))
		for _, want := range []string{
			"crate kit needs KubeVela >=1.13.0; vela-core is v1.12.0",
			"crate kit needs the feature gate EnableCueValidation, which is off in vela-core",
			"crate kit needs the feature gate EnableTimeTravel, which vela-core does not have",
			"crate kit needs the API Other.y.io, which the cluster does not serve",
			"line v2 of crate kit needs Kubernetes >=1.32.0; the cluster is v1.31.2",
		} {
			assert.Contains(t, err.Error(), want)
		}
	})
	t.Run("a line that does not install needs nothing", func(t *testing.T) {
		c := decide(t, "", "system: kubernetes: \">=1.32.0\"\n", map[string]bool{"v2": false})
		require.NoError(t, CheckRequirements(c, ok.Facts()))
	})
	t.Run("a pre-release of the floor does not meet it", func(t *testing.T) {
		c := decide(t, "system: vela: \">=1.12.0\"\n", "", nil)
		f := ok
		f.vela = "v1.12.0-alpha.3"
		require.Error(t, CheckRequirements(c, f.Facts()))
		f.vela = "v1.13.0-alpha.1"
		require.NoError(t, CheckRequirements(c, f.Facts()))
	})
	t.Run("a development build is not checked against version floors", func(t *testing.T) {
		c := decide(t, "system: vela: \">=1.12.0\"\n", "", nil)
		f := ok
		f.vela = "UNKNOWN"
		require.NoError(t, CheckRequirements(c, f.Facts()))
	})
	t.Run("an API lookup that fails is an error, not a refusal", func(t *testing.T) {
		c := decide(t, "system: apis: [{group: \"x.io\", kind: \"Thing\"}]\n", "", nil)
		f := ok
		f.err = errors.New("discovery is down")
		err := CheckRequirements(c, f.Facts())
		require.Error(t, err)
		assert.False(t, errors.Is(err, ErrRequirementNotMet))
		assert.Contains(t, err.Error(), "discovery is down")
	})
	t.Run("an undecided crate is refused", func(t *testing.T) {
		parsed, err := ParseCrate(requirementsCrateFS("enabled: context.cluster.kubernetesVersion.minor >= 30\n", "", ""))
		require.NoError(t, err)
		require.Error(t, CheckRequirements(parsed, ok.Facts()))
	})
}
