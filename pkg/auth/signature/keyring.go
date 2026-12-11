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

// Package signature lets the controller tell an identity the Application mutating webhook
// stamped from one written by hand. The webhook signs the username and group it stamps, together
// with the Application's UID (or, at a create, the time) and a digest of its spec, with a
// private key that exists only in the memory of the vela-core process. The public half is
// published in a ConfigMap, so the signature still verifies after that process is gone, and
// nothing that can make a signature is ever stored.
package signature

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"maps"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pkg/errors"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/util/retry"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/manager"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/oam"
)

const (
	// KeysConfigMapName is the ConfigMap, in the namespace vela-core runs in, that holds the
	// public keys identity signatures are verified with.
	KeysConfigMapName = "vela-core-identity-keys"

	// RenewInterval is how often a process that signs renews its public key in the ConfigMap,
	// and how often a process that only verifies reads the keys again.
	RenewInterval = 5 * time.Minute

	// BindInterval is how often the leader looks whether a pass over the Applications is due,
	// and how often a process that signed at a create says so in the ConfigMap. A signature
	// made at a create names no UID; the leader's next pass binds it to the UID, so its
	// creation time stands in for the UID only until then.
	BindInterval = 30 * time.Second

	// SweepInterval is how often the leader passes over the Applications when nothing awaits
	// signing again: to count the identities that would not be acted as with
	// VerifyApplicationIdentity on, and to drop the keys nothing names any more.
	SweepInterval = 30 * time.Minute

	// HolderTimeout is how long after its last renewal a key is taken to have lost the process
	// that held it. What such a key signed is then signed again by the leader.
	HolderTimeout = 3 * RenewInterval

	// KeyRetention is how long a public key stays published after its process last renewed it,
	// when no Application is signed with it any more.
	KeyRetention = time.Hour

	// resignPageSize is how many Applications one request lists in a pass.
	resignPageSize = 500

	// payloadVersion changes when what is signed changes, so an older signature never verifies
	// against a newer payload by accident.
	payloadVersion = "kubevela-identity-v3"

	// digestVersion names the rules SpecDigest follows. A signature records the version it was
	// made with and is checked with that version's rules, so a release that changes the rules
	// (or the ApplicationSpec types in a way that changes the digest) adds a version and keeps
	// the older ones in digesters: signatures made by the release before still bind.
	digestVersion = "1"

	// CreationSkew is how far apart the time a signature made at a create says it was made and
	// the creation time the API server gives the Application may be, for the signature to be
	// taken as made for that Application. At admission a create has no UID yet; the creation
	// time stands in for it, and an Application of the same name created again later has
	// another one. The two times come from different clocks (the webhook pod's and the API
	// server's), so the skew must stay above their drift; a create signed by a pod whose clock
	// is further off is not acted as until it is written again.
	//
	// The leader binds such a signature to the UID within about two BindIntervals. What stays
	// open is a copy of the signature taken before that: pasted, past the webhook, on an
	// Application of the same namespace, name and spec created within CreationSkew of the
	// first create, it is taken as that Application's. Widening the skew widens that window.
	CreationSkew = 2 * time.Minute

	// unknownKeyRetry is how long a key that is not published is taken to stay that way before
	// the ConfigMap is read again for it.
	unknownKeyRetry = 30 * time.Second
	// unknownKeyLimit bounds how many unpublished key names are remembered.
	unknownKeyLimit = 1024
)

// publishedKey is one entry of the ConfigMap, under the key's name.
type publishedKey struct {
	PublicKey []byte    `json:"publicKey"`
	RenewTime time.Time `json:"renewTime"`
	// CreateSignedAt is when the key's process last signed at a create, as far as it has said:
	// a change tells the leader that an Application awaits a signature bound to its UID.
	CreateSignedAt time.Time `json:"createSignedAt,omitempty"`
}

// Keyring signs identities with the key of this process and verifies them against every key
// published.
type Keyring struct {
	client    client.Client
	namespace string
	now       func() time.Time

	// keyID and private are empty in a process that only verifies.
	keyID   string
	private ed25519.PrivateKey

	mu      sync.RWMutex
	public  map[string]ed25519.PublicKey
	renewed map[string]time.Time
	creates map[string]time.Time
	unknown map[string]time.Time

	// createSigned is when this process last signed at a create, in Unix nanoseconds, and
	// createPublished what the ConfigMap last got of it. renewedAt and loadedAt are when this
	// process last published its key and last loaded the keys, in Unix nanoseconds.
	createSigned, createPublished, renewedAt, loadedAt atomic.Int64

	// The state of the leader's passes, used by its one goroutine only: when the last pass
	// started, the keys Applications named after it, and the create signals it had seen.
	lastPass       time.Time
	lastNamed      map[string]bool
	seenCreates    map[string]time.Time
	lastUnverified int

	// ReportUnverified, when set, is given after each pass the number of Applications that
	// record an identity the controller would not act as with VerifyApplicationIdentity on.
	ReportUnverified func(count int)
}

// New returns a Keyring that reads and publishes keys in namespace through c, which must not
// depend on a cache that is not started. With signing it holds a new key pair; without, it only
// verifies. Publish must succeed before it is used.
func New(c client.Client, namespace string, signing bool) (*Keyring, error) {
	keyring := &Keyring{client: c, namespace: namespace, now: time.Now, public: map[string]ed25519.PublicKey{},
		renewed: map[string]time.Time{}, creates: map[string]time.Time{}, unknown: map[string]time.Time{}}
	if signing {
		public, private, err := ed25519.GenerateKey(nil)
		if err != nil {
			return nil, errors.Wrap(err, "failed to generate the identity signing key")
		}
		sum := sha256.Sum256(public)
		keyring.keyID, keyring.private = hex.EncodeToString(sum[:8]), private
	}
	return keyring, nil
}

// Publish writes this process's public key to the ConfigMap, creating it when absent, with the
// time as its renewal, and loads every key published. A process that only verifies writes
// nothing.
func (k *Keyring) Publish(ctx context.Context) error {
	if k.private == nil {
		return k.reload(ctx)
	}
	now, createSigned := k.now(), k.createSigned.Load()
	key := publishedKey{PublicKey: k.private.Public().(ed25519.PublicKey), RenewTime: now.UTC()}
	if createSigned != 0 {
		key.CreateSignedAt = time.Unix(0, createSigned).UTC()
	}
	err := k.updateKeys(ctx, func(keys map[string]string) error {
		entry, err := json.Marshal(key)
		if err != nil {
			return err
		}
		keys[k.keyID] = string(entry)
		return nil
	})
	if err == nil {
		k.renewedAt.Store(now.UnixNano())
		k.createPublished.Store(createSigned)
	}
	return err
}

// updateKeys applies change to the ConfigMap's data, creating the ConfigMap when absent and
// starting over when another process wrote it meanwhile, then loads the keys it holds. A change
// that leaves the data as it was writes nothing.
func (k *Keyring) updateKeys(ctx context.Context, change func(keys map[string]string) error) error {
	return retry.OnError(retry.DefaultBackoff, func(err error) bool {
		return apierrors.IsConflict(err) || apierrors.IsAlreadyExists(err)
	}, func() error {
		keys := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: k.namespace, Name: KeysConfigMapName}}
		err := k.client.Get(ctx, client.ObjectKeyFromObject(keys), keys)
		absent := apierrors.IsNotFound(err)
		if err != nil && !absent {
			return err
		}
		if keys.Data == nil {
			keys.Data = map[string]string{}
		}
		before := maps.Clone(keys.Data)
		if err := change(keys.Data); err != nil {
			return err
		}
		switch {
		case absent:
			err = k.client.Create(ctx, keys)
		case !maps.Equal(before, keys.Data):
			err = k.client.Update(ctx, keys)
		}
		if err != nil {
			return err
		}
		k.load(keys)
		return nil
	})
}

// reload loads the keys published. A ConfigMap that does not exist yet holds none.
func (k *Keyring) reload(ctx context.Context) error {
	keys := &corev1.ConfigMap{}
	if err := k.client.Get(ctx, client.ObjectKey{Namespace: k.namespace, Name: KeysConfigMapName}, keys); err != nil {
		if !apierrors.IsNotFound(err) {
			return err
		}
		keys = &corev1.ConfigMap{}
	}
	k.load(keys)
	return nil
}

func (k *Keyring) load(keys *corev1.ConfigMap) {
	public := make(map[string]ed25519.PublicKey, len(keys.Data))
	renewed := make(map[string]time.Time, len(keys.Data))
	creates := make(map[string]time.Time, len(keys.Data))
	for id, value := range keys.Data {
		if entry, ok := parsePublishedKey(value); ok {
			public[id], renewed[id] = entry.PublicKey, entry.RenewTime
			if !entry.CreateSignedAt.IsZero() {
				creates[id] = entry.CreateSignedAt
			}
		}
	}
	if k.private != nil {
		// This process's own key is never forgotten: what it signed must verify here even
		// while the ConfigMap is without the key, until the next renewal publishes it again.
		if _, published := public[k.keyID]; !published {
			klog.InfoS("This process's identity signing key is not published; it is published again at the next renewal",
				"configMap", klog.KRef(k.namespace, KeysConfigMapName), "key", k.keyID)
			public[k.keyID] = k.private.Public().(ed25519.PublicKey)
		}
	}
	k.loadedAt.Store(k.now().UnixNano())
	k.mu.Lock()
	defer k.mu.Unlock()
	k.public, k.renewed, k.creates = public, renewed, creates
	for id := range k.unknown {
		if _, ok := public[id]; ok {
			delete(k.unknown, id)
		}
	}
}

func parsePublishedKey(value string) (publishedKey, bool) {
	entry := publishedKey{}
	if err := json.Unmarshal([]byte(value), &entry); err != nil || len(entry.PublicKey) != ed25519.PublicKeySize {
		return publishedKey{}, false
	}
	return entry, true
}

// digesters are the spec digests a signature may name, by version. A signature that names a
// version not here (made by a later release, say) binds no spec in this one; it is left as it
// is, and verifies again under a release that knows its version.
var digesters = map[string]func(spec *v1beta1.ApplicationSpec) (string, error){
	digestVersion: SpecDigest,
}

// claims is what a signature says about the Application object it was made for besides its
// namespace, name and identity. They are carried in the annotation, so that the signature
// verifies on a copy of the metadata alone (a revision's copy of the Application, say); Bound
// tells whether they hold for the Application as it is stored.
type claims struct {
	// NamedBy is "name", or "generateName" for a signature made at the admission of a create
	// from a generateName, before the Application has a name.
	NamedBy string `json:"n"`
	// UID is the UID of the Application, or empty for a signature made at a create.
	UID string `json:"u,omitempty"`
	// SignedAt is when the signature was made, in Unix seconds.
	SignedAt int64 `json:"t"`
	// Spec is the digest of the spec the identity was stamped for, by the rules of Digest.
	Spec string `json:"s"`
	// Digest is the version of the rules Spec was taken by (digestVersion when it was made).
	Digest string `json:"d"`
}

// payload is what a signature covers: the Application the identity is for, the claims, and
// every annotation the identity is read from, the service account included, so that none can
// be added to a signed identity afterwards. It is JSON so that no value can be mistaken for the
// start of the next.
func payload(meta *metav1.ObjectMeta, c claims) []byte {
	annotations := meta.GetAnnotations()
	name := meta.GetName()
	if c.NamedBy == namedByGenerateName {
		name = meta.GetGenerateName()
	}
	bs, _ := json.Marshal([]string{payloadVersion, meta.GetNamespace(), c.NamedBy, name,
		c.UID, strconv.FormatInt(c.SignedAt, 10), c.Digest, c.Spec,
		annotations[oam.AnnotationApplicationUsername], annotations[oam.AnnotationApplicationGroup],
		annotations[oam.AnnotationApplicationServiceAccountName]})
	return bs
}

const (
	namedByName         = "name"
	namedByGenerateName = "generateName"
)

// Sign records, on meta, this process's signature over the identity meta carries, for the
// Application of UID uid with the spec spec. uid is empty at a create, which has none yet. A
// process that only verifies records nothing, and a spec that cannot be digested gets no
// signature.
func (k *Keyring) Sign(meta *metav1.ObjectMeta, spec *v1beta1.ApplicationSpec, uid types.UID) {
	if k.private == nil {
		return
	}
	digest, err := digesters[digestVersion](spec)
	if err != nil {
		klog.ErrorS(err, "Cannot sign the identity of an Application: its spec cannot be digested",
			"application", klog.KRef(meta.GetNamespace(), meta.GetName()))
		return
	}
	c := claims{NamedBy: namedByName, UID: string(uid), SignedAt: k.now().Unix(), Spec: digest, Digest: digestVersion}
	if meta.GetName() == "" {
		c.NamedBy = namedByGenerateName
	}
	if uid == "" {
		k.createSigned.Store(k.now().UnixNano())
	}
	encoded, _ := json.Marshal(c)
	signature := ed25519.Sign(k.private, payload(meta, c))
	metav1.SetMetaDataAnnotation(meta, oam.AnnotationApplicationIdentitySignature,
		k.keyID+"."+base64.RawURLEncoding.EncodeToString(encoded)+"."+base64.RawURLEncoding.EncodeToString(signature))
}

// signedWith divides the signature annotation into the name of the key, the claims and the
// signature. A signature of an older payload, which has no claims, is not one.
func signedWith(meta *metav1.ObjectMeta) (keyID string, c claims, signature []byte, ok bool) {
	parts := strings.Split(meta.GetAnnotations()[oam.AnnotationApplicationIdentitySignature], ".")
	if len(parts) != 3 || parts[0] == "" {
		return "", claims{}, nil, false
	}
	encoded, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil || json.Unmarshal(encoded, &c) != nil || (c.NamedBy != namedByName && c.NamedBy != namedByGenerateName) {
		return "", claims{}, nil, false
	}
	signature, err = base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return "", claims{}, nil, false
	}
	return parts[0], c, signature, true
}

// Verify reports whether the identity meta carries was signed, for an Application of this
// namespace and name, with a published key. It does not look at the spec or the UID: a copy of
// the metadata has neither. Bound does, and VerifyApplication does both. A key that is not
// known is looked for in the ConfigMap once before the signature is refused, since another
// replica may have published it after the last load.
func (k *Keyring) Verify(ctx context.Context, meta *metav1.ObjectMeta) bool {
	verified, _ := k.verify(ctx, meta)
	return verified
}

// VerifyApplication reports whether app's identity was signed with a published key for app as it
// is now: this object, not an earlier one of its name, with this spec.
func (k *Keyring) VerifyApplication(ctx context.Context, app *v1beta1.Application) bool {
	return k.Verify(ctx, &app.ObjectMeta) && Bound(app) == nil
}

// Bound reports why app's signature is not one made for app as it is now, or nil when it is:
// it must name app's UID, or, made at a create, a time within CreationSkew of app's creation,
// and the spec it was made for must be app's, digested by the rules of the version it names. It does not check the signature itself: Verify
// does. An Application not stored yet (no creation time) is taken to be the one a signature
// made at a create is for.
func Bound(app *v1beta1.Application) error {
	_, c, _, ok := signedWith(&app.ObjectMeta)
	if !ok {
		return errors.New("the Application carries no identity signature")
	}
	if err := boundToObject(&app.ObjectMeta, c); err != nil {
		return err
	}
	digester, known := digesters[c.Digest]
	if !known {
		return errors.Errorf("the identity was signed with spec digest version %q, which this release does not know", c.Digest)
	}
	digest, err := digester(&app.Spec)
	if err != nil {
		return err
	}
	if digest != c.Spec {
		return errors.New("the spec changed since the identity was signed, and the change did not pass the webhook")
	}
	return nil
}

// boundToObject is the part of Bound that the metadata tells: that c names the object of meta,
// by its UID or, for a signature made at a create, by its creation time.
func boundToObject(meta *metav1.ObjectMeta, c claims) error {
	switch {
	case c.UID != "":
		if types.UID(c.UID) != meta.UID {
			return errors.New("the identity was signed for another Application of this name, since deleted")
		}
	case !meta.CreationTimestamp.IsZero():
		if apart := meta.CreationTimestamp.Sub(time.Unix(c.SignedAt, 0)); apart > CreationSkew || apart < -CreationSkew {
			return errors.Errorf("the identity was signed at the creation of another Application of this name, since deleted "+
				"(signed %s apart from the creation time, more than %s)", apart.Abs(), CreationSkew)
		}
	}
	return nil
}

// verify is Verify, and also reports whether the signature names the Application by its
// generateName only, as one made at the admission of a create from a generateName does.
func (k *Keyring) verify(ctx context.Context, meta *metav1.ObjectMeta) (verified, provisional bool) {
	keyID, c, signature, ok := signedWith(meta)
	if !ok {
		return false, false
	}
	provisional = c.NamedBy == namedByGenerateName
	if provisional && meta.GetGenerateName() == "" {
		return false, false
	}
	public, ok := k.publicKey(keyID)
	if !ok && k.worthLookingFor(keyID) {
		if err := k.reload(ctx); err != nil {
			// Not remembered as unknown: the key may well be published, and the next
			// reconcile should look again rather than refuse the identity for a while.
			klog.ErrorS(err, "Failed to read the identity signing keys", "configMap", klog.KRef(k.namespace, KeysConfigMapName))
			return false, false
		}
		if public, ok = k.publicKey(keyID); !ok {
			k.rememberUnknown(keyID)
		}
	}
	if !ok || !ed25519.Verify(public, payload(meta, c), signature) {
		return false, false
	}
	return true, provisional
}

func (k *Keyring) publicKey(keyID string) (ed25519.PublicKey, bool) {
	k.mu.RLock()
	defer k.mu.RUnlock()
	public, ok := k.public[keyID]
	return public, ok
}

// worthLookingFor reports whether the ConfigMap is worth reading for a key that is not known:
// not when it was read for that key a moment ago. A name anyone can write must not make every
// reconcile read the ConfigMap again.
func (k *Keyring) worthLookingFor(keyID string) bool {
	k.mu.RLock()
	defer k.mu.RUnlock()
	last, ok := k.unknown[keyID]
	return !ok || k.now().Sub(last) >= unknownKeyRetry
}

func (k *Keyring) rememberUnknown(keyID string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if len(k.unknown) >= unknownKeyLimit {
		k.unknown = map[string]time.Time{}
	}
	k.unknown[keyID] = k.now()
}

// Resign passes over every Application, as metadata. It signs again, with this process's key,
// each one whose identity was signed by a key that has lost its process, or at its create (by
// its generateName, or with no UID), so that its signature names its UID; it counts the
// Applications that record an identity the controller would not act as with
// VerifyApplicationIdentity on (ReportUnverified); then it removes from the ConfigMap each key
// that no Application names and that no process has renewed within KeyRetention. Only the
// Applications to sign again are read in full. An identity without a signature that verifies,
// and is bound to the Application's UID (or creation) and spec, is left as it is: signing it
// would vouch for something the webhook never stamped. A key another replica still holds is left
// to sign for itself.
//
// Applications are read through the Keyring's own client and not a cache: with sharding a
// process caches only the Applications of its shard, and a key is needed for as long as any
// Application of any shard names it.
func (k *Keyring) Resign(ctx context.Context) error {
	if k.private == nil {
		return nil
	}
	started, seen := k.now(), k.createSignals()
	named := map[string]bool{}
	unverified := 0
	apps := &metav1.PartialObjectMetadataList{}
	apps.SetGroupVersionKind(v1beta1.SchemeGroupVersion.WithKind("ApplicationList"))
	for {
		if err := k.client.List(ctx, apps, client.Limit(resignPageSize), client.Continue(apps.GetContinue())); err != nil {
			return errors.Wrap(err, "failed to list Applications to sign again")
		}
		for i := range apps.Items {
			meta := &apps.Items[i].ObjectMeta
			keyID, trusted := k.pass(ctx, meta)
			if keyID != "" {
				named[keyID] = true
			}
			if !trusted && recordsIdentity(meta) {
				unverified++
			}
		}
		if apps.GetContinue() == "" {
			break
		}
	}
	k.report(unverified)
	k.lastPass, k.lastNamed, k.seenCreates = started, named, seen
	return k.updateKeys(ctx, func(keys map[string]string) error {
		for id, value := range keys {
			entry, ok := parsePublishedKey(value)
			if id == k.keyID || named[id] || (ok && k.now().Sub(entry.RenewTime) <= KeyRetention) {
				continue
			}
			delete(keys, id)
		}
		return nil
	})
}

// ResignIfDue runs Resign when a pass is due: when there has been none yet or none for
// SweepInterval, when a process has signed at a create since the last pass began, or when a key
// the last pass found named has lost its process since. Otherwise it reads only the ConfigMap.
func (k *Keyring) ResignIfDue(ctx context.Context) error {
	if k.private == nil {
		return nil
	}
	if err := k.reload(ctx); err != nil {
		return errors.Wrap(err, "failed to read the identity signing keys")
	}
	if !k.passDue() {
		return nil
	}
	return k.Resign(ctx)
}

func (k *Keyring) passDue() bool {
	if k.lastPass.IsZero() || k.now().Sub(k.lastPass) >= SweepInterval {
		return true
	}
	if !maps.Equal(k.createSignals(), k.seenCreates) {
		return true
	}
	for id := range k.lastNamed {
		if id != k.keyID && k.holderGone(id) {
			return true
		}
	}
	return false
}

// createSignals is, by key, when its process last said it signed at a create: this process's
// own as it knows it, the others' as published. Comparing them, not times, tells a new create
// whatever the clocks of the processes say.
func (k *Keyring) createSignals() map[string]time.Time {
	k.mu.RLock()
	signals := maps.Clone(k.creates)
	k.mu.RUnlock()
	if own := k.createSigned.Load(); own != 0 {
		signals[k.keyID] = time.Unix(0, own)
	}
	return signals
}

// report gives the number of Applications whose identity would not be acted as to
// ReportUnverified, and logs it when it changed.
func (k *Keyring) report(unverified int) {
	if k.ReportUnverified != nil {
		k.ReportUnverified(unverified)
	}
	klog.V(2).InfoS("Passed over the Applications' identity signatures", "unverified", unverified)
	if k.lastNamed == nil || unverified != k.lastUnverified {
		klog.InfoS("Applications that record an identity the controller would not act as with VerifyApplicationIdentity on",
			"count", unverified)
	}
	k.lastUnverified = unverified
}

// recordsIdentity reports whether meta records an identity to act as: a username, groups or a
// service account.
func recordsIdentity(meta *metav1.ObjectMeta) bool {
	annotations := meta.GetAnnotations()
	return annotations[oam.AnnotationApplicationUsername] != "" || annotations[oam.AnnotationApplicationGroup] != "" ||
		annotations[oam.AnnotationApplicationServiceAccountName] != ""
}

// pass looks at the metadata of one Application. It signs the Application again when its
// signature is for a key without a process or made at its create, reading it in full for that,
// and returns the key its signature names afterwards ("" for none) and whether its identity
// would be acted as with VerifyApplicationIdentity on. That is judged on the metadata (the
// signature verifies and names this object), and, for an Application read in full, on its spec
// too; the spec of the others is the controller's to check when it reconciles them.
func (k *Keyring) pass(ctx context.Context, meta *metav1.ObjectMeta) (string, bool) {
	keyID, c, _, ok := signedWith(meta)
	if !ok {
		return "", false
	}
	verified, provisional := k.verify(ctx, meta)
	if !verified || boundToObject(meta, c) != nil {
		return keyID, false
	}
	if !provisional && c.UID != "" && (keyID == k.keyID || !k.holderGone(keyID)) {
		return keyID, true
	}
	app := &v1beta1.Application{}
	if err := k.client.Get(ctx, client.ObjectKey{Namespace: meta.Namespace, Name: meta.Name}, app); err != nil {
		if !apierrors.IsNotFound(err) {
			klog.ErrorS(err, "Failed to read an Application to sign its identity again", "application", klog.KObj(meta))
		}
		return keyID, true
	}
	return k.resign(ctx, app)
}

// resign signs app's identity with this process's key when a key without a process signed it,
// or when the signature was made at its create, and returns the name of the key app's signature
// names afterwards, or "" for none, and whether the signature is bound to app. Only a signature
// that verifies and is bound to app as it is now is signed again, and the new one binds app's
// UID: signing again never makes a signature that would not verify into one that does.
func (k *Keyring) resign(ctx context.Context, app *v1beta1.Application) (string, bool) {
	keyID, c, _, ok := signedWith(&app.ObjectMeta)
	if !ok {
		return "", false
	}
	verified, provisional := k.verify(ctx, &app.ObjectMeta)
	if !verified {
		return keyID, false
	}
	if err := Bound(app); err != nil {
		klog.V(2).InfoS("Not signing again an identity whose signature is not for the Application as it is",
			"application", klog.KObj(app), "reason", err.Error())
		return keyID, false
	}
	if !provisional && c.UID != "" && (keyID == k.keyID || !k.holderGone(keyID)) {
		return keyID, true
	}
	// The lock on the resource version leaves alone an Application written since it was
	// read: its identity may have changed, and the next pass sees it again.
	patch := client.MergeFromWithOptions(app.DeepCopy(), client.MergeFromWithOptimisticLock{})
	k.Sign(&app.ObjectMeta, &app.Spec, app.UID)
	signed := app.Annotations[oam.AnnotationApplicationIdentitySignature]
	if err := k.client.Patch(ctx, app, patch); err != nil {
		if apierrors.IsConflict(err) || apierrors.IsNotFound(err) {
			klog.V(2).InfoS("An Application changed while its identity was being signed again; the next pass sees it",
				"application", klog.KObj(app), "reason", err.Error())
		} else {
			klog.ErrorS(err, "Failed to sign the identity of an Application again", "application", klog.KObj(app))
		}
		return keyID, true
	}
	// The webhook lets this process's writes through as they are. Were it not to know them for
	// vela-core's, it would put the old signature back, and the old key is then still needed.
	if app.Annotations[oam.AnnotationApplicationIdentitySignature] != signed {
		klog.InfoS("The signature this process wrote on an Application was not kept; the webhook does not take this process for vela-core",
			"application", klog.KObj(app))
		return keyID, true
	}
	klog.InfoS("Signed the identity of an Application again", "application", klog.KObj(app), "from", keyID, "to", k.keyID,
		"boundToUID", c.UID == "")
	return k.keyID, true
}

// holderGone reports whether the key is published and has not been renewed within
// HolderTimeout, so that no process is left to sign with it.
func (k *Keyring) holderGone(keyID string) bool {
	k.mu.RLock()
	defer k.mu.RUnlock()
	renewed, ok := k.renewed[keyID]
	return ok && k.now().Sub(renewed) > HolderTimeout
}

// periodic runs fn when the manager starts it and every BindInterval after.
type periodic struct {
	leaderOnly bool
	fn         func(ctx context.Context)
}

func (p periodic) Start(ctx context.Context) error {
	wait.UntilWithContext(ctx, p.fn, BindInterval)
	return nil
}

func (p periodic) NeedLeaderElection() bool { return p.leaderOnly }

// Renewer keeps this process's public key published, in every replica, renewing it every
// RenewInterval and sooner when it has signed at a create since it last said so, and picks up
// the keys other replicas publish and drop. A process that only verifies publishes nothing and
// only picks them up, every RenewInterval.
func (k *Keyring) Renewer() manager.Runnable {
	return periodic{fn: func(ctx context.Context) {
		if err := k.renewIfDue(ctx); err != nil {
			klog.ErrorS(err, "Failed to renew the identity signing key", "configMap", klog.KRef(k.namespace, KeysConfigMapName))
		}
	}}
}

func (k *Keyring) renewIfDue(ctx context.Context) error {
	since := func(at *atomic.Int64) time.Duration { return k.now().Sub(time.Unix(0, at.Load())) }
	if k.private == nil {
		if since(&k.loadedAt) < RenewInterval {
			return nil
		}
		return k.reload(ctx)
	}
	if since(&k.renewedAt) < RenewInterval && k.createSigned.Load() == k.createPublished.Load() {
		return nil
	}
	return k.Publish(ctx)
}

// Resigner runs the leader's passes (ResignIfDue): it signs again what keys without a process
// signed and what was signed at a create, counts the identities that would not be acted as,
// and removes the keys nothing needs any more.
func (k *Keyring) Resigner() manager.Runnable {
	return periodic{leaderOnly: true, fn: func(ctx context.Context) {
		if err := k.ResignIfDue(ctx); err != nil {
			klog.ErrorS(err, "Failed to sign Application identities again")
		}
	}}
}
