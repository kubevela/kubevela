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

	"github.com/oam-dev/kubevela/pkg/appfile"
	velacuex "github.com/oam-dev/kubevela/pkg/cue/cuex"
	"github.com/oam-dev/kubevela/pkg/cue/definition"
	"github.com/oam-dev/kubevela/pkg/legacy"
	"github.com/oam-dev/kubevela/pkg/oam/renderscope"
)

// initialModes are the flag variables' values as their packages declare them, captured when
// the test binary starts, before any flag is registered or parsed.
var initialModes = map[string]legacy.Mode{
	renderscope.FlagClusterScopedReads:     renderscope.LegacyClusterScopedReads,
	renderscope.FlagClusterScopedWrites:    renderscope.LegacyClusterScopedWrites,
	renderscope.FlagCrossNamespaceReads:    renderscope.LegacyCrossNamespaceReads,
	renderscope.FlagCrossNamespaceWrites:   renderscope.LegacyCrossNamespaceWrites,
	velacuex.FlagWorkloadReadProviders:     velacuex.LegacyWorkloadReadProviders,
	velacuex.FlagPlatformPolicyHelm:        velacuex.LegacyPlatformPolicyHelm,
	definition.FlagServiceAccountRoleVerbs: definition.LegacyServiceAccountRoleVerbs,
	appfile.FlagPinnedRevisionOwner:        appfile.LegacyPinnedRevisionOwner,
}

// Code that never registers the flags (tests, library users) runs with the variables' declared
// values, and vela-core with Defaults: the two must agree, so a default changed in one place is
// caught.
func TestDefaultsMatchTheVariables(t *testing.T) {
	require.Equal(t, len(initialModes), len(Defaults), "every flag is in both")
	for name, def := range Defaults {
		initial, ok := initialModes[name]
		require.True(t, ok, name)
		require.Equal(t, initial, def, name)
	}
}

func TestAddRenderFlags(t *testing.T) {
	fs := pflag.NewFlagSet("x", pflag.ContinueOnError)
	AddRenderFlags(fs)
	for name, def := range Defaults {
		f := fs.Lookup(legacy.FlagPrefix + name)
		require.NotNil(t, f, name)
		require.Equal(t, string(def), f.DefValue, name)
	}
	for name, def := range Defaults {
		require.Equal(t, legacy.Audit, def, name, "every flag is audit by default on this release line")
	}
	require.NoError(t, fs.Parse([]string{"--legacy-cross-namespace-reads=audit", "--legacy-workload-read-providers=on"}))
	t.Cleanup(func() {
		renderscope.LegacyCrossNamespaceReads, velacuex.LegacyWorkloadReadProviders = legacy.Audit, legacy.Audit
	})
	require.Equal(t, legacy.Audit, renderscope.LegacyCrossNamespaceReads)
	require.Equal(t, legacy.On, velacuex.LegacyWorkloadReadProviders)
	require.Equal(t, legacy.Audit, renderscope.LegacyCrossNamespaceWrites)
	require.Error(t, fs.Parse([]string{"--legacy-cross-namespace-writes=yes"}))
}
