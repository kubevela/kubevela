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

package helm

// Per-release locking and bounded execution of Helm operations.
//
// Helm renders chart templates synchronously and without consulting a context, so a chart can
// keep a goroutine busy for as long as it likes. Nothing in-process can stop that goroutine.
// What this file guarantees instead:
//   - a release is locked on its own (cluster, namespace and name), so operations on other
//     releases never wait for a stuck one's lock;
//   - waiting for a lock or a slot ends with the caller's context;
//   - the caller returns when its context ends even if the operation has not, and the
//     abandoned operation keeps its release locked and its slot taken until it finishes, so the
//     same release cannot be operated on concurrently and abandoned work cannot pile up past the
//     slot count.
//
// The slots are shared by the whole controller (one pool for installs and upgrades, one for
// dry-run renders). Once every slot is held by a render that never finishes, other releases'
// operations fail with "no free slot" until those renders end: the pools bound the CPU such
// charts can take, they do not isolate releases from each other. Dry-run renders, which anyone
// who may create an Application can start through admission, also take a slot of their
// Application's namespace first, so one namespace holds at most maxDryRunsPerNamespace of
// them and the rest of the pool stays free for the others.

import (
	"context"
	"fmt"
	"runtime/debug"
	"sync"
	"time"

	"k8s.io/klog/v2"
)

const (
	// maxHelmOperationTimeout caps the timeout a component sets in options.timeout for
	// Helm's wait on an install or upgrade. The value is tenant-chosen, so without a cap one
	// component could ask the controller to wait for days.
	maxHelmOperationTimeout = 10 * time.Minute
	// maxConcurrentHelmOperations and maxConcurrentDryRuns bound the Helm work, including
	// work its caller has stopped waiting for, that can run at once. They are separate so
	// renders submitted through admission cannot take the slots reconciles install with. An
	// install or upgrade gives its slot back while Helm only waits (release_wait.go).
	maxConcurrentHelmOperations = 16
	maxConcurrentDryRuns        = 16
	// maxDryRunsPerNamespace is how many of the dry-run slots one namespace may hold. A render
	// the webhook has given up on keeps its slot until Helm returns, so without a share per
	// namespace a user who may create Applications in one namespace could hold every slot and
	// refuse helmchart Applications cluster-wide. A quarter of the pool keeps four or more
	// namespaces' renders running however the others behave, and is still more than one
	// namespace needs: a render of a well-behaved chart takes well under a second, and a
	// render waiting for its namespace's slot waits up to dryRunRenderTimeout.
	maxDryRunsPerNamespace = max(1, maxConcurrentDryRuns/4)
	// maxResumingHelmOperations is how many installs and upgrades coming back from a Helm wait
	// may run on top of maxConcurrentHelmOperations when that pool is full (release_wait.go).
	// Only an operation that started on a slot of the pool can take one, and what it does
	// after a wait works from the release Helm has already rendered: post hooks, recording the
	// release, an atomic rollback or uninstall (the one render is an install retried after an
	// orphaned-state failure, of the chart and values that rendered moments before). Their own
	// waits give the slot back again. So these slots are held briefly, new work cannot take
	// them, and Helm work at once stays bounded at maxConcurrentHelmOperations plus
	// maxResumingHelmOperations (16+4) however long new operations keep the pool full. A
	// quarter of the pool lets a few releases finish at once without doubling the bound.
	maxResumingHelmOperations = max(1, maxConcurrentHelmOperations/4)
)

var (
	// dryRunRenderStarted is called as a dry-run render starts, with the namespace whose share
	// of the slots it holds; tests use it to tell a render that has started from one still
	// waiting.
	dryRunRenderStarted = func(string) {}

	// dryRunRenderTimeout bounds a client-only render (admission and vela dry-run), and
	// separately its wait for a slot. The real install renders the same chart again; a chart
	// that needs longer than this to render is refused at admission rather than held open
	// until the API server gives up. A var so tests can shorten it.
	dryRunRenderTimeout = 30 * time.Second

	helmOperationSlots = make(chan struct{}, maxConcurrentHelmOperations)
	helmResumeSlots    = make(chan struct{}, maxResumingHelmOperations)
	dryRunSlots        = make(chan struct{}, maxConcurrentDryRuns)
	// dryRunNamespaceSlots holds each namespace's share of dryRunSlots.
	dryRunNamespaceSlots = &keyedSlots{size: maxDryRunsPerNamespace}
)

// keyedSlots hands out up to size slots per key. Like releaseLocks, an entry lives only while
// one of its slots is held or awaited, so the set is bounded by the work in flight.
type keyedSlots struct {
	size  int
	mu    sync.Mutex
	slots map[string]*releaseLock
}

// acquire takes one of key's slots, or fails when ctx ends first. The returned function frees
// it and must be called exactly once.
func (k *keyedSlots) acquire(ctx context.Context, key, what string) (func(), error) {
	if err := context.Cause(ctx); err != nil {
		return nil, fmt.Errorf("not starting %s: %w", what, err)
	}
	k.mu.Lock()
	if k.slots == nil {
		k.slots = map[string]*releaseLock{}
	}
	s := k.slots[key]
	if s == nil {
		s = &releaseLock{ch: make(chan struct{}, k.size)}
		k.slots[key] = s
	}
	s.users++
	k.mu.Unlock()

	done := func() {
		k.mu.Lock()
		s.users--
		if s.users == 0 {
			delete(k.slots, key)
		}
		k.mu.Unlock()
	}
	select {
	case s.ch <- struct{}{}:
		return func() { <-s.ch; done() }, nil
	case <-ctx.Done():
		done()
		return nil, fmt.Errorf("no free slot to run %s: namespace %s already has %d running: %w", what, key, k.size, context.Cause(ctx))
	}
}

// held reports how many of key's slots are taken.
func (k *keyedSlots) held(key string) int {
	k.mu.Lock()
	defer k.mu.Unlock()
	if s := k.slots[key]; s != nil {
		return len(s.ch)
	}
	return 0
}

// acquireDryRunSlot takes a slot of namespace's share, then one of the shared dry-run pool, or
// fails when ctx ends first. The namespace's share comes first, so a namespace at its share
// waits without taking a slot from the pool. The returned function frees both.
func acquireDryRunSlot(ctx context.Context, namespace, what string) (func(), error) {
	freeNamespace, err := dryRunNamespaceSlots.acquire(ctx, namespace, what)
	if err != nil {
		return nil, err
	}
	freeSlot, err := acquireSlot(ctx, dryRunSlots, what)
	if err != nil {
		freeNamespace()
		return nil, err
	}
	return func() { freeSlot(); freeNamespace() }, nil
}

// releaseLocks hands out one lock per release key. An entry lives only while its lock is held
// or awaited, so the set is bounded by the operations in flight, not by the releases ever seen.
type releaseLocks struct {
	mu    sync.Mutex
	locks map[string]*releaseLock
}

type releaseLock struct {
	ch    chan struct{}
	users int
}

// acquire takes the lock for key, or fails when ctx ends first. The returned function releases
// it and must be called exactly once.
func (l *releaseLocks) acquire(ctx context.Context, key string) (func(), error) {
	if err := context.Cause(ctx); err != nil {
		return nil, fmt.Errorf("not locking helm release %s: %w", key, err)
	}
	l.mu.Lock()
	if l.locks == nil {
		l.locks = map[string]*releaseLock{}
	}
	lk := l.locks[key]
	if lk == nil {
		lk = &releaseLock{ch: make(chan struct{}, 1)}
		l.locks[key] = lk
	}
	lk.users++
	l.mu.Unlock()

	done := func() {
		l.mu.Lock()
		lk.users--
		if lk.users == 0 {
			delete(l.locks, key)
		}
		l.mu.Unlock()
	}
	select {
	case lk.ch <- struct{}{}:
		return func() { <-lk.ch; done() }, nil
	case <-ctx.Done():
		done()
		return nil, fmt.Errorf("helm release %s is busy with another operation: %w", key, context.Cause(ctx))
	}
}

// acquireSlot takes a slot from slots, or fails when ctx ends first.
func acquireSlot(ctx context.Context, slots chan struct{}, what string) (func(), error) {
	if err := context.Cause(ctx); err != nil {
		return nil, fmt.Errorf("not starting %s: %w", what, err)
	}
	select {
	case slots <- struct{}{}:
		return func() { <-slots }, nil
	case <-ctx.Done():
		return nil, fmt.Errorf("no free slot to run %s: %d Helm operations are already running: %w", what, cap(slots), context.Cause(ctx))
	}
}

// runBounded runs op in its own goroutine and returns its result, or ctx's error when ctx ends
// first. hold is released when op returns, not when runBounded does, so an abandoned operation
// keeps what it holds until it is really done. A panic in op is returned as an error.
func runBounded[T any](ctx context.Context, what string, hold func(), op func() (T, error)) (T, error) {
	type result struct {
		v   T
		err error
	}
	ch := make(chan result, 1)
	go func() {
		defer hold()
		// op runs off the caller's goroutine, beyond the controller's panic recovery, so a
		// panic is turned into an error here rather than taking the process down.
		defer func() {
			if r := recover(); r != nil {
				// Logged here with its stack: the caller may have stopped waiting, and the
				// returned error carries only the value.
				// The panic's value can carry what the chart was given (values, a repository
				// URL with its credentials) in any shape, so neither the log nor the error shows
				// it: its type and the stack (which holds no values) are enough to find the bug.
				// Helm turns template panics into errors itself, so one that reaches here is a
				// code bug, not a chart's.
				klog.Errorf("%s panicked with a %T\n%s", what, r, debug.Stack())
				ch <- result{err: fmt.Errorf("%s panicked with a %T; its value is not shown, the controller log has the stack", what, r)}
			}
		}()
		v, err := op()
		ch <- result{v, err}
	}()
	select {
	case r := <-ch:
		return r.v, r.err
	case <-ctx.Done():
		var zero T
		return zero, fmt.Errorf("%s did not finish in time; it keeps running in the background: %w", what, context.Cause(ctx))
	}
}

// capHelmTimeout parses a component's options.timeout and caps it at maxHelmOperationTimeout,
// which then bounds each phase Helm waits in (hooks, readiness, an atomic rollback). A timeout
// that does not parse, or is not positive, is not used (Helm keeps its default). Called when
// an install or upgrade action is built (twice when an install is retried), not on a
// reconcile that changes nothing.
func capHelmTimeout(s string) (time.Duration, bool) {
	d, err := time.ParseDuration(s)
	if err != nil || d <= 0 {
		return 0, false
	}
	if d > maxHelmOperationTimeout {
		klog.Infof("Helm provider: options.timeout %s is above the %s limit; each Helm wait phase uses %s", d, maxHelmOperationTimeout, maxHelmOperationTimeout)
		return maxHelmOperationTimeout, true
	}
	return d, true
}
