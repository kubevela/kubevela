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
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	// TrustRootSecret holds the hub's trust-root key, which signs every trust list and nothing
	// else, in the hub's system namespace.
	TrustRootSecret = "vela-component-trust-root"
	// TrustRootConfigMap holds a trust root's public key. The hub publishes its own there; on a
	// cluster joined --dispatch-only, the join pins the hub's there, and vela-agent then trusts
	// only the trust lists it signed.
	TrustRootConfigMap = "vela-component-trust-root"
	// AcceptedTrustSecret is the last trust list vela-agent verified against its pinned root,
	// which it trusts in place of the trust Secret.
	AcceptedTrustSecret = "vela-component-trust-accepted"

	// TrustListPrefix starts the trust Secret's entries that are not keys.
	TrustListPrefix = "trust."
	trustVersionKey = TrustListPrefix + "version"
	trustRootKey    = TrustListPrefix + "root"
	trustSigKey     = TrustListPrefix + "signature"
	trustDigestKey  = TrustListPrefix + "digest"
	rootSeedKey     = "root.seed"
	rootIDKey       = "root.id"
	rootPublicKey   = "root.pub"
	trustListDomain = "vela-component-trust/v1\n"
)

// TrustRoot is the hub's trust-root key.
type TrustRoot struct {
	ID  string
	Key ed25519.PrivateKey
}

// PinnedRoot is a trust root's public key, as a cluster pins it.
type PinnedRoot struct {
	ID  string
	Key ed25519.PublicKey
}

// EnsureTrustRoot loads the hub's trust root, generating it if there is none, and publishes its
// public key in TrustRootConfigMap.
func EnsureTrustRoot(ctx context.Context, cli client.Client, namespace string) (*TrustRoot, error) {
	secret := &corev1.Secret{}
	err := cli.Get(ctx, client.ObjectKey{Namespace: namespace, Name: TrustRootSecret}, secret)
	if kerrors.IsNotFound(err) {
		_, priv, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			return nil, err
		}
		suffix := make([]byte, 3)
		if _, err := rand.Read(suffix); err != nil {
			return nil, err
		}
		secret = &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: TrustRootSecret},
			Data: map[string][]byte{rootSeedKey: priv.Seed(), rootIDKey: []byte("root-" + hex.EncodeToString(suffix))}}
		if err := cli.Create(ctx, secret); err != nil {
			if !kerrors.IsAlreadyExists(err) {
				return nil, fmt.Errorf("creating %s/%s: %w", namespace, TrustRootSecret, err)
			}
			return EnsureTrustRoot(ctx, cli, namespace)
		}
	} else if err != nil {
		return nil, fmt.Errorf("reading %s/%s: %w", namespace, TrustRootSecret, err)
	}
	seed := secret.Data[rootSeedKey]
	if len(seed) != ed25519.SeedSize {
		return nil, fmt.Errorf("%s/%s holds no trust-root key", namespace, TrustRootSecret)
	}
	root := &TrustRoot{ID: string(secret.Data[rootIDKey]), Key: ed25519.NewKeyFromSeed(seed)}
	return root, PinRoot(ctx, cli, namespace, root.Public())
}

// Public is the root's public key.
func (r *TrustRoot) Public() PinnedRoot {
	return PinnedRoot{ID: r.ID, Key: r.Key.Public().(ed25519.PublicKey)}
}

// PinRoot writes root to TrustRootConfigMap on the cluster cli writes to.
func PinRoot(ctx context.Context, cli client.Client, namespace string, root PinnedRoot) error {
	want := map[string]string{rootIDKey: root.ID, rootPublicKey: base64.StdEncoding.EncodeToString(root.Key)}
	cm := &corev1.ConfigMap{}
	err := cli.Get(ctx, client.ObjectKey{Namespace: namespace, Name: TrustRootConfigMap}, cm)
	if kerrors.IsNotFound(err) {
		return cli.Create(ctx, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: TrustRootConfigMap}, Data: want})
	}
	if err != nil {
		return err
	}
	if cm.Data[rootIDKey] == want[rootIDKey] && cm.Data[rootPublicKey] == want[rootPublicKey] {
		return nil
	}
	cm.Data = want
	return cli.Update(ctx, cm)
}

// ReadPinnedRoot reads the root pinned on the cluster r reads, nil if none is.
func ReadPinnedRoot(ctx context.Context, r client.Reader, namespace string) (*PinnedRoot, error) {
	cm := &corev1.ConfigMap{}
	err := r.Get(ctx, client.ObjectKey{Namespace: namespace, Name: TrustRootConfigMap}, cm)
	if kerrors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	key, err := base64.StdEncoding.DecodeString(cm.Data[rootPublicKey])
	if err != nil || len(key) != ed25519.PublicKeySize {
		return nil, fmt.Errorf("%s/%s holds no Ed25519 public key", namespace, TrustRootConfigMap)
	}
	return &PinnedRoot{ID: cm.Data[rootIDKey], Key: key}, nil
}

// SignTrustList returns keys (TrustSecretData) as a trust list signed by the root. Its version
// goes up by one whenever the keys change, and is kept in the root's Secret, so vela-agent can
// refuse an older list played back to it.
func SignTrustList(ctx context.Context, cli client.Client, namespace string, root *TrustRoot, keys map[string][]byte) (map[string][]byte, error) {
	digest := trustDigest(keys)
	var version int64
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		secret := &corev1.Secret{}
		if err := cli.Get(ctx, client.ObjectKey{Namespace: namespace, Name: TrustRootSecret}, secret); err != nil {
			return err
		}
		version, _ = strconv.ParseInt(string(secret.Data[trustVersionKey]), 10, 64)
		if string(secret.Data[trustDigestKey]) == digest {
			return nil
		}
		version++
		secret.Data[trustVersionKey] = []byte(strconv.FormatInt(version, 10))
		secret.Data[trustDigestKey] = []byte(digest)
		return cli.Update(ctx, secret)
	})
	if err != nil {
		return nil, fmt.Errorf("versioning the trust list: %w", err)
	}
	out := make(map[string][]byte, len(keys)+3)
	for k, v := range keys {
		out[k] = v
	}
	out[trustVersionKey] = []byte(strconv.FormatInt(version, 10))
	out[trustRootKey] = []byte(root.ID)
	out[trustSigKey] = ed25519.Sign(root.Key, trustListMessage(version, keys))
	return out, nil
}

// VerifyTrustList checks that root signed list, and returns its version.
func VerifyTrustList(root PinnedRoot, list map[string][]byte) (int64, error) {
	sig, ok := list[trustSigKey]
	if !ok {
		return 0, errors.New("the trust list is not signed")
	}
	if id := string(list[trustRootKey]); id != root.ID {
		return 0, fmt.Errorf("the trust list is signed by root %q, not the pinned %q", id, root.ID)
	}
	version, err := strconv.ParseInt(string(list[trustVersionKey]), 10, 64)
	if err != nil {
		return 0, errors.New("the trust list has no version")
	}
	if !ed25519.Verify(root.Key, trustListMessage(version, TrustListKeys(list)), sig) {
		return 0, errors.New("the trust list's signature does not verify against the pinned root")
	}
	return version, nil
}

// TrustListKeys is list without its version and signature.
func TrustListKeys(list map[string][]byte) map[string][]byte {
	out := make(map[string][]byte, len(list))
	for k, v := range list {
		if !strings.HasPrefix(k, TrustListPrefix) {
			out[k] = v
		}
	}
	return out
}

func trustListMessage(version int64, keys map[string][]byte) []byte {
	var b bytes.Buffer
	b.WriteString(trustListDomain)
	b.WriteString(strconv.FormatInt(version, 10))
	b.WriteByte('\n')
	ids := make([]string, 0, len(keys))
	for k := range keys {
		ids = append(ids, k)
	}
	sort.Strings(ids)
	for _, k := range ids {
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(base64.StdEncoding.EncodeToString(keys[k]))
		b.WriteByte('\n')
	}
	return b.Bytes()
}

func trustDigest(keys map[string][]byte) string {
	sum := sha256.Sum256(trustListMessage(0, keys))
	return hex.EncodeToString(sum[:])
}
