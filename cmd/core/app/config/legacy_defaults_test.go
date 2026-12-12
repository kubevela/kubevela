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
	"testing"

	"github.com/spf13/pflag"
	"github.com/stretchr/testify/require"

	"github.com/oam-dev/kubevela/pkg/appfile"
	"github.com/oam-dev/kubevela/pkg/component"
	"github.com/oam-dev/kubevela/pkg/controller"
	"github.com/oam-dev/kubevela/pkg/controller/core.oam.dev/v1beta1/application"
	"github.com/oam-dev/kubevela/pkg/controller/utils"
	"github.com/oam-dev/kubevela/pkg/cue/definition"
	"github.com/oam-dev/kubevela/pkg/cue/externalpackages"
	"github.com/oam-dev/kubevela/pkg/legacy"
	"github.com/oam-dev/kubevela/pkg/webhook/core.oam.dev/v1beta1/applicationrevision"
	"github.com/oam-dev/kubevela/pkg/workflow/providers/query"
)

// Every --legacy-* flag vela-core registers defaults to audit on this release line, and the
// variable it sets starts at audit too, so code that never parses flags behaves the same.
func TestEveryLegacyFlagDefaultsToAudit(t *testing.T) {
	variables := map[string]legacy.Mode{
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
	for name, v := range variables {
		require.Equal(t, legacy.Audit, v, name)
	}

	fs := pflag.NewFlagSet("vela-core", pflag.ContinueOnError)
	NewCUEConfig().AddFlags(fs)
	NewWebhookConfig().AddFlags(fs)
	controller.AddAdmissionFlags(fs)
	registered := map[string]bool{}
	fs.VisitAll(func(f *pflag.Flag) {
		if len(f.Name) > len(legacy.FlagPrefix) && f.Name[:len(legacy.FlagPrefix)] == legacy.FlagPrefix {
			registered[f.Name[len(legacy.FlagPrefix):]] = true
			require.Equal(t, string(legacy.Audit), f.DefValue, f.Name)
		}
	})
	for name := range variables {
		require.True(t, registered[name], "--%s%s is registered", legacy.FlagPrefix, name)
	}
	require.GreaterOrEqual(t, len(registered), 15, "every legacy flag is registered")
}
