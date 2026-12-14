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

package utils

import (
	"context"
	"errors"
	"sync/atomic"
	"time"

	"golang.org/x/sync/semaphore"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/appfile"
	"github.com/oam-dev/kubevela/pkg/utils/subproc"
)

// Each Application admission renders the Application in-process, and the
// memory that takes grows with the size of its parameters: about 60MiB of heap
// at 64KiB under the evaluator the chart selects. The threshold
// (ApplicationEvalThreshold) bounds what one render below it can cost, and the
// bounded child what one above it can, but nothing bounded how many run at
// once: a dozen concurrent applies of Applications just under the threshold
// held more than vela-core's 1Gi. The render budget bounds the parameters
// rendered in-process at once, as a stand-in for the memory they take.
const (
	// DefaultApplicationRenderBudget is the least render budget, in bytes of
	// Application parameters rendered in-process at once, and the budget for a
	// container whose limits cannot be read: four Applications at the default
	// threshold, about 250MiB of heap together, or a hundred and more of the
	// few-KiB Applications people write, which never wait. It fits the chart's
	// default 1Gi and 500m; a larger container gets a larger budget
	// (renderBudgetForLimits).
	DefaultApplicationRenderBudget = 256 << 10
	// minApplicationRenderWeight is the least a render takes from the budget,
	// for the work every render does whatever its parameters.
	minApplicationRenderWeight = 1 << 10
	// defaultApplicationRenderWait is how long a request waits for room
	// before it is refused, kept well inside the API server's default webhook
	// timeout of 10s so the render itself still has time to run.
	defaultApplicationRenderWait = 3 * time.Second
)

// ErrApplicationRenderBusy is returned when no room in the render budget freed
// up in time.
var ErrApplicationRenderBusy = errors.New("admission is rendering as many Applications as its memory allows; retry the request")

// renderPool is a render budget split in two shares, each held by a
// semaphore. A render releases to the semaphore it acquired from, so replacing
// the pool never strands a reservation.
//
// Why two shares: a semaphore.Weighted serves waiters in order, so with one
// semaphore a single render as heavy as the whole budget, waiting for it to
// drain, held every render behind it, and one tenant applying large
// Applications could keep every other Application write waiting and then
// refused. So:
//   - The small share (half the budget) is only for renders at or under the
//     threshold, the size the bounded child is not asked about, which is
//     nearly every Application. A large render never waits in it, so small
//     renders never queue behind a large one.
//   - The large share (the other half) holds renders over the threshold, one
//     after another in arrival order. A render heavier than the share takes
//     all of it and runs alone, as one heavier than the budget did before; the
//     child has already bounded what it costs.
//   - A small render that finds the small share full may take free room in the
//     large share, but only without waiting and only while no large render
//     waits there (TryAcquire fails while anyone waits), so a stream of small
//     renders cannot keep a large one out for ever. While it waits for the
//     small share it tries again every borrowPollInterval.
//
// What is in flight never passes small+large, the budget, so memory stays
// bounded as before.
type renderPool struct {
	budget             int64
	small, large       int64
	smallSem, largeSem *semaphore.Weighted
}

func newRenderPool(budget int64) *renderPool {
	small := budget / 2
	return &renderPool{
		budget: budget, small: small, large: budget - small,
		smallSem: semaphore.NewWeighted(small), largeSem: semaphore.NewWeighted(budget - small),
	}
}

// smallMax is the heaviest render the small share takes: one at the
// threshold, but never more than the share.
func (p *renderPool) smallMax() int64 {
	m := int64(ApplicationEvalThreshold())
	if m < minApplicationRenderWeight {
		m = minApplicationRenderWeight
	}
	if m > p.small {
		m = p.small
	}
	return m
}

// renderWeight is what a render of size bytes of parameters takes from p.
func renderWeight(p *renderPool, size int) int64 {
	weight := int64(size)
	if weight < minApplicationRenderWeight {
		weight = minApplicationRenderWeight
	}
	if weight > p.smallMax() && weight > p.large {
		weight = p.large
	}
	return weight
}

var (
	applicationRenderPool atomic.Pointer[renderPool]
	applicationRenderWait = defaultApplicationRenderWait
)

// SetApplicationRenderBudget sets the render budget, in bytes of parameters.
// Zero or less derives it from the container's limits, as happens on first use
// when it was never set. Renders in flight keep the room they reserved.
func SetApplicationRenderBudget(n int64) {
	if n <= 0 {
		memory, cpuMillis := containerLimits(cgroupRoot)
		n = renderBudgetForLimits(memory, childrenMemory(), cpuMillis)
	}
	applicationRenderPool.Store(newRenderPool(n))
}

// childrenMemory is what the evaluation children may hold at once: one memory
// budget per child slot, as each slot runs a child of its own, and nothing
// with isolation off, when no child runs.
func childrenMemory() int64 {
	if !subproc.Enabled() {
		return 0
	}
	return int64(subproc.MaxChildren()) * subproc.DefaultLimits().Memory
}

// ApplicationRenderBudget returns the render budget in force.
func ApplicationRenderBudget() int64 { return currentRenderPool().budget }

// currentRenderPool returns the pool in force, deriving it on first use, when
// the admission evaluation flags have been applied.
func currentRenderPool() *renderPool {
	if p := applicationRenderPool.Load(); p != nil {
		return p
	}
	SetApplicationRenderBudget(0)
	return applicationRenderPool.Load()
}

// AcquireApplicationRender reserves room in the render budget for app's
// in-process admission render of af, waiting for room if the budget is taken.
// Call the returned release when the render is done. It returns
// ErrApplicationRenderBusy if no room frees up within the wait, or before
// ctx's deadline. Only the components the render renders count
// (ApplicationRenderCostFor); an Application with none takes nothing and
// never waits.
func AcquireApplicationRender(ctx context.Context, app *v1beta1.Application, af *appfile.Appfile) (func(), error) {
	cost := ApplicationRenderCostFor(app, af)
	if cost == 0 {
		return func() {}, nil
	}
	return AcquireApplicationRenderBytes(ctx, cost)
}

// AcquireApplicationRenderBytes is AcquireApplicationRender for a render of
// size bytes of parameters. A render at or under the threshold takes room in
// the small share, or free room in the large share; a larger one takes room in
// the large share, all of it if it is heavier, and so runs alone there (see
// renderPool).
func AcquireApplicationRenderBytes(ctx context.Context, size int) (func(), error) {
	pool := currentRenderPool()
	weight := renderWeight(pool, size)
	if weight <= pool.smallMax() {
		if pool.smallSem.TryAcquire(weight) {
			return func() { pool.smallSem.Release(weight) }, nil
		}
		// Borrow, never wait, in the large share.
		if pool.largeSem.TryAcquire(weight) {
			return func() { pool.largeSem.Release(weight) }, nil
		}
		return pool.waitSmall(ctx, weight)
	}
	sem := pool.largeSem
	if sem.TryAcquire(weight) {
		return func() { sem.Release(weight) }, nil
	}
	wctx, cancel := context.WithTimeout(ctx, applicationRenderWait)
	defer cancel()
	if err := sem.Acquire(wctx, weight); err != nil {
		return nil, ErrApplicationRenderBusy
	}
	return func() { sem.Release(weight) }, nil
}

// borrowPollInterval is how often a small render waiting for the small share
// tries to borrow room in the large share.
const borrowPollInterval = 50 * time.Millisecond

// waitSmall waits for weight in the small share, and meanwhile borrows it from
// the large share as soon as that has room and no large render waits there,
// so a small render is not refused while the budget has room for it.
func (p *renderPool) waitSmall(ctx context.Context, weight int64) (func(), error) {
	wctx, cancel := context.WithTimeout(ctx, applicationRenderWait)
	defer cancel()
	acquired := make(chan error, 1)
	go func() { acquired <- p.smallSem.Acquire(wctx, weight) }()
	tick := time.NewTicker(borrowPollInterval)
	defer tick.Stop()
	for {
		select {
		case err := <-acquired:
			if err != nil {
				return nil, ErrApplicationRenderBusy
			}
			return func() { p.smallSem.Release(weight) }, nil
		case <-tick.C:
			if !p.largeSem.TryAcquire(weight) {
				continue
			}
			// Stop waiting in the small share, and give back what it may
			// have granted meanwhile.
			cancel()
			if err := <-acquired; err == nil {
				p.smallSem.Release(weight)
			}
			return func() { p.largeSem.Release(weight) }, nil
		}
	}
}

// SetApplicationRenderWaitForTest sets how long a render waits for room and
// returns a function restoring the previous wait.
func SetApplicationRenderWaitForTest(d time.Duration) func() {
	prev := applicationRenderWait
	applicationRenderWait = d
	return func() { applicationRenderWait = prev }
}
