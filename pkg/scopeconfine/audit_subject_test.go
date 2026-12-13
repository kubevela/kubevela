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

package scopeconfine

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/oam-dev/kubevela/pkg/legacy"
	"github.com/oam-dev/kubevela/pkg/legacy/legacytest"
	"github.com/oam-dev/kubevela/pkg/oam"
)

// A write dispatch lets through under audit is reported on the Application being dispatched,
// which the controller records in the context.
func TestAuditedDispatchNamesTheApplication(t *testing.T) {
	withModes(t, legacy.Audit, legacy.Audit)
	app := legacytest.Application("team-a", "web")
	ctx, rec := legacytest.WithApplication(context.Background(), app)
	c := checker(t)

	require.NoError(t, c.Check(ctx, "team-a", []*unstructured.Unstructured{deployment(oam.SystemDefinitionNamespace)}))
	require.NoError(t, c.Check(ctx, "team-a", []*unstructured.Unstructured{crb()}))
	require.NoError(t, c.CheckRendered(ctx, "team-a", []*unstructured.Unstructured{deployment(oam.SystemDefinitionNamespace)}))

	msgs := rec.On(app)
	require.Len(t, msgs, 3)
	require.Contains(t, msgs[0], "reserved for the system")
	require.Contains(t, msgs[0], "--legacy-cross-namespace-writes=audit")
	require.Contains(t, msgs[1], "ClusterRoleBinding")
	require.Contains(t, msgs[1], "--legacy-cluster-scoped-writes=audit")
}
