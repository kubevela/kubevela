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

package appfile

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/oam-dev/kubevela/apis/types"
)

func TestListDefinitionsReportsAListFailureForEveryKind(t *testing.T) {
	boom := errors.New("apiserver unavailable")
	cli := faultyReader{Reader: resolutionClient(t), listErr: func([]client.ListOption) error { return boom }}
	for _, capType := range []types.CapType{
		types.TypeComponentDefinition, types.TypeWorkload, types.TypeTrait,
		types.TypePolicy, types.TypeWorkflowStep, types.TypeSource,
	} {
		t.Run(string(capType), func(t *testing.T) {
			_, err := listDefinitions(appCtx(), cli, capType)
			assert.ErrorIs(t, err, boom)

			got, err := ResolveCrateType(appCtx(), cli, "missing", capType)
			require.NoError(t, err, "a failed hint search leaves the not-found to the caller")
			assert.Equal(t, "missing", got)
		})
	}
}

func TestListDefinitionsRefusesAnUnsupportedKind(t *testing.T) {
	_, err := listDefinitions(appCtx(), resolutionClient(t), types.CapType("Bogus"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), `unsupported capType "Bogus" for crate type resolution`)
}

// A kind with no spec.crate cannot back a Form 3 reference, even under the
// derived name, including a WorkloadDefinition a component type would fall
// back to.
func TestResolveCrateTypeForm3RefusesAKindWithoutACrateIdentity(t *testing.T) {
	for _, capType := range []types.CapType{types.TypeWorkload, types.TypeComponentDefinition} {
		t.Run(string(capType), func(t *testing.T) {
			cli := resolutionClient(t, crateDefinitionOf(types.TypeWorkload, appNS, "kit", "v1", "thing"))
			_, err := ResolveCrateType(appCtx(), cli, "kit/v1/thing", capType)
			require.Error(t, err)
			assert.Contains(t, err.Error(), `definition "kit-v1-thing" is not in a crate (no spec.crate)`)
		})
	}
}
