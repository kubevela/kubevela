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

package component

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1alpha1"
	"github.com/oam-dev/kubevela/pkg/componentdispatch"
)

// Every status vela-agent writes is signed with the key it publishes, and still verifies once
// the API server has stored it.
func TestSignsEveryStatusItWrites(t *testing.T) {
	ctx := context.Background()
	h := newHub(t)
	h.reconc.StatusKey = &componentdispatch.LazyAgentKey{Client: testClient, Namespace: h.ns}
	h.dispatch(h.component("backend", 1, ready(h, "yes"), nil))
	h.settle("backend")

	cm := &corev1.ConfigMap{}
	require.NoError(t, testClient.Get(ctx, client.ObjectKey{Namespace: h.ns, Name: componentdispatch.AgentKeyConfigMap}, cm))
	recorded, err := componentdispatch.FormatAgentKey(cm.Data)
	require.NoError(t, err)
	pub, err := componentdispatch.ParseAgentKey(recorded)
	require.NoError(t, err)

	stored := &v1alpha1.Component{}
	require.NoError(t, testClient.Get(ctx, client.ObjectKey{Namespace: h.ns, Name: "backend"}, stored))
	require.Equal(t, int64(1), stored.Status.ObservedRevision)
	require.NotNil(t, stored.Status.Health)
	require.NoError(t, componentdispatch.VerifyStatus(*pub, stored))
}
