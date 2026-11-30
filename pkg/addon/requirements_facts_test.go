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
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/oam-dev/kubevela/pkg/crate"
)

func factsWith(vela, kubernetes string, gates map[string]bool) crate.Facts {
	return crate.Facts{
		VelaVersion:       vela,
		KubernetesVersion: kubernetes,
		Gate: func(name string) (bool, bool) {
			on, known := gates[name]
			return on, known
		},
	}
}

func TestCheckPlannedRequirements(t *testing.T) {
	pkg := &InstallPackage{Meta: Meta{Name: "kit", SystemRequirements: &SystemRequirements{FeatureGates: []string{"EnableCrateComponent"}}}}
	plan := &Plan{
		APIs: map[string]bool{"xrd": false},
		Requirements: []PlannedRequirement{
			{Vela: ">=1.12.0", Kubernetes: ">=1.30.0", From: MetadataFileName},
			{API: "xrd", From: "scenarios.crossplane", Scenarios: []string{"crossplane"}},
		},
	}
	on := map[string]bool{"EnableCrateComponent": true}

	t.Run("met", func(t *testing.T) {
		met := &Plan{Requirements: plan.Requirements[:1]}
		require.NoError(t, CheckPlannedRequirements(pkg, met, factsWith("v1.12.0", "v1.31.0", on)))
	})
	t.Run("each unmet requirement is named", func(t *testing.T) {
		err := CheckPlannedRequirements(pkg, plan, factsWith("v1.11.2", "v1.29.4", map[string]bool{"EnableCrateComponent": false}))
		require.Error(t, err)
		assert.True(t, errors.Is(err, ErrVersionMismatch))
		for _, want := range []string{
			"feature gate EnableCrateComponent is off",
			"KubeVela >=1.12.0; vela-core is v1.11.2",
			"Kubernetes >=1.30.0; the cluster is v1.29.4",
			"API xrd, which the cluster does not serve",
		} {
			assert.Contains(t, err.Error(), want)
		}
	})
	t.Run("a gate vela-core does not have", func(t *testing.T) {
		err := CheckPlannedRequirements(pkg, &Plan{}, factsWith("", "", nil))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "vela-core has no feature gate EnableCrateComponent")
	})
	t.Run("versions that are not given are not checked", func(t *testing.T) {
		require.NoError(t, CheckPlannedRequirements(pkg, &Plan{Requirements: plan.Requirements[:1]}, factsWith("", "", on)))
	})
}
