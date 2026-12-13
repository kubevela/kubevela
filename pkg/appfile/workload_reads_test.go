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
	"testing"

	"github.com/stretchr/testify/require"

	velacuex "github.com/oam-dev/kubevela/pkg/cue/cuex"
	"github.com/oam-dev/kubevela/pkg/legacy"
)

// On this release line --legacy-workload-read-providers defaults to audit:
// a component template that reads the cluster keeps rendering, confined, and
// off refuses it.
func TestWorkloadReadProvidersFollowTheLegacyFlag(t *testing.T) {
	require.Equal(t, legacy.Audit, velacuex.LegacyWorkloadReadProviders, "the 1.10 default")
	got, err := renderReader(t, readerComponent("vela-system", "ConfigMap", "team-a", "settings", "v"))
	require.NoError(t, err)
	require.Equal(t, "mine", got)
	_, err = renderReader(t, readerComponent("vela-system", "ConfigMap", "vela-system", "settings", "v"))
	require.ErrorContains(t, err, "readable-from", "the flag does not lift the read rule")

	velacuex.LegacyWorkloadReadProviders = legacy.Off
	t.Cleanup(func() { velacuex.LegacyWorkloadReadProviders = legacy.Audit })
	_, err = renderReader(t, readerComponent("vela-system", "ConfigMap", "team-a", "settings", "v"))
	require.ErrorContains(t, err, "kube.#Get is not available in component, trait or policy templates")
	require.ErrorContains(t, err, "--legacy-workload-read-providers=audit or on")
}
