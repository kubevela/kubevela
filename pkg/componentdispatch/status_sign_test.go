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

package componentdispatch

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utiljson "k8s.io/apimachinery/pkg/util/json"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1alpha1"
)

func agentKeyPair(t *testing.T) (*AgentKey, AgentPublicKey) {
	t.Helper()
	scheme := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(scheme))
	cli := fake.NewClientBuilder().WithScheme(scheme).Build()
	key, err := EnsureAgentKey(context.Background(), cli, "vela-system")
	require.NoError(t, err)
	again, err := EnsureAgentKey(context.Background(), cli, "vela-system")
	require.NoError(t, err)
	require.Equal(t, key.ID, again.ID, "one key per vela-agent")

	cm := &corev1.ConfigMap{}
	require.NoError(t, cli.Get(context.Background(), ctrlclient.ObjectKey{Namespace: "vela-system", Name: AgentKeyConfigMap}, cm))
	recorded, err := FormatAgentKey(cm.Data)
	require.NoError(t, err)
	pub, err := ParseAgentKey(recorded)
	require.NoError(t, err)
	require.Equal(t, ed25519.PublicKey(key.Key.Public().(ed25519.PublicKey)), pub.Key)
	return key, *pub
}

func reported() *v1alpha1.Component {
	return &v1alpha1.Component{
		ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "shop", UID: "uid-1"},
		Status: v1alpha1.ComponentStatus{
			ObservedRevision: 3,
			Conditions:       []metav1.Condition{{Type: "Applied", Status: metav1.ConditionTrue, Reason: "Applied", LastTransitionTime: metav1.Now()}},
			Health:           &common.ApplicationComponentStatus{Name: "web", Healthy: true},
			Observed:         map[string]runtime.RawExtension{"output": {Raw: []byte(`{ "b": 1, "a": 12345678901234567890 }`)}},
		},
	}
}

func TestAStatusVelaAgentSignedVerifies(t *testing.T) {
	key, pub := agentKeyPair(t)
	comp := reported()
	require.NoError(t, SignStatus(key, comp))

	// Stored and read back: keys sorted, whitespace gone, as the API server returns it.
	raw, err := json.Marshal(comp)
	require.NoError(t, err)
	var stored map[string]interface{}
	require.NoError(t, utiljson.Unmarshal(raw, &stored))
	raw, err = json.Marshal(stored)
	require.NoError(t, err)
	read := &v1alpha1.Component{}
	require.NoError(t, json.Unmarshal(raw, read))
	require.NoError(t, VerifyStatus(pub, read))
}

func TestAStatusAnyoneElseWroteDoesNot(t *testing.T) {
	key, pub := agentKeyPair(t)
	other, _ := agentKeyPair(t)

	for name, forge := range map[string]func(*v1alpha1.Component){
		"unsigned":      func(c *v1alpha1.Component) { c.Status.Signature = nil },
		"changed after": func(c *v1alpha1.Component) { c.Status.Health.Healthy = false },
		"an observed value": func(c *v1alpha1.Component) {
			c.Status.Observed["output"] = runtime.RawExtension{Raw: []byte(`{"a":1}`)}
		},
		"another Component": func(c *v1alpha1.Component) { c.UID = "uid-2" },
		"another key": func(c *v1alpha1.Component) {
			require.NoError(t, SignStatus(other, c))
			c.Status.Signature.KeyID = key.ID
		},
	} {
		t.Run(name, func(t *testing.T) {
			comp := reported()
			require.NoError(t, SignStatus(key, comp))
			forge(comp)
			require.Error(t, VerifyStatus(pub, comp))
		})
	}
}
