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
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"

	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	utiljson "k8s.io/apimachinery/pkg/util/json"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1alpha1"
)

const (
	// AgentKeySecret holds vela-agent's status key, in its system namespace.
	AgentKeySecret = "vela-agent-status-key"
	// AgentKeyConfigMap publishes the public half, which a --dispatch-only join records on the hub.
	AgentKeyConfigMap = "vela-agent-status-key"

	agentSeedKey     = "key.seed"
	agentIDKey       = "key.id"
	agentPublicKey   = "key.pub"
	statusSignDomain = "vela-component-status/v1\n"
)

// AgentKey is vela-agent's status key.
type AgentKey struct {
	ID  string
	Key ed25519.PrivateKey
}

// AgentPublicKey is the public half of a vela-agent's status key.
type AgentPublicKey struct {
	ID  string
	Key ed25519.PublicKey
}

// EnsureAgentKey loads vela-agent's status key, generating it if there is none, and publishes its
// public half in AgentKeyConfigMap.
func EnsureAgentKey(ctx context.Context, cli client.Client, namespace string) (*AgentKey, error) {
	secret := &corev1.Secret{}
	err := cli.Get(ctx, client.ObjectKey{Namespace: namespace, Name: AgentKeySecret}, secret)
	if kerrors.IsNotFound(err) {
		_, priv, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			return nil, err
		}
		suffix := make([]byte, 3)
		if _, err := rand.Read(suffix); err != nil {
			return nil, err
		}
		secret = &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: AgentKeySecret},
			Data: map[string][]byte{agentSeedKey: priv.Seed(), agentIDKey: []byte("agent-" + hex.EncodeToString(suffix))}}
		if err := cli.Create(ctx, secret); err != nil {
			if !kerrors.IsAlreadyExists(err) {
				return nil, fmt.Errorf("creating %s/%s: %w", namespace, AgentKeySecret, err)
			}
			return EnsureAgentKey(ctx, cli, namespace)
		}
	} else if err != nil {
		return nil, fmt.Errorf("reading %s/%s: %w", namespace, AgentKeySecret, err)
	}
	seed := secret.Data[agentSeedKey]
	if len(seed) != ed25519.SeedSize {
		return nil, fmt.Errorf("%s/%s holds no status key", namespace, AgentKeySecret)
	}
	key := &AgentKey{ID: string(secret.Data[agentIDKey]), Key: ed25519.NewKeyFromSeed(seed)}
	want := map[string]string{agentIDKey: key.ID, agentPublicKey: base64.StdEncoding.EncodeToString(key.Key.Public().(ed25519.PublicKey))}
	cm := &corev1.ConfigMap{}
	err = cli.Get(ctx, client.ObjectKey{Namespace: namespace, Name: AgentKeyConfigMap}, cm)
	switch {
	case kerrors.IsNotFound(err):
		err = cli.Create(ctx, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: AgentKeyConfigMap}, Data: want})
	case err == nil && (cm.Data[agentIDKey] != want[agentIDKey] || cm.Data[agentPublicKey] != want[agentPublicKey]):
		cm.Data = want
		err = cli.Update(ctx, cm)
	}
	if err != nil && !kerrors.IsAlreadyExists(err) {
		return nil, fmt.Errorf("publishing vela-agent's status key: %w", err)
	}
	return key, nil
}

// LazyAgentKey loads the status key on first use.
type LazyAgentKey struct {
	Client    client.Client
	Namespace string

	mu  sync.Mutex
	key *AgentKey
}

// Get returns the status key.
func (l *LazyAgentKey) Get(ctx context.Context) (*AgentKey, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.key != nil {
		return l.key, nil
	}
	key, err := EnsureAgentKey(ctx, l.Client, l.Namespace)
	if err != nil {
		return nil, err
	}
	l.key = key
	return key, nil
}

// FormatAgentKey is the public key as the hub records it: <ID>:<base64 key>.
func FormatAgentKey(data map[string]string) (string, error) {
	pub, err := ParseAgentKey(data[agentIDKey] + ":" + data[agentPublicKey])
	if err != nil {
		return "", err
	}
	return pub.ID + ":" + base64.StdEncoding.EncodeToString(pub.Key), nil
}

// ParseAgentKey reads a public key FormatAgentKey wrote.
func ParseAgentKey(s string) (*AgentPublicKey, error) {
	id, b64, ok := strings.Cut(s, ":")
	if !ok || id == "" {
		return nil, errors.New("vela-agent's status key has no ID")
	}
	key, err := base64.StdEncoding.DecodeString(b64)
	if err != nil || len(key) != ed25519.PublicKeySize {
		return nil, errors.New("vela-agent's status key is not an Ed25519 public key")
	}
	return &AgentPublicKey{ID: id, Key: key}, nil
}

// SignStatus sets comp's status signature.
func SignStatus(key *AgentKey, comp *v1alpha1.Component) error {
	msg, err := statusMessage(comp)
	if err != nil {
		return err
	}
	comp.Status.Signature = &v1alpha1.ComponentSignature{KeyID: key.ID, Value: base64.StdEncoding.EncodeToString(ed25519.Sign(key.Key, msg))}
	return nil
}

// VerifyStatus checks that the vela-agent holding key signed comp's status.
func VerifyStatus(key AgentPublicKey, comp *v1alpha1.Component) error {
	sig := comp.Status.Signature
	if sig == nil {
		return errors.New("the status is not signed")
	}
	if sig.KeyID != key.ID {
		return fmt.Errorf("the status is signed with key %q, not the cluster's %q", sig.KeyID, key.ID)
	}
	raw, err := base64.StdEncoding.DecodeString(sig.Value)
	if err != nil {
		return errors.New("the status signature is not base64")
	}
	msg, err := statusMessage(comp)
	if err != nil {
		return err
	}
	if !ed25519.Verify(key.Key, msg, raw) {
		return errors.New("the status signature does not verify")
	}
	return nil
}

// statusMessage is what a status signature covers: the Component's UID and its status without
// the signature, as canonical JSON with numbers read the way the API server stores them (int64
// where they fit, float64 otherwise), so it survives the API server's round trip.
func statusMessage(comp *v1alpha1.Component) ([]byte, error) {
	status := comp.Status.DeepCopy()
	status.Signature = nil
	raw, err := json.Marshal(status)
	if err != nil {
		return nil, err
	}
	var v interface{}
	if err := utiljson.Unmarshal(raw, &v); err != nil {
		return nil, err
	}
	canonical, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return append([]byte(statusSignDomain+string(comp.UID)+"\n"), canonical...), nil
}
