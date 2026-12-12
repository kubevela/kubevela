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

// A refusal an administrator lifts with a grant says the failed workflow needs a restart: a
// failed workflow is terminal, so the grant alone changes nothing.
func TestAGrantableRefusalSaysToRestartTheWorkflow(t *testing.T) {
	withModes(t, legacy.Off, legacy.Off)
	err := check(checker(t), "team-a", crb())
	require.ErrorContains(t, err, AnnotationAllowedClusterScopedTypes)
	require.ErrorContains(t, err, "vela workflow restart")

	err = check(checker(t), "team-a", deployment(oam.SystemDefinitionNamespace))
	require.Error(t, err)
	require.NotContains(t, err.Error(), "vela workflow restart", "no grant lifts it")

	withModes(t, legacy.Audit, legacy.Audit)
	app := legacytest.Application("team-a", "web")
	ctx, rec := legacytest.WithApplication(context.Background(), app)
	require.NoError(t, checker(t).Check(ctx, "team-a", []*unstructured.Unstructured{crb()}))
	require.NotContains(t, rec.On(app)[0], "vela workflow restart", "nothing failed under audit")
}
