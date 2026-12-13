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
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// A refusal a grant lifts says the failed workflow needs a restart once it is granted; one no
// grant lifts does not.
func TestGrantableRefusalsSayToRestartTheWorkflow(t *testing.T) {
	withGrants(t, nsWith("vela-system", nil), nsWith("vault", nil))
	tenant := WithDefinition(WithAppNamespace(context.Background(), "team-a"), DefinitionRef{Kind: "WorkflowStepDefinition", Name: "s", Namespace: "team-a"})
	get := func(ns string, gk schema.GroupKind) Target {
		return Target{Namespace: ns, Name: "x", GroupKind: gk, Namespaced: true}
	}

	for name, err := range map[string]error{
		"a read grant":   CheckRead(tenant, get("vela-system", configMap)),
		"a write grant":  CheckWrite(tenant, get("vela-system", configMap)),
		"a Secret grant": CheckRead(tenant, get("vault", secret)),
	} {
		require.ErrorContains(t, err, "vela workflow restart", name)
	}
	for name, err := range map[string]error{
		"cluster-scoped":  CheckWrite(tenant, Target{Name: "x", GroupKind: schema.GroupKind{Group: "rbac.authorization.k8s.io", Kind: "ClusterRoleBinding"}}),
		"never granted":   CheckWrite(tenant, get("vela-system", role)),
		"another cluster": CheckRead(tenant, Target{Cluster: "edge", Namespace: "team-a", Name: "x", GroupKind: configMap, Namespaced: true}),
	} {
		require.Error(t, err, name)
		require.NotContains(t, err.Error(), "vela workflow restart", name)
	}
}
