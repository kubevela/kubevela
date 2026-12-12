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

package config

import (
	"strings"
	"testing"

	"github.com/spf13/pflag"
	"github.com/stretchr/testify/require"

	"github.com/oam-dev/kubevela/pkg/appfile"
	"github.com/oam-dev/kubevela/pkg/component"
	"github.com/oam-dev/kubevela/pkg/controller"
	"github.com/oam-dev/kubevela/pkg/controller/core.oam.dev/v1beta1/application"
	"github.com/oam-dev/kubevela/pkg/controller/utils"
	velacuex "github.com/oam-dev/kubevela/pkg/cue/cuex"
	"github.com/oam-dev/kubevela/pkg/cue/definition"
	"github.com/oam-dev/kubevela/pkg/cue/externalpackages"
	"github.com/oam-dev/kubevela/pkg/legacy"
	"github.com/oam-dev/kubevela/pkg/oam/renderscope"
	"github.com/oam-dev/kubevela/pkg/webhook/core.oam.dev/v1beta1/applicationrevision"
	"github.com/oam-dev/kubevela/pkg/workflow/providers/query"
)

// Every off/audit/on --legacy-* flag vela-core registers defaults to off, and the variable it
// sets starts at off too, so code that never parses flags behaves the same.
func TestEveryLegacyFlagDefaultsToOff(t *testing.T) {
	want := map[string]legacy.Mode{
		renderscope.FlagClusterScopedReads:       renderscope.LegacyClusterScopedReads,
		renderscope.FlagClusterScopedWrites:      renderscope.LegacyClusterScopedWrites,
		renderscope.FlagCrossNamespaceReads:      renderscope.LegacyCrossNamespaceReads,
		renderscope.FlagCrossNamespaceWrites:     renderscope.LegacyCrossNamespaceWrites,
		velacuex.FlagWorkloadReadProviders:       velacuex.LegacyWorkloadReadProviders,
		velacuex.FlagPlatformPolicyHelm:          velacuex.LegacyPlatformPolicyHelm,
		"namespaced-packages":                    externalpackages.LegacyNamespacedPackages,
		"package-provider-insecure-tls":          externalpackages.LegacyPackageProviderInsecureTLS,
		"revision-writes":                        applicationrevision.LegacyRevisionWrites,
		"ref-objects-cluster-scoped":             component.LegacyRefObjectsClusterScoped,
		appfile.FlagPinnedRevisionOwner:          appfile.LegacyPinnedRevisionOwner,
		definition.FlagServiceAccountRoleVerbs:   definition.LegacyServiceAccountRoleVerbs,
		query.FlagFluxTreeLabels:                 query.LegacyFluxTreeLabels,
		application.FlagWorkflowContextReference: application.LegacyWorkflowContextReference,
		utils.FlagTerraformSharedCache:           utils.LegacyTerraformSharedCache,
	}
	for name, v := range want {
		require.Equal(t, legacy.Off, v, name)
	}

	fs := pflag.NewFlagSet("vela-core", pflag.ContinueOnError)
	NewCUEConfig().AddFlags(fs)
	NewWebhookConfig().AddFlags(fs)
	controller.AddAdmissionFlags(fs)
	var got []string
	fs.VisitAll(func(f *pflag.Flag) {
		if name, ok := strings.CutPrefix(f.Name, legacy.FlagPrefix); ok {
			got = append(got, name)
			require.Equal(t, string(legacy.Off), f.DefValue, f.Name)
		}
	})
	names := make([]string, 0, len(want))
	for name := range want {
		names = append(names, name)
	}
	require.ElementsMatch(t, names, got, "every legacy flag is registered")
}
