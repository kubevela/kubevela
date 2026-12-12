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

package legacyflags

import (
	"testing"

	"github.com/spf13/pflag"
	"github.com/stretchr/testify/require"

	velacuex "github.com/oam-dev/kubevela/pkg/cue/cuex"
	"github.com/oam-dev/kubevela/pkg/legacy"
	"github.com/oam-dev/kubevela/pkg/oam/renderscope"
)

func TestAddRenderFlags(t *testing.T) {
	fs := pflag.NewFlagSet("x", pflag.ContinueOnError)
	AddRenderFlags(fs)
	for name, def := range Defaults {
		f := fs.Lookup(legacy.FlagPrefix + name)
		require.NotNil(t, f, name)
		require.Equal(t, string(def), f.DefValue, name)
	}
	require.NoError(t, fs.Parse([]string{"--legacy-cross-namespace-reads=audit", "--legacy-workload-read-providers=on"}))
	t.Cleanup(func() {
		renderscope.LegacyCrossNamespaceReads, velacuex.LegacyWorkloadReadProviders = legacy.Off, legacy.Off
	})
	require.Equal(t, legacy.Audit, renderscope.LegacyCrossNamespaceReads)
	require.Equal(t, legacy.On, velacuex.LegacyWorkloadReadProviders)
	require.Equal(t, legacy.Off, renderscope.LegacyCrossNamespaceWrites)
	require.Error(t, fs.Parse([]string{"--legacy-cross-namespace-writes=yes"}))
}

// initialModes are the legacy variables' values before any flag set registers them, taken when
// the test binary starts.
var initialModes = map[string]legacy.Mode{
	renderscope.FlagClusterScopedReads:   renderscope.LegacyClusterScopedReads,
	renderscope.FlagClusterScopedWrites:  renderscope.LegacyClusterScopedWrites,
	renderscope.FlagCrossNamespaceReads:  renderscope.LegacyCrossNamespaceReads,
	renderscope.FlagCrossNamespaceWrites: renderscope.LegacyCrossNamespaceWrites,
	velacuex.FlagWorkloadReadProviders:   velacuex.LegacyWorkloadReadProviders,
	velacuex.FlagPlatformPolicyHelm:      velacuex.LegacyPlatformPolicyHelm,
}

// A process that never registers the flags (a library caller, a test) runs with the variables'
// initial values, so they must match the defaults the flags declare: changing one without the
// other would make the flag's help lie about what an unflagged render does.
func TestDefaultsMatchInitialValues(t *testing.T) {
	require.Equal(t, initialModes, Defaults)
}
