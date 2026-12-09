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

package subproc

import (
	"context"
	"errors"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func init() {
	RegisterWith("test/cached-alloc", Options{Deterministic: true}, func([]byte) error {
		for {
			sink = append(sink, make([]byte, 1<<20))
		}
	})
}

// spawnsOf runs op and returns how many children it started.
func spawnsOf(ctx context.Context, op, payload string, limits Limits) (uint64, error) {
	before := Spawns()
	err := Run(ctx, op, []byte(payload), limits)
	return Spawns() - before, err
}

// A tenant repeating an over-budget payload costs one child, not one per
// request: a deterministic op's budget refusal is remembered and answered
// again, for memory and for time alike.
func TestRunRemembersBudgetRefusals(t *testing.T) {
	enable(t)
	ctx := context.Background()
	payload := "refusal-" + time.Now().String()

	for _, tc := range []struct {
		op     string
		limits Limits
		kind   string
	}{
		{"test/cached-alloc", testLimits, KindMemory},
		{"test/cached-spin", Limits{Memory: 64 << 20, Timeout: 200 * time.Millisecond}, KindTime},
	} {
		var total uint64
		for i := 0; i < 5; i++ {
			n, err := spawnsOf(ctx, tc.op, payload, tc.limits)
			var budget *ErrBudgetExceeded
			if !errors.As(err, &budget) || budget.Kind != tc.kind {
				t.Fatalf("%s run %d: want a %s refusal, got %v", tc.op, i, tc.kind, err)
			}
			if !strings.Contains(err.Error(), tc.kind+" budget") {
				t.Fatalf("%s run %d: the remembered refusal does not name its budget: %q", tc.op, i, err)
			}
			total += n
		}
		if total != 1 {
			t.Errorf("%s: %d spawns for 5 identical over-budget requests, want 1", tc.op, total)
		}
		// Another payload is evaluated on its own.
		if n, _ := spawnsOf(ctx, tc.op, payload+"x", tc.limits); n != 1 {
			t.Errorf("%s: another payload spawned %d, want 1", tc.op, n)
		}
	}
}

// A memory refusal the budget measured is remembered longer than one that
// depends on load (time, a kernel OOM kill), and both expire.
func TestRefusalCacheExpires(t *testing.T) {
	c := newRefusalCache(8)
	now := time.Now()
	measured, load := resultKey{1}, resultKey{2}
	c.add(measured, &ErrBudgetExceeded{Kind: KindMemory, measured: true}, now)
	c.add(load, &ErrBudgetExceeded{Kind: KindTime}, now)
	at := func(k resultKey, d time.Duration) bool { return c.get(k, testLimits, now.Add(d)) != nil }

	if !at(measured, loadRefusalTTL+time.Second) || at(load, loadRefusalTTL+time.Second) {
		t.Fatal("a load refusal outlived loadRefusalTTL, or a measured one did not")
	}
	if at(measured, measuredRefusalTTL) {
		t.Fatal("a measured refusal outlived measuredRefusalTTL")
	}
	c.add(resultKey{3}, &ErrBudgetExceeded{Kind: KindMemory}, now)
	if at(resultKey{3}, loadRefusalTTL) {
		t.Fatal("an unmeasured memory refusal (kernel OOM kill) is remembered as long as a measured one")
	}
}

// An expired lookup and a fresh refusal added at that moment do not race: the
// lookup's removal of the expired entry cannot take the fresh one with it, so a
// repeat right after is still answered from the cache. The hook runs inside the
// expired lookup and gives a concurrent add up to 250ms to land there; with the
// lookup, expiry and insert serialized it lands after, and the entry stays.
func TestRefusalCacheKeepsARefusalAddedDuringAnExpiredLookup(t *testing.T) {
	c := newRefusalCache(8)
	k := resultKey{9}
	now := time.Now()
	c.add(k, &ErrBudgetExceeded{Kind: KindTime}, now.Add(-time.Hour))
	added := make(chan struct{})
	refusalExpiredHook = func() {
		go func() {
			c.add(k, &ErrBudgetExceeded{Kind: KindTime}, now)
			close(added)
		}()
		select {
		case <-added:
		case <-time.After(250 * time.Millisecond):
		}
	}
	t.Cleanup(func() { refusalExpiredHook = nil })
	if err := c.get(k, testLimits, now); err != nil {
		t.Fatalf("the expired refusal was served: %v", err)
	}
	refusalExpiredHook = nil
	<-added
	if c.get(k, testLimits, now) == nil {
		t.Fatal("the refusal added during the expired lookup was removed with the expired one")
	}
}

// holdSlot holds op's slot with a sleeping child until the returned function
// is called. The release, which cancels the child and waits for it, may be
// called more than once; it is registered with t.Cleanup before the wait for the
// slot, so a test that fails, even while waiting for the slot, does not leave it
// held for the tests after it.
func holdSlot(t *testing.T, ctx context.Context) func() {
	t.Helper()
	holdCtx, cancel := context.WithCancel(ctx)
	held := make(chan error, 1)
	go func() { held <- Run(holdCtx, "test/sleep", nil, Limits{Memory: 64 << 20, Timeout: time.Minute}) }()
	var once sync.Once
	release := func() {
		once.Do(func() {
			cancel()
			<-held
		})
	}
	t.Cleanup(release)
	waitFor(t, func() bool { return len(slotOf("test/sleep")) == MaxConcurrent })
	return release
}

// A request behind a slot held longer than one time budget is refused as busy
// after about that budget, with a message that says to retry, rather than
// waiting until its own deadline (here 30s) as before.
func TestRunBusyAfterBoundedWait(t *testing.T) {
	enable(t)
	release := holdSlot(t, context.Background())
	defer release()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	limits := Limits{Memory: 64 << 20, Timeout: 200 * time.Millisecond}
	var waits []time.Duration
	var waitsMu sync.Mutex
	slotWaitHook = func(d time.Duration) {
		waitsMu.Lock()
		defer waitsMu.Unlock()
		waits = append(waits, d)
	}
	t.Cleanup(func() { slotWaitHook = nil })
	start := time.Now()
	err := Run(ctx, "test/ok", nil, limits)
	elapsed := time.Since(start)
	if !errors.Is(err, ErrBusy) {
		t.Fatalf("want ErrBusy, got %v", err)
	}
	for _, want := range []string{"admission evaluation is busy", "retry the request"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("busy message %q lacks %q", err, want)
		}
	}
	// The wait Run set is exactly maxSlotWait (1.2s here), not the 29.5s the
	// request's deadline allowed, and the refusal came once it had passed.
	waitsMu.Lock()
	defer waitsMu.Unlock()
	if len(waits) != 1 || waits[0] != maxSlotWait(limits) {
		t.Fatalf("Run waited for the slot for %v, want once for %s", waits, maxSlotWait(limits))
	}
	// The margin is for scheduling on a loaded machine; it is still far
	// short of the deadline.
	const margin = 3 * time.Second
	if elapsed < maxSlotWait(limits) || elapsed > maxSlotWait(limits)+margin {
		t.Fatalf("busy refusal took %s, want %s to %s", elapsed, maxSlotWait(limits), maxSlotWait(limits)+margin)
	}
}

// A request whose child the deadline cuts short only because it waited for
// the slot is refused as busy, not as over a time budget it never had, and
// the refusal is not remembered.
func TestRunCutShortByWaitIsBusy(t *testing.T) {
	enable(t)
	release := holdSlot(t, context.Background())
	payload := "cut-" + time.Now().String()

	// Deadline 3s less the margin: 2.5s to wait and run, a 2s budget.
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	ctx = WithRequester(ctx, "cut-short")
	limits := Limits{Memory: 64 << 20, Timeout: 2 * time.Second}
	done := make(chan error, 1)
	go func() { done <- Run(ctx, "test/cached-spin", []byte(payload), limits) }()
	// Its requester turn taken means it is waiting for the slot itself.
	waitFor(t, func() bool {
		turnsMu.Lock()
		defer turnsMu.Unlock()
		tr := turns[turnKey{slot: slotOf("test/cached-spin"), requester: "cut-short"}]
		return tr != nil && len(tr.sem) == 1
	})
	// Free the slot once less than the 2s budget is left before the
	// deadline. On a machine slow enough that the wait itself runs out first,
	// the refusal is busy all the same.
	time.Sleep(time.Second)
	release()
	if err := <-done; !errors.Is(err, ErrBusy) {
		t.Fatalf("want ErrBusy, got %v", err)
	}
	if refusals.get(resultKeyOf("test/cached-spin", []byte(payload), limits), limits, time.Now()) != nil {
		t.Fatal("a refusal of a child that never had its whole budget was remembered")
	}
}

// One requester's many requests hold one place in a slot's queue: a second
// requester waiting behind the first one's running child gets the slot before
// the first one's next request, which queued earlier.
func TestRunRequesterTakesTurns(t *testing.T) {
	enable(t)
	slot := slotOf("test/sleep")
	turnOf := func(who string) *requesterTurn {
		turnsMu.Lock()
		defer turnsMu.Unlock()
		return turns[turnKey{slot: slot, requester: who}]
	}
	// refsOf reads the requester's turn and its refs under turnsMu, which
	// acquireTurn holds when it writes them.
	refsOf := func(who string) int {
		turnsMu.Lock()
		defer turnsMu.Unlock()
		if tr := turns[turnKey{slot: slot, requester: who}]; tr != nil {
			return tr.refs
		}
		return 0
	}

	// a1 holds the slot.
	a := WithRequester(context.Background(), "tenant-a")
	release := holdSlot(t, a)
	// a2 queues behind a1, on tenant-a's turn.
	a2 := make(chan error, 1)
	go func() { a2 <- Run(a, "test/ok", nil, Limits{Memory: 64 << 20, Timeout: 3 * time.Second}) }()
	waitFor(t, func() bool { return refsOf("tenant-a") == 2 })
	// b1 queues on the slot itself, after a2 started waiting.
	bCtx, releaseB := context.WithCancel(WithRequester(context.Background(), "tenant-b"))
	defer releaseB()
	b1 := make(chan error, 1)
	go func() { b1 <- Run(bCtx, "test/sleep", nil, Limits{Memory: 64 << 20, Timeout: time.Minute}) }()
	// b1 is parked on the slot itself, not only past its own turn: freed, the
	// slot is handed to it before a2 can take tenant-a's turn and ask.
	waitFor(t, func() bool { return goroutinesWaitingOnSlot() == 1 })

	// When a1 is done, b1 takes the slot and keeps it, so a2, which queued
	// first, is refused as busy once its bounded wait ends. Without turns a2
	// would have been first in the slot's queue and run.
	release()
	if err := <-a2; !errors.Is(err, ErrBusy) {
		t.Fatalf("tenant-a's second request: want ErrBusy, got %v", err)
	}
	releaseB()
	if err := <-b1; !errors.Is(err, context.Canceled) {
		t.Fatalf("tenant-b's request: want it to have run until cancelled, got %v", err)
	}
	if turnOf("tenant-a") != nil || turnOf("tenant-b") != nil {
		t.Fatal("a requester's turn outlived its requests")
	}
}

// goroutinesWaitingOnSlot counts the goroutines parked in waitSlot, read from
// their stacks: a request there is in the slot's queue, not about to join it.
func goroutinesWaitingOnSlot() int {
	buf := make([]byte, 1<<20)
	for {
		n := runtime.Stack(buf, true)
		if n < len(buf) {
			buf = buf[:n]
			break
		}
		buf = make([]byte, 2*len(buf))
	}
	waiting := 0
	for _, g := range strings.Split(string(buf), "\n\n") {
		if strings.Contains(g, "[select") && strings.Contains(g, "subproc.waitSlot(") {
			waiting++
		}
	}
	return waiting
}
