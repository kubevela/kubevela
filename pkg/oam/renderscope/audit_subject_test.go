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

package renderscope

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/oam-dev/kubevela/pkg/legacy"
	"github.com/oam-dev/kubevela/pkg/legacy/legacytest"
)

// Each read, write and unscoped call audit mode lets through is reported on the Application the
// render is for, which the controller records in the context.
func TestAuditedUsesNameTheApplication(t *testing.T) {
	withGrants(t, nsWith("vela-system", nil))
	withMode(t, &LegacyCrossNamespaceReads, legacy.Audit)
	withMode(t, &LegacyCrossNamespaceWrites, legacy.Audit)
	withMode(t, &LegacyClusterScopedReads, legacy.Audit)
	withMode(t, &LegacyClusterScopedWrites, legacy.Audit)
	app := legacytest.Application("team-a", "web")
	base, rec := legacytest.WithApplication(context.Background(), app)
	tenant := WithDefinition(WithAppNamespace(base, "team-a"), DefinitionRef{Kind: "WorkflowStepDefinition", Name: "s", Namespace: "team-a"})

	require.NoError(t, CheckRead(tenant, Target{Namespace: "vela-system", Name: "cm", GroupKind: configMap, Namespaced: true}))
	require.NoError(t, CheckWrite(tenant, Target{Namespace: "vela-system", Name: "cm", GroupKind: configMap, Namespaced: true}))
	require.NoError(t, CheckRead(tenant, Target{Name: "r", GroupKind: role}))
	require.NoError(t, CheckWriteFor(base, "team-a", Provenance{Definition: DefinitionRef{Kind: "ComponentDefinition", Name: "c", Namespace: "team-a"}, Tier: TierTenant},
		Target{Name: "r", GroupKind: role}))
	SetScopeRequired(true)
	t.Cleanup(func() { SetScopeRequired(false) })
	require.NoError(t, CheckUnscoped(base, Read, "ConfigMap a/b"))

	msgs := rec.On(app)
	require.Len(t, msgs, 5)
	require.Contains(t, msgs[0], "may not read ConfigMap vela-system/cm")
	require.Contains(t, msgs[0], "--legacy-cross-namespace-reads=audit")
	require.Contains(t, msgs[1], "--legacy-cross-namespace-writes=audit")
	require.Contains(t, msgs[2], "--legacy-cluster-scoped-reads=audit")
	require.Contains(t, msgs[3], "--legacy-cluster-scoped-writes=audit")
	require.Contains(t, msgs[4], "outside an Application render")
}
