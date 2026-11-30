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

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAPIRefStringOmitsTheCoreGroup(t *testing.T) {
	assert.Equal(t, "ConfigMap", APIRef{Kind: "ConfigMap"}.String())
	assert.Equal(t, "Thing.x.io", APIRef{Group: "x.io", Kind: "Thing"}.String())
}

func TestHasRequirements(t *testing.T) {
	for name, tc := range map[string]struct {
		crateCue, v2Cue string
		want            bool
	}{
		"none":          {want: false},
		"crate-level":   {crateCue: "system: vela: \">=1.12.0\"\n", want: true},
		"one line only": {v2Cue: "system: featureGates: [\"X\"]\n", want: true},
	} {
		t.Run(name, func(t *testing.T) {
			c, err := ParseCrate(requirementsCrateFS(tc.crateCue, "", tc.v2Cue))
			require.NoError(t, err)
			assert.Equal(t, tc.want, c.HasRequirements())
		})
	}
}

func TestCheckRequirementsSkipsADisabledCrate(t *testing.T) {
	parsed, err := ParseCrate(requirementsCrateFS("enabled: false\nsystem: vela: \">=9.0.0\"\n", "", ""))
	require.NoError(t, err)
	require.NoError(t, CheckRequirements(parsed, facts{vela: "v1.12.0"}.Facts()))
}

func TestCheckRequirementsReportsALineAPILookupFailure(t *testing.T) {
	parsed, err := ParseCrate(requirementsCrateFS("", "", "system: apis: [{group: \"x.io\", kind: \"Thing\"}]\n"))
	require.NoError(t, err)
	decided, err := Decide(context.Background(), parsed, Install{Cluster: cluster(31)}, nil)
	require.NoError(t, err)
	err = CheckRequirements(decided, facts{vela: "v1.12.0", err: errors.New("discovery is down")}.Facts())
	require.Error(t, err)
	assert.False(t, errors.Is(err, ErrRequirementNotMet))
	assert.Contains(t, err.Error(), "line v2 of crate kit: check the API Thing.x.io: discovery is down")
}

func TestSatisfiesRefusesAnUnparseableConstraint(t *testing.T) {
	assert.False(t, satisfies("v1.12.0", "newest"))
}
