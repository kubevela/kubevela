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

package application

import (
	"context"
	"fmt"
	"hash/fnv"
	"strconv"
	"sync"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/client"

	configv1alpha1 "github.com/oam-dev/kubevela/apis/config.oam.dev/v1alpha1"
	"github.com/oam-dev/kubevela/pkg/sources"
)

// Every distinct source cache identity is persisted as a Secret and a Config in the system
// namespace, outside the tenant's own namespace quota, and the tenant chooses both how many
// identities there are (each distinct URL or ConfigMap name is one) and how large each value is.
// These bound what one namespace's Applications persist. A value past a limit is
// not persisted: the render that resolved it still uses it, the in-memory layer holds it for
// its window if it fits there, and a render after that fetches it again.
const (
	// maxPersistedSourceEntryBytes caps one persisted value, as JSON: what one Secret can hold
	// (the API server refuses a Secret whose data passes 1 MiB), less 64 KiB for the entry's
	// other keys. It is a per-object limit, not what protects etcd: the per-namespace byte
	// quota below is. A value up to this 960 KiB is persisted, so it is not fetched again on
	// every render once the in-memory window has passed (or at all, for a value too large for
	// the in-memory cache), and use-stale has the stored value to serve while the source is
	// down. A larger value, including one between 960 KiB and the 1 MiB HTTP response limit, is
	// not persisted: it is refused here, as a limit, rather than by the API server, as a fault,
	// and is held in memory only, if it fits there.
	maxPersistedSourceEntryBytes = 1<<20 - 64<<10
	// maxPersistedSourceEntriesPerNamespace caps the entries one namespace's Applications have
	// persisted at once. An Application reads at most 32 bindings, so this is 16 Applications'
	// worth of distinct identities each, more than a namespace keeps live within the GC window.
	maxPersistedSourceEntriesPerNamespace = 512
	// maxPersistedSourceBytesPerNamespace caps the bytes of those entries' values: 32 MiB, so
	// a namespace cannot fill etcd with the entries its count allows at the per-entry cap
	// (about 34 entries at the cap fill it).
	maxPersistedSourceBytesPerNamespace = 32 << 20
)

const (
	// labelSourceCacheConsumerNamespace records the namespace of the Application that last
	// wrote a cache entry, which the entry counts against.
	labelSourceCacheConsumerNamespace = "sourcecache.oam.dev/consumer-namespace"
	// annotationSourceCacheBytes records the size of an entry's value, as JSON.
	annotationSourceCacheBytes = "sourcecache.oam.dev/bytes"
)

// sourceCacheQuota is what one namespace may persist.
type sourceCacheQuota struct {
	Entries int
	Bytes   int64
}

// persistedSourceCacheQuota is the per-namespace quota, a variable so tests can lower it.
var persistedSourceCacheQuota = sourceCacheQuota{
	Entries: maxPersistedSourceEntriesPerNamespace,
	Bytes:   maxPersistedSourceBytesPerNamespace,
}

// errSourceCacheQuota marks a write refused by a source cache limit. The resolver carries on
// with the value it resolved, and the in-memory layer still holds it.
var errSourceCacheQuota = sources.ErrSourceCacheNotPersisted

// forConsumer sets the namespace whose quota this store's writes count against: the namespace
// of the Application being rendered.
func (s *configAPISourceCacheStore) forConsumer(namespace string) *configAPISourceCacheStore {
	s.consumerNamespace = namespace
	return s
}

// recentWriteWindow is how long, from when its write completes, this controller counts an entry
// it wrote even though its client's cache does not list it yet. A write still in flight counts
// however long it takes. The cache usually catches up within a second; two
// minutes covers a slow watch, and an entry the GC removed meanwhile only makes the count
// conservative (a write refused that would have fitted), never lets one past the quota.
const recentWriteWindow = 2 * time.Minute

// sourceCacheLedger serializes the quota check for each consumer namespace and remembers the
// entries this process wrote, or is writing, recently. The client lists entries from an
// informer cache that lags the writes this controller just made, and concurrent renders in a
// namespace would otherwise each pass the check before any of their writes were counted. A
// write reserves its entry here under the namespace's lock and makes its API calls after
// releasing it, so writes in one namespace do not wait for each other's round trips.
//
// It holds nothing per namespace that outlives the namespace's writes: the locks are a fixed
// stripe, and the reservations of a namespace that stops writing are swept once they age out.
type sourceCacheLedger struct {
	mu        sync.Mutex
	locks     [sourceCacheLedgerStripes]sync.Mutex
	recent    map[string]map[string]recentWrite
	seq       uint64
	lastSweep time.Time
	// now is the clock, replaced in tests.
	now func() time.Time
}

// sourceCacheLedgerStripes is how many locks the namespaces share. Two namespaces on one
// stripe only wait for each other's List from the client's cache, not for their API writes.
const sourceCacheLedgerStripes = 64

type recentWrite struct {
	size int64
	// at is when the write completed; it ages out recentWriteWindow after that.
	at time.Time
	// pending is set while the write is in flight. A pending reservation never ages out:
	// however long its API calls take, it counts until it commits or rolls back.
	pending bool
	// seq identifies the reservation, so a write commits or takes back only its own.
	seq uint64
}

func newSourceCacheLedger() *sourceCacheLedger {
	return &sourceCacheLedger{recent: map[string]map[string]recentWrite{}, now: time.Now}
}

var persistedSourceCacheLedger = newSourceCacheLedger()

func (l *sourceCacheLedger) lock(namespace string) func() {
	h := fnv.New32a()
	_, _ = h.Write([]byte(namespace))
	m := &l.locks[h.Sum32()%sourceCacheLedgerStripes]
	m.Lock()
	return m.Unlock
}

// expired reports whether a reservation no longer counts: its write completed more than
// recentWriteWindow ago, by when the client's cache lists the entry.
func (w recentWrite) expired(now time.Time) bool {
	return !w.pending && now.Sub(w.at) > recentWriteWindow
}

// recentWrites returns this namespace's entries being written, or written within
// recentWriteWindow, dropping older ones.
func (l *sourceCacheLedger) recentWrites(namespace string) map[string]int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	out := map[string]int64{}
	for key, w := range l.recent[namespace] {
		if w.expired(now) {
			delete(l.recent[namespace], key)
			continue
		}
		out[key] = w.size
	}
	if len(l.recent[namespace]) == 0 {
		delete(l.recent, namespace)
	}
	return out
}

// sweep drops the expired reservations of every namespace, and the namespaces left with none,
// at most once per recentWriteWindow. l.mu must be held.
func (l *sourceCacheLedger) sweep(now time.Time) {
	if now.Sub(l.lastSweep) < recentWriteWindow {
		return
	}
	l.lastSweep = now
	for ns, writes := range l.recent {
		for key, w := range writes {
			if w.expired(now) {
				delete(writes, key)
			}
		}
		if len(writes) == 0 {
			delete(l.recent, ns)
		}
	}
}

// reserve records a write of key that is about to be made and returns the function the write
// must call exactly once when it is done, with whether the entry may have been persisted.
//
// True keeps the reservation, and it then ages out recentWriteWindow after this call, by when
// the client's cache lists the entry. False takes it back: it restores what the ledger held for
// key before, unless a later write of key has reserved it since. Taking one back can at worst
// leave an earlier failed reservation in place until it ages out, which counts too much, never
// too little.
func (l *sourceCacheLedger) reserve(namespace, key string, size int64) (commit func(persisted bool)) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.sweep(l.now())
	if l.recent[namespace] == nil {
		l.recent[namespace] = map[string]recentWrite{}
	}
	prev, hadPrev := l.recent[namespace][key]
	l.seq++
	seq := l.seq
	l.recent[namespace][key] = recentWrite{size: size, pending: true, seq: seq}
	return func(persisted bool) {
		l.mu.Lock()
		defer l.mu.Unlock()
		cur, ok := l.recent[namespace][key]
		if !ok || cur.seq != seq {
			return
		}
		switch {
		case persisted:
			cur.pending, cur.at = false, l.now()
			l.recent[namespace][key] = cur
		case hadPrev:
			l.recent[namespace][key] = prev
		default:
			delete(l.recent[namespace], key)
			if len(l.recent[namespace]) == 0 {
				delete(l.recent, namespace)
			}
		}
	}
}

// checkSourceCacheQuota refuses a write of size bytes to cacheKey that would take the
// consumer's namespace past its quota. An entry's existing value, if this namespace wrote it,
// is replaced rather than added to; an entry another namespace wrote moves to this one.
//
// On success the entry is reserved in the ledger, and the namespace's lock already released; the
// caller must call the returned commit exactly once, with whether the entry may have been
// persisted, and a write that persisted nothing gives its reservation back. Only the List from
// the client's cache and the count run under the lock, not the API writes. Entries this process
// is writing, or wrote within recentWriteWindow, count even when the client's cache does not
// list them yet.
func (s *configAPISourceCacheStore) checkSourceCacheQuota(ctx context.Context, cacheKey string, size int64) (func(persisted bool), error) {
	noop := func(bool) {}
	if size > maxPersistedSourceEntryBytes {
		return noop, fmt.Errorf("%w: %s: its value is %d bytes, the limit is %d bytes per entry; it is not persisted, and is held in memory only",
			errSourceCacheQuota, cacheKey, size, maxPersistedSourceEntryBytes)
	}
	if s.client == nil {
		return noop, nil
	}
	ledger, ns := persistedSourceCacheLedger, s.consumerNamespace
	unlock := ledger.lock(ns)
	defer unlock()
	var entries configv1alpha1.ConfigList
	if err := s.client.List(ctx, &entries, client.InNamespace(sources.CacheNamespace()),
		client.MatchingLabels{labelSourceCacheConsumerNamespace: ns}); err != nil {
		return noop, err
	}
	sizes := map[string]int64{}
	for i := range entries.Items {
		cfg := &entries.Items[i]
		// An entry without a recorded size, or with one no write could have recorded, counts
		// at the per-entry cap: it was persisted under this namespace's name, so it may be that
		// large. The clamp also keeps the sum from overflowing.
		n, err := strconv.ParseInt(cfg.Annotations[annotationSourceCacheBytes], 10, 64)
		if err != nil || n < 0 || n > maxPersistedSourceEntryBytes {
			n = maxPersistedSourceEntryBytes
		}
		sizes[cfg.Name] = n
	}
	// What the cache does not list yet counts as this process wrote it. For an entry it does
	// list, the larger of the two counts: a refresh this process just wrote may be larger
	// than what the cache has seen, and a reservation stays only while its write may have
	// persisted, so this never counts a write that failed.
	for key, n := range ledger.recentWrites(ns) {
		if cur, listed := sizes[key]; !listed || n > cur {
			sizes[key] = n
		}
	}
	delete(sizes, cacheKey)
	count, total := len(sizes), int64(0)
	for _, n := range sizes {
		total += n
	}
	q := persistedSourceCacheQuota
	if count+1 > q.Entries || total+size > q.Bytes {
		return noop, fmt.Errorf("%w: %s: namespace %q already has %d entries holding %d bytes in the source cache, and this value is %d bytes; the limit is %d entries and %d bytes per namespace; it is not persisted, and is held in memory only",
			errSourceCacheQuota, cacheKey, ns, count, total, size, q.Entries, q.Bytes)
	}
	return ledger.reserve(ns, cacheKey, size), nil
}
