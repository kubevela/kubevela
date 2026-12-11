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

package spokecluster

import (
	"context"
	"sync"
	"time"

	pkgcache "github.com/kubevela/pkg/cache"
	apitypes "k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/multicluster"
	"github.com/oam-dev/kubevela/pkg/spokecluster/credential"
)

// DefaultCredentialCacheTTL caps how long any entry may be served, whatever refresh
// deadline the credential reports. NextRefresh already bounds every entry, so this only
// matters for a credential with a distant expiry, such as a client certificate valid for
// a year: it bounds how long a missed source-Secret event could leave a rotated kubeconfig
// unread. It is the default for --credential-cache-ttl.
//
// 15 minutes is a judgement, not a protocol limit: re-reading and parsing one Secret per
// spoke that often costs next to nothing.
const DefaultCredentialCacheTTL = 15 * time.Minute

// credentialCacheEntry is one spoke's last materialized credential, plus everything
// needed to decide whether it still describes that spoke.
type credentialCacheEntry struct {
	m *credential.Materialized
	// generation and uid together answer "same object, unchanged". Generation alone is
	// not enough: deleting and recreating under one name resets it to 1, which is what a
	// first-generation entry already holds.
	generation int64
	uid        apitypes.UID
	// deadline is the earlier of the credential's own NextRefresh and the TTL clamp.
	deadline time.Time
}

// credentialCache holds materialized credentials between reconciles so a pass whose
// credential is still well short of its refresh deadline can skip Materialize entirely.
// Only kubeconfig credentials are held here: a provider spoke's credential is resolved
// and cached by cluster-gateway and never reaches this process.
//
// Storage is delegated to the shared in-memory store, which also sweeps expired entries.
// The freshness decision is not delegated: the store evaluates expiry against its own
// time.Now(), which no test can control, and it treats a non-positive duration as "never
// expires", the inverse of the rule that a zero NextRefresh must never be cached. Owning
// the comparison here keeps both properties testable and explicit.
//
// A nil *credentialCache is a working cache with caching switched off: every method is
// nil-safe and Get always misses. That is what lets a Reconciler built directly, as the
// unit tests do, behave exactly as it did before this type existed.
type credentialCache struct {
	store pkgcache.Cache[apitypes.NamespacedName]
	// ttl caps how long an entry may be served regardless of the deadline its provider
	// reported. Operator-tunable through --credential-cache-ttl.
	ttl time.Duration
	// now is the clock seam. Refresh math is the whole point of this type, so it has to
	// be assertable without sleeping.
	now func() time.Time

	// mu guards epochs. epochs counts the invalidations of each spoke. A reconcile reads
	// the count before Materialize and stores its result only if the count is unchanged,
	// so a source-Secret event that lands while Materialize runs cannot be undone by that
	// reconcile caching the credential it read before the change. One counter per spoke
	// name ever seen is kept; it is never removed, because a removed counter would read
	// as zero and let a racing store through.
	mu     sync.Mutex
	epochs map[apitypes.NamespacedName]uint64
}

// newCredentialCache builds a cache whose sweeper goroutine lives as long as ctx, and
// whose entries are never served for longer than ttl.
//
// A ttl of zero or less returns nil, which is a working cache with caching switched off.
// That is the operator escape hatch behind --credential-cache-ttl=0: it restores the
// pre-cache behaviour of re-deriving a credential on every pass, without a rebuild.
func newCredentialCache(ctx context.Context, ttl time.Duration) *credentialCache {
	if ttl <= 0 {
		return nil
	}
	return &credentialCache{
		store:  pkgcache.NewMemoryCacheStore[apitypes.NamespacedName](ctx),
		ttl:    ttl,
		now:    time.Now,
		epochs: map[apitypes.NamespacedName]uint64{},
	}
}

// Epoch returns the number of times key was invalidated. Read it before Materialize and
// pass it to PutIfCurrent.
func (c *credentialCache) Epoch(key apitypes.NamespacedName) uint64 {
	if c == nil {
		return 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.epochs[key]
}

// Get returns the cached credential for sc when it is still safe to reuse.
//
// margin is how much remaining validity the caller needs: an entry is treated as stale
// that far ahead of its deadline, so whatever comes back outlives the next scheduled
// reconcile rather than merely outliving this instant. See the call site in
// reconcileConnect, which passes one probe interval.
func (c *credentialCache) Get(sc *v1beta1.SpokeCluster, margin time.Duration) (*credential.Materialized, bool) {
	if c == nil {
		return nil, false
	}
	value, found := c.store.Get(client.ObjectKeyFromObject(sc))
	if !found {
		return nil, false
	}
	entry, ok := value.(credentialCacheEntry)
	switch {
	case !ok:
		// Nothing else writes this store, so a foreign type means a bug rather than a
		// condition to recover from. Treat it as a miss: re-materializing is always safe.
		return nil, false
	case entry.uid != sc.UID:
		// Same name, different object: deleted and recreated.
		return nil, false
	case entry.generation != sc.Generation:
		// The spec moved, so this credential is not the one now declared.
		return nil, false
	case !c.now().Add(margin).Before(entry.deadline):
		return nil, false
	}
	return entry.m.DeepCopy(), true
}

// Put stores a credential, or declines to.
//
// A zero NextRefresh means "do not cache", never "cache forever". It marks a credential
// with no expiry the controller can plan around, so there is no deadline to cache against.
//
// An unwatched source Secret is the second refusal, and it is the one that is easy to get
// wrong. See sourceSecretIsWatched.
func (c *credentialCache) Put(sc *v1beta1.SpokeCluster, m *credential.Materialized) {
	c.PutIfCurrent(sc, m, c.Epoch(client.ObjectKeyFromObject(sc)))
}

// PutIfCurrent is Put, except that it stores nothing when the spoke was invalidated after
// epoch was read: the credential may then come from a source Secret that has changed since.
func (c *credentialCache) PutIfCurrent(sc *v1beta1.SpokeCluster, m *credential.Materialized, epoch uint64) {
	if c == nil || m == nil || m.NextRefresh.IsZero() {
		return
	}
	if !sourceSecretIsWatched(sc) {
		return
	}
	now := c.now()
	deadline := m.NextRefresh
	if clamp := now.Add(c.ttl); deadline.After(clamp) {
		deadline = clamp
	}
	if !deadline.After(now) {
		// Already past due. Storing it would only guarantee a miss.
		return
	}
	key := client.ObjectKeyFromObject(sc)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.epochs[key] != epoch {
		return
	}
	c.store.Put(key, credentialCacheEntry{
		m:          m.DeepCopy(),
		generation: sc.Generation,
		uid:        sc.UID,
		deadline:   deadline,
	}, deadline.Sub(now))
}

// sourceSecretIsWatched reports whether a change to this spoke's credential source
// would reach the controller as an event, which is the precondition for caching it.
//
// Only the gateway namespace is cached by the manager (RBAC-01), so mapKubeconfigSecret
// only ever fires for Secrets there. A kubeconfig Secret in a tenant namespace is read
// through the uncached API reader and generates no events at all.
//
// Comparing against multicluster.ClusterGatewaySecretNamespace is exactly right rather
// than approximately right: cmd/cluster-core/app/server.go assigns that variable from the
// resolved namespace before it scopes the Secret informer to the same value, so the two
// cannot drift.
//
// That mattered once JWT bearer tokens started carrying an exp claim: the resulting
// non-zero NextRefresh made those credentials cacheable, so rotating a tenant-namespace
// Secret went unnoticed for up to the full TTL, with nothing in status or logs to say the
// controller was still serving the pre-rotate material. Re-reading and parsing a hub
// Secret is cheap, so declining to cache it costs almost nothing and removes the stale
// window.
//
// A spoke with no source Secret reports true. That is a provider spoke, which never puts
// anything in this cache, so the answer is only ever acted on for kubeconfig spokes.
func sourceSecretIsWatched(sc *v1beta1.SpokeCluster) bool {
	namespace, _, ok := kubeconfigSecretRef(sc)
	if !ok {
		// No source Secret, so there is nothing that can change without an event.
		return true
	}
	return namespace == multicluster.ClusterGatewaySecretNamespace
}

// Invalidate drops a spoke's entry and moves its epoch, so a Materialize already in
// flight cannot store its result. It is idempotent, so any path may call it
// unconditionally.
func (c *credentialCache) Invalidate(key apitypes.NamespacedName) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.epochs[key]++
	c.store.Delete(key)
}
