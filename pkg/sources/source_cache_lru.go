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

package sources

import (
	"context"
	"errors"
	"time"

	velaprocess "github.com/oam-dev/kubevela/pkg/cue/process"
)

const (
	// sourceCacheLRUSize bounds the number of distinct source cache keys held
	// in the process-level in-memory layer. Keys are the resolved storage.key
	// values, so this is the number of distinct (definition, cluster, params)
	// tuples cached in front of the persistent store.
	sourceCacheLRUSize = 512
	// sourceCacheLRUTTL is the in-memory freshness window for Layer 1. It is a
	// fixed implementation detail, independent of the per-source storageTTL
	// (Layer 2). The worst-case staleness for a running controller is therefore
	// storageTTL + sourceCacheLRUTTL; operators should account for this when
	// choosing storageTTL for time-sensitive sources.
	sourceCacheLRUTTL = 30 * time.Second
	// DefaultSourceCacheMaxBytes is the default byte budget of Layer 1, set by
	// --source-cache-max-bytes. Entry count alone let 512 values of up to the
	// 1 MiB HTTP response limit, several times that once decoded, hold well
	// past the chart's 1Gi controller limit. 64 MiB is a sixteenth of that
	// limit and holds hundreds of ordinary values; one value may take at most
	// an eighth of the budget (maxEntryShare), and a larger one is not held in
	// memory and is served from the persistent store instead. The persistent
	// store separately refuses a value over what one Secret holds (960 KiB of
	// JSON); Layer 1 still holds such a value for its in-memory window, and one
	// too large for both is fetched again on every render.
	DefaultSourceCacheMaxBytes int64 = 64 << 20
)

// ErrSourceCacheNotPersisted marks a write a persistent store refused for one of its limits
// (an entry too large, a namespace over its quota) rather than for a fault. The value is still
// good: Layer 1 holds it, within its own byte bound, and the caller uses it.
var ErrSourceCacheNotPersisted = errors.New("source cache entry not persisted")

// sharedSourceLRU is the process-level Layer 1 cache. It is a singleton so
// entries survive across reconciles and are shared across all Applications that
// resolve to the same storage.key. It is bounded by entry count and by bytes.
var sharedSourceLRU = newByteLRU(sourceCacheLRUSize, DefaultSourceCacheMaxBytes)

// SetSharedSourceCacheMaxBytes sets the byte budget of the shared in-memory
// source cache, evicting down to it, and the bytes of source values one render
// may hold (resolvedBytesBudget); 0 or less is DefaultSourceCacheMaxBytes. It is
// called once at startup, before any render.
func SetSharedSourceCacheMaxBytes(n int64) {
	if n <= 0 {
		n = DefaultSourceCacheMaxBytes
	}
	sharedSourceLRU.SetMaxBytes(n)
	resolvedBytesBudget = n
}

type sourceLRUEntry struct {
	data      map[string]interface{}
	expiresAt time.Time
	// storeExpiresAt carries the persistent-store expiry so a Layer 1 hit can
	// report the same expiresAt callers would see from Layer 2.
	storeExpiresAt time.Time
	storedAt       time.Time
	// size is estimateSize(data), computed once when stored and reported with each hit.
	size int64
}

// lruSourceCacheStore wraps a persistent SourceCacheStore with a shared,
// process-level in-memory LRU (Layer 1). Reads consult the LRU first and only
// fall through to the wrapped store on a miss or in-memory expiry. Writes
// update both layers so a fresh resolution is immediately visible in-process.
type lruSourceCacheStore struct {
	delegate velaprocess.SourceCacheStore
	cache    *byteLRU
	ttl      time.Duration
}

// NewLRUSourceCacheStore wraps delegate with the shared process-level LRU. If
// delegate is nil the wrapper is nil (source caching is disabled).
func NewLRUSourceCacheStore(delegate velaprocess.SourceCacheStore) velaprocess.SourceCacheStore {
	if delegate == nil {
		return nil
	}
	return &lruSourceCacheStore{
		delegate: delegate,
		cache:    sharedSourceLRU,
		ttl:      sourceCacheLRUTTL,
	}
}

// Read serves a Layer 1 hit within the in-memory TTL as fresh; the persistent
// store's own storageTTL freshness is only re-evaluated on a Layer 1 miss.
func (s *lruSourceCacheStore) Read(ctx context.Context, cacheKey string, ttl time.Duration) (velaprocess.SourceCacheRead, error) {
	if s == nil || cacheKey == "" {
		return velaprocess.SourceCacheRead{}, nil
	}
	if entry, ok := s.load(cacheKey); ok {
		return velaprocess.SourceCacheRead{Data: entry.data, Found: true, ExpiresAt: entry.storeExpiresAt, Size: entry.size}, nil
	}
	got, err := s.delegate.Read(ctx, cacheKey, ttl)
	if err != nil {
		return got, err
	}
	// Only promote fresh persistent hits into Layer 1. A stale Layer 2 value
	// must keep flowing through the resolver's refresh/onStaleFailure logic
	// rather than being masked as an in-memory hit.
	// A window of nothing is not promoted: store reads a non-positive TTL as
	// "use the default window", which is the opposite of what a spent deadline
	// asks for.
	if window := s.promotionTTL(ttl, got.ExpiresAt); got.Found && !got.Stale && window > 0 {
		got.Size = s.store(cacheKey, got.Data, got.ExpiresAt, window)
	}
	return got, nil
}

// Write persists through the delegate and, on success, refreshes Layer 1 so the
// new value is immediately visible in-process without a store round-trip.
//
// A write the delegate refused for a limit (ErrSourceCacheNotPersisted) is still
// memoised in Layer 1, and the refusal returned: only the persistent write is
// refused. Otherwise such a value was cached nowhere and every render fetched it
// again from upstream. Any other failure leaves Layer 1 alone.
func (s *lruSourceCacheStore) Write(ctx context.Context, cacheKey, sourceType string, data map[string]interface{}, meta velaprocess.SourceCacheWriteMeta) error {
	if s == nil || cacheKey == "" {
		return nil
	}
	err := s.delegate.Write(ctx, cacheKey, sourceType, data, meta)
	if err != nil && !errors.Is(err, ErrSourceCacheNotPersisted) {
		return err
	}
	// A layer that discards writes discards them here too. The LRU sits outside
	// the read-only wrapper admission uses, so memoising a dropped write would
	// seed the process-wide cache from a validation - which is what the wrapper
	// exists to prevent - and let the reconcile that followed serve that entry
	// instead of writing the persistent one.
	if ro, ok := s.delegate.(interface{ discardsWrites() bool }); ok && ro.discardsWrites() {
		return err
	}
	// The value is fresh for the in-memory window or the source's own TTL,
	// whichever is shorter. Caching it for the full window regardless would serve
	// it past its persistent expiry, which is precisely what a short storageTTL
	// asks not to happen. The same TTL gives the persistent deadline a Layer 1
	// hit reports, so a hit and a miss answer alike.
	var storeExpiresAt time.Time
	if meta.TTL > 0 {
		storeExpiresAt = time.Now().Add(meta.TTL)
	}
	s.store(cacheKey, data, storeExpiresAt, s.effectiveTTL(meta.TTL))
	return err
}

// Touch forwards a stale-serve last-accessed stamp to the delegate if it
// supports it. Layer 1 never holds stale entries (see Read), so there is no
// in-memory state to update here.
func (s *lruSourceCacheStore) Touch(ctx context.Context, cacheKey string) error {
	if s == nil || cacheKey == "" {
		return nil
	}
	if toucher, ok := s.delegate.(velaprocess.SourceCacheToucher); ok {
		return toucher.Touch(ctx, cacheKey)
	}
	return nil
}

// effectiveTTL caps the in-memory freshness window at the caller's storageTTL so
// a short per-source TTL is not masked by the longer default Layer 1 window.
// promotionTTL is the window a value read from the persistent store is held
// in Layer 1 for: the write-time window, bounded by what is left of this
// value's own deadline. A promoted value is part-way through its storageTTL
// already, so the full TTL would hold it past the deadline it arrived with.
//
// A store that records no expiry gives nothing to bound against, and the
// write-time window stands.
func (s *lruSourceCacheStore) promotionTTL(storageTTL time.Duration, expiresAt time.Time) time.Duration {
	window := s.effectiveTTL(storageTTL)
	if expiresAt.IsZero() {
		return window
	}
	if left := time.Until(expiresAt); left < window {
		return left
	}
	return window
}

func (s *lruSourceCacheStore) effectiveTTL(storageTTL time.Duration) time.Duration {
	if storageTTL > 0 && storageTTL < s.ttl {
		return storageTTL
	}
	return s.ttl
}

func (s *lruSourceCacheStore) load(cacheKey string) (sourceLRUEntry, bool) {
	v, ok := s.cache.Get(cacheKey)
	if !ok {
		return sourceLRUEntry{}, false
	}
	entry, ok := v.(sourceLRUEntry)
	if !ok || time.Now().After(entry.expiresAt) {
		s.cache.Remove(cacheKey)
		return sourceLRUEntry{}, false
	}
	return entry, true
}

// store holds data in Layer 1 and returns its estimated size.
func (s *lruSourceCacheStore) store(cacheKey string, data map[string]interface{}, storeExpiresAt time.Time, ttl time.Duration) int64 {
	if ttl <= 0 {
		ttl = s.ttl
	}
	now := time.Now()
	entry := sourceLRUEntry{
		data:           data,
		expiresAt:      now.Add(ttl),
		storeExpiresAt: storeExpiresAt,
		storedAt:       now,
		size:           estimateSize(data),
	}
	// Released at its in-memory expiry whether or not its key is read again.
	s.cache.Add(cacheKey, entry, entry.size, entry.expiresAt)
	return entry.size
}
