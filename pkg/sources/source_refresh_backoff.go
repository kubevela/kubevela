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
	"errors"
	"sync"
	"time"

	"k8s.io/utils/lru"
)

const (
	// refreshBackoffCacheSize bounds the failing cache keys remembered. A key is
	// forgotten by eviction as readily as by recovery, which only costs an early
	// retry.
	refreshBackoffCacheSize = 512
	// refreshBackoffBase is the first wait after a failed refresh: the in-process
	// layer's own window, so the earliest a hold can delay anything is the
	// earliest a value could have been re-read anyway.
	refreshBackoffBase = sourceCacheLRUTTL
)

// refreshBackoffs holds, by cache key, when a failing source may be refreshed
// again. In process and not persisted: it bounds what one controller sends a
// failing endpoint, and a restart costing one extra attempt is not worth a write
// on every failure.
var refreshBackoffs = lru.New(refreshBackoffCacheSize)

// refreshBackoffsMu serializes the changes to refreshBackoffs. Recording a failure reads the
// hold and writes the next one, and a refresh that succeeded meanwhile must not have its clear
// undone by that write.
var refreshBackoffsMu sync.Mutex

// refreshHold is how long a key waits, how many consecutive failures put it
// there, and what the last one was. The cause is kept so a refusal while the
// hold is in force says what is actually wrong rather than only that it is
// waiting.
//
// A refresh that succeeded leaves a mark with clearedAt set, and no wait, in place of a hold it
// clears, so a failure of a refresh that started before it is not recorded after it.
//
// gateNeeds is set for a refusal the evaluation gate made because other renders held its room
// (evalGateBusyError): it is what the refused resolution needed, and the hold lapses as soon as
// the gate could grant it, rather than at retryAt.
type refreshHold struct {
	failures  int
	retryAt   time.Time
	cause     error
	clearedAt time.Time
	gateNeeds int64
}

// heldRefresh returns the hold on key if one is still being waited out, so a
// caller can serve the stored value or report why it is not asking again.
func heldRefresh(key string, now time.Time) (refreshHold, bool) {
	if key == "" {
		return refreshHold{}, false
	}
	hit, ok := refreshBackoffs.Get(key)
	if !ok {
		return refreshHold{}, false
	}
	hold, ok := hit.(refreshHold)
	if !ok || !now.Before(hold.retryAt) {
		return refreshHold{}, false
	}
	// A refusal for the gate's load holds only while the load lasts: once the gate could grant
	// what was refused, the next render asks again. Until then it does not, so a refused
	// Application does not fetch on every reconcile while the gate stays full.
	if hold.gateNeeds > 0 && sourceEvalGate.wouldAdmit(hold.gateNeeds) {
		return refreshHold{}, false
	}
	return hold, true
}

// backoffHoldsRefresh reports whether key is still waiting out its last failure.
func backoffHoldsRefresh(key string, now time.Time) bool {
	_, held := heldRefresh(key, now)
	return held
}

// recordRefreshFailure lengthens the wait for key after a refresh failed.
//
// servingStale says the binding still has a value. The wait grows only then,
// because the Application is running and the next attempt costs it nothing. With
// no value to serve the binding is down, and the attempt being held is the only
// way it comes back, so the wait stays at the shortest one however long the
// outage lasts.
func recordRefreshFailure(key string, ttl time.Duration, now time.Time, cause error, servingStale bool) {
	recordRefreshFailureSince(key, ttl, now, now, cause, servingStale)
}

// recordRefreshFailureSince is recordRefreshFailure for a refresh that started at started. When
// a refresh of key succeeded after that (see clearRefreshBackoff), the failure is older than the
// success and is not recorded: it would put back the hold the success cleared.
func recordRefreshFailureSince(key string, ttl time.Duration, started, now time.Time, cause error, servingStale bool) {
	if key == "" {
		return
	}
	refreshBackoffsMu.Lock()
	defer refreshBackoffsMu.Unlock()
	failures := 1
	if hit, ok := refreshBackoffs.Get(key); ok {
		if hold, ok := hit.(refreshHold); ok {
			switch {
			case hold.clearedAt.IsZero():
				failures = hold.failures + 1
			case hold.clearedAt.After(started):
				return
			}
		}
	}
	grown := failures
	if !servingStale {
		grown = 1
	}
	hold := refreshHold{
		failures: failures,
		retryAt:  now.Add(refreshWait(grown, ttl)),
		cause:    cause,
	}
	var busy *evalGateBusyError
	if errors.As(cause, &busy) {
		hold.gateNeeds = busy.needs
	}
	refreshBackoffs.Add(key, hold)
}

// budgetHoldKey is where a budget refusal holds one Application's refresh of the cache entry
// key. A refusal is about the render that read the response (what it already held, and the
// limits of this process), not about the upstream, so it is held apart from key's own hold:
// other Applications reading the same entry are not delayed by it, while the Application it
// refused stops asking the upstream on every reconcile for a response it cannot take. owner
// names that Application.
func budgetHoldKey(key, owner string) string {
	if key == "" {
		return ""
	}
	return key + "\x00budget\x00" + owner
}

// clearRefreshBackoff forgets a key that refreshed, so a recovered source is
// read at its own pace again.
func clearRefreshBackoff(key string) {
	if key == "" {
		return
	}
	refreshBackoffsMu.Lock()
	defer refreshBackoffsMu.Unlock()
	// Only a hold is replaced by the mark: marking every key that refreshed would fill the
	// cache with marks and evict the holds it is there for.
	if hit, ok := refreshBackoffs.Get(key); ok {
		if hold, ok := hit.(refreshHold); ok && hold.clearedAt.IsZero() {
			refreshBackoffs.Add(key, refreshHold{clearedAt: time.Now()})
		}
	}
}

// ForgetRefreshHolds drops every refresh hold in the process.
//
// A hold is controller-lifetime state, keyed by cache entry and shared by every
// Application that resolves to it, which is what rests a failing upstream
// between reconciles. A harness that evaluates independent cases in one process
// has to drop them between cases, or one case's failure refuses the next
// case's fetch of the same entry.
func ForgetRefreshHolds() { forgetRefreshBackoffs() }

// forgetRefreshBackoffs drops every hold, for tests that need a fresh start.
func forgetRefreshBackoffs() {
	refreshBackoffsMu.Lock()
	defer refreshBackoffsMu.Unlock()
	refreshBackoffs.Clear()
}

// refreshWait doubles with each consecutive failure, so a long outage is not
// polled at the rate of a brief one, and stops at the freshness the definition
// asked for: a failing source then costs its upstream no more than a healthy one
// does, which is the most that can be asked of it.
func refreshWait(failures int, ttl time.Duration) time.Duration {
	wait := refreshBackoffBase
	for i := 1; i < failures && wait < ttl; i++ {
		wait *= 2
	}
	if ttl > 0 && wait > ttl {
		wait = ttl
	}
	return wait
}
