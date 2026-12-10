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
	"fmt"
	"sync"

	"github.com/oam-dev/kubevela/pkg/cue/cuex/providers/readbudget"
)

// A source's value costs memory twice. Once decoded, it is held for the rest of the render,
// at about estimateSize; that is what resolvedBytesBudget bounds. Before that, while CUE parses
// the response the template read and evaluates the template over it, the evaluation holds
// about a hundred times the response's size (a 700 KiB JSON response peaks near 70 MiB of heap
// and allocates about 170 MiB), and all of it is garbage once the value is decoded. Charging
// only the decoded value let a render parse every value before the first charge, up to eight
// at once in prefetch, and eight 700 KiB responses took the controller past its 1Gi limit.
//
// So a response is charged when it has been read, before CUE is handed it (the provider calls
// readbudget.Reserve), twice over:
//   - against the render's budget, at what it will decode to (decodedBytesPerReadByte per byte
//     read), so a value that cannot fit is refused before it is parsed, and prefetch starts no
//     more than what is left can hold. Once the value is decoded, the reservation is settled
//     into the value's own size (admitResolved).
//   - against a process-wide gate, at what parsing it costs (evalBytesPerReadByte per byte
//     read), so the responses being parsed at once, across every render, stay within
//     evalBudget, strictly. A response waits for room rather than failing, and gives it back
//     when its value has been decoded and written to the source cache; a second response of
//     a resolution that already holds room fails instead when another such resolution is
//     already waiting (see evalGate).
const (
	// decodedBytesPerReadByte is what one byte of a response is reserved at against the render's
	// budget: estimateSize of the decoded value per byte of JSON for typical structured JSON
	// (7.4 to 7.6 measured). It is a typical figure, not a bound: a value of many small maps
	// decodes to more (up to about 50 times), and is then refused when its real size is
	// charged, after a parse the evaluation gate has bounded. A higher figure would refuse
	// values that fit.
	decodedBytesPerReadByte = 8
	// evalBytesPerReadByte is what one byte of a response is reserved at in the evaluation gate:
	// the most heap CUE holds per byte while the value is resolved and stored. Parsing the
	// response and evaluating the template holds about 100 per byte of structured JSON; the
	// persistent cache write that follows renders the value through its Config template, a
	// second CUE evaluation of its JSON, at about 170 (a 700 KiB value peaks near 120 MiB of
	// heap and allocates about 420 MiB). The reservation is held through both, at the larger
	// with headroom.
	evalBytesPerReadByte = 192
	// evalBudgetShare sizes the gate as a multiple of resolvedBytesBudget, so the one flag
	// (--source-cache-max-bytes) raises it too.
	evalBudgetShare = 4
	// minEvalBudget is the least the gate allows, whatever the flag: 256 MiB, a quarter of the
	// chart's 1Gi limit and the default (4 times 64 MiB). Two responses of up to about 680 KiB
	// are resolved at once, or one up to the 1 MiB HTTP response limit. Lowering the flag to
	// save memory in the caches does not start refusing responses the controller parsed
	// before.
	minEvalBudget int64 = 256 << 20
)

// evalBudget is the most the responses being parsed at once may be reserved at, process-wide.
func evalBudget() int64 {
	if n := evalBudgetShare * resolvedBytesBudget; n > minEvalBudget {
		return n
	}
	return minEvalBudget
}

// fetchReservation is what one binding's resolution has reserved for the responses its
// template read. Its reserve is the readbudget.Reserver set on the compile's context; a template
// may read several responses, concurrently with @concurrency, so it is locked.
type fetchReservation struct {
	r      *sourceResolver
	budget *renderBudget
	name   string

	mu sync.Mutex
	// held is what is reserved against the render's budget.
	held int64
	// refused is set when a reservation against the render's budget was refused.
	refused error
	// eval is what is held in the evaluation gate.
	eval evalHolder
}

// beginFetch starts the reservation of a binding's resolution and returns the context its
// template compiles with.
func (r *sourceResolver) beginFetch(name string) (*fetchReservation, context.Context) {
	fr := &fetchReservation{r: r, budget: r.charges(), name: name}
	ctx := r.goCtx
	if ctx == nil {
		ctx = context.Background()
	}
	return fr, readbudget.WithReserver(ctx, fr.reserve)
}

// reserve charges n bytes read: against the render's budget, refusing what does not fit, then
// in the evaluation gate, waiting for room there.
func (fr *fetchReservation) reserve(ctx context.Context, n int64) error {
	decoded := n * decodedBytesPerReadByte
	fr.mu.Lock()
	b := fr.budget
	b.mu.Lock()
	fits := b.used+decoded <= resolvedBytesBudget
	if fits {
		b.used += decoded
		if budgetUsedHook != nil {
			budgetUsedHook(b.used)
		}
	}
	b.mu.Unlock()
	if !fits {
		fr.refused = fr.r.overBudget(fr.name, fmt.Sprintf("a response of %d bytes it read, reserved at about %d bytes until it is decoded,", n, decoded), decoded)
		fr.mu.Unlock()
		return fr.refused
	}
	fr.held += decoded
	fr.mu.Unlock()
	if err := sourceEvalGate.acquire(ctx, &fr.eval, n*evalBytesPerReadByte); err != nil {
		err = fmt.Errorf("source %q: %w", fr.name, err)
		// A wait the context ended (the render's deadline, or its cancellation) is not a
		// refusal: the response did not ask for more than the gate allows, so the resolution
		// fails as any unfinished refresh does, and may serve a stale value.
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return err
		}
		fr.mu.Lock()
		if fr.refused == nil {
			fr.refused = err
		}
		fr.mu.Unlock()
		return err
	}
	return nil
}

// refusal is the budget refusal a reservation met, if any. A gate wait the context ended is not
// one.
func (fr *fetchReservation) refusal() error {
	fr.mu.Lock()
	defer fr.mu.Unlock()
	return fr.refused
}

// decoded gives back the evaluation gate's room: the value is decoded and stored, and the
// evaluations' garbage is no longer held. It may be called more than once.
func (fr *fetchReservation) decoded() {
	sourceEvalGate.release(&fr.eval)
}

// finish ends the reservation when the binding's resolution returns. A resolution that returned
// a value leaves its reservation against the render's budget to be settled with the value's size
// when the value is charged; one that failed gives it back.
func (fr *fetchReservation) finish(values map[string]interface{}, err error) {
	fr.decoded()
	fr.mu.Lock()
	held := fr.held
	fr.held = 0
	fr.mu.Unlock()
	if held == 0 {
		return
	}
	if err != nil || values == nil {
		fr.budget.release(held)
		return
	}
	if fr.r.reservedFor == nil {
		fr.r.reservedFor = map[string]int64{}
	}
	fr.r.reservedFor[fr.name] += held
}

// evalGate bounds, process-wide, the bytes reserved for responses being parsed (see
// evalBytesPerReadByte). It never holds more than its limit.
//
// A reservation that holds nothing waits for room. One whose resolution already holds some (a
// template that reads a second response) takes its room when it fits; when it does not, it may
// wait while it holds, but only one such reservation waits at a time, and new reservations wait
// behind it, so the room it waits for is held only by resolutions that will give it back. A
// second one that would have to wait while holding fails at once with the budget error instead,
// since two resolutions that each held part and waited for the rest could wait for each other.
// Its resolution then ends and gives back what it holds.
type evalGate struct {
	mu   sync.Mutex
	used int64
	// wake is closed, and replaced, whenever room is given back or the waiting holder is done.
	wake chan struct{}
	// limit is the budget, evalBudget outside tests.
	limit func() int64
	// upgrading is the holder waiting for more room while it holds some, nil if none.
	upgrading *evalHolder
}

// evalHolder is what one resolution holds in the gate. The gate's lock guards it.
type evalHolder struct{ held int64 }

func newEvalGate() *evalGate {
	return &evalGate{wake: make(chan struct{}), limit: evalBudget}
}

// sourceEvalGate is the process's gate, a variable so tests can replace it.
var sourceEvalGate = newEvalGate()

// Test hooks into the gate; nil outside tests.
var (
	// evalGateHook is called with what the gate holds each time it grants a reservation.
	evalGateHook func(used int64)
	// evalGateWaitHook is called each time a reservation starts waiting for room.
	evalGateWaitHook func()
)

func (g *evalGate) acquire(ctx context.Context, h *evalHolder, n int64) error {
	limit := g.limit()
	for {
		g.mu.Lock()
		if h.held+n > limit {
			g.doneUpgrading(h)
			g.mu.Unlock()
			return fmt.Errorf("parsing its responses needs about %d bytes (%d times the bytes read), over the limit of %d bytes for the responses the controller parses at once (%d times --source-cache-max-bytes, and at least %d); read smaller sources",
				h.held+n, evalBytesPerReadByte, limit, evalBudgetShare, minEvalBudget)
		}
		// A new reservation lets the waiting holder go first.
		mayTake := h.held > 0 || g.upgrading == nil
		if mayTake && g.used+n <= limit {
			g.used += n
			h.held += n
			g.doneUpgrading(h)
			if evalGateHook != nil {
				evalGateHook(g.used)
			}
			g.mu.Unlock()
			return nil
		}
		if h.held > 0 && g.upgrading != h {
			if g.upgrading != nil {
				err := &evalGateBusyError{
					needs: h.held + n,
					message: fmt.Sprintf("parsing another response needs about %d more bytes (%d times the bytes read), and the responses the controller parses at once already hold %d of the limit of %d bytes, with another render waiting for room as this one would; retry, or read fewer or smaller sources",
						n, evalBytesPerReadByte, g.used, limit),
				}
				g.mu.Unlock()
				return err
			}
			g.upgrading = h
		}
		wake := g.wake
		g.mu.Unlock()
		if evalGateWaitHook != nil {
			evalGateWaitHook()
		}
		select {
		case <-wake:
		case <-ctx.Done():
			g.mu.Lock()
			g.doneUpgrading(h)
			g.mu.Unlock()
			return ctx.Err()
		}
	}
}

// evalGateBusyError refuses a response because of what other renders hold in the gate at the
// moment, not because of its own size: the resolution needed needs bytes in all, which fit the
// limit but not what was free. A hold on the refused binding lapses once the gate could grant
// that (see wouldAdmit).
type evalGateBusyError struct {
	needs   int64
	message string
}

func (e *evalGateBusyError) Error() string { return e.message }

// wouldAdmit reports whether a resolution needing n bytes would be granted them now, with no
// holder waiting ahead of it.
func (g *evalGate) wouldAdmit(n int64) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.upgrading == nil && g.used+n <= g.limit()
}

// doneUpgrading clears h as the waiting holder, if it is, and wakes the reservations waiting
// behind it. The gate's lock is held.
func (g *evalGate) doneUpgrading(h *evalHolder) {
	if g.upgrading != h {
		return
	}
	g.upgrading = nil
	g.broadcast()
}

// broadcast wakes every waiter. The gate's lock is held.
func (g *evalGate) broadcast() {
	close(g.wake)
	g.wake = make(chan struct{})
}

// release gives back everything h holds and wakes the waiters.
func (g *evalGate) release(h *evalHolder) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if h.held == 0 {
		return
	}
	g.used -= h.held
	h.held = 0
	g.broadcast()
}
