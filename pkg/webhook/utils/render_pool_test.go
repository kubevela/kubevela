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
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestApplicationRenderPool(t *testing.T) {
	restore := SetApplicationRenderWaitForTest(100 * time.Millisecond)
	t.Cleanup(restore)
	SetApplicationRenderBudget(DefaultApplicationRenderBudget)
	ctx := context.Background()

	t.Run("many small renders run together", func(t *testing.T) {
		var releases []func()
		defer releaseAll(&releases)
		for i := 0; i < DefaultApplicationRenderBudget/(4<<10); i++ {
			release, err := AcquireApplicationRenderBytes(ctx, 4<<10)
			require.NoError(t, err)
			releases = append(releases, release)
		}
	})

	t.Run("a render weighs at least minApplicationRenderWeight", func(t *testing.T) {
		var releases []func()
		defer releaseAll(&releases)
		for i := 0; i < DefaultApplicationRenderBudget/minApplicationRenderWeight; i++ {
			release, err := AcquireApplicationRenderBytes(ctx, 0)
			require.NoError(t, err)
			releases = append(releases, release)
		}
		_, err := AcquireApplicationRenderBytes(ctx, 0)
		require.ErrorIs(t, err, ErrApplicationRenderBusy, "empty Applications still count")
	})

	t.Run("a full budget refuses after the wait, and admits once released", func(t *testing.T) {
		release := fillRenderBudget(t)
		start := time.Now()
		_, err := AcquireApplicationRenderBytes(ctx, 1)
		require.True(t, errors.Is(err, ErrApplicationRenderBusy))
		require.GreaterOrEqual(t, time.Since(start), 100*time.Millisecond)
		require.Less(t, time.Since(start), time.Second)

		var wg sync.WaitGroup
		wg.Add(1)
		var waited error
		go func() {
			defer wg.Done()
			var r func()
			r, waited = AcquireApplicationRenderBytes(ctx, 1)
			if waited == nil {
				r()
			}
		}()
		time.Sleep(20 * time.Millisecond)
		release()
		wg.Wait()
		require.NoError(t, waited)
	})

	// One tenant's large Application must not hold up everyone's small ones:
	// a render over the threshold takes at most the large share, and the rest
	// stays for renders at or under the threshold.
	t.Run("a render larger than the budget leaves room for small ones", func(t *testing.T) {
		release, err := AcquireApplicationRenderBytes(ctx, 10*DefaultApplicationRenderBudget)
		require.NoError(t, err)
		defer release()
		start := time.Now()
		small, err := AcquireApplicationRenderBytes(ctx, 1<<10)
		require.NoError(t, err, "a 1KiB render waited for an oversized one")
		require.Less(t, time.Since(start), 50*time.Millisecond)
		small()
		// Up to the reserve, in renders at the threshold.
		var smalls []func()
		defer releaseAll(&smalls)
		for i := 0; i < DefaultApplicationRenderBudget/2/DefaultApplicationEvalThreshold; i++ {
			r, err := AcquireApplicationRenderBytes(ctx, DefaultApplicationEvalThreshold)
			require.NoError(t, err, "render %d at the threshold", i)
			smalls = append(smalls, r)
		}
		// A second large render waits for the first.
		_, err = AcquireApplicationRenderBytes(ctx, DefaultApplicationEvalThreshold+1)
		require.ErrorIs(t, err, ErrApplicationRenderBusy)
	})

	t.Run("in-flight weight never passes the budget", func(t *testing.T) {
		var releases []func()
		defer releaseAll(&releases)
		var held int64
		for _, size := range []int{10 * DefaultApplicationRenderBudget, DefaultApplicationEvalThreshold + 1, 4 << 10, 1 << 10, DefaultApplicationEvalThreshold} {
			for {
				r, err := AcquireApplicationRenderBytes(ctx, size)
				if err != nil {
					break
				}
				releases = append(releases, r)
				held += renderWeight(currentRenderPool(), size)
			}
		}
		require.LessOrEqual(t, held, int64(DefaultApplicationRenderBudget))
		p := currentRenderPool()
		require.Equal(t, p.budget, p.small+p.large, "the shares add up to the budget")
	})

	// Small renders borrow free room from the large share only while no large
	// render waits for it, so a stream of small ones cannot keep a large one
	// out for ever.
	t.Run("a waiting large render is not starved by small ones", func(t *testing.T) {
		restore := SetApplicationRenderWaitForTest(2 * time.Second)
		defer restore()
		// The small share is full, so every small render below has to borrow.
		holdSmallShare(t)
		// A large render holds part of the large share; the rest is free.
		release, err := AcquireApplicationRenderBytes(ctx, DefaultApplicationEvalThreshold+1)
		require.NoError(t, err)
		first := sync.OnceFunc(release)
		defer first()
		var borrowed atomic.Int64
		stop := make(chan struct{})
		streamCtx, cancelStream := context.WithCancel(ctx)
		var wg sync.WaitGroup
		defer func() {
			close(stop)
			cancelStream()
			wg.Wait()
		}()
		for i := 0; i < 4; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for {
					select {
					case <-stop:
						return
					default:
					}
					if r, err := AcquireApplicationRenderBytes(streamCtx, 8<<10); err == nil {
						borrowed.Add(1)
						time.Sleep(time.Millisecond)
						r()
					}
				}
			}()
		}
		waitUntil(t, func() bool { return borrowed.Load() > 0 }, "the small renders never borrowed from the large share")
		// A render heavier than the large share now waits for all of it, while
		// the small ones keep coming.
		got := make(chan error, 1)
		go func() {
			r, err := AcquireApplicationRenderBytes(ctx, 10*DefaultApplicationRenderBudget)
			if err == nil {
				defer r()
			}
			got <- err
		}()
		time.Sleep(20 * time.Millisecond)
		first()
		select {
		case err := <-got:
			require.NoError(t, err)
		case <-time.After(5 * time.Second):
			t.Fatal("the waiting large render never got in")
		}
	})

	// A small render waiting for the small share takes room the large share
	// frees, once no large render waits there.
	t.Run("a waiting small render borrows room the large share frees", func(t *testing.T) {
		restore := SetApplicationRenderWaitForTest(2 * time.Second)
		defer restore()
		holdSmallShare(t)
		// The large share is taken, and a large render waits for it, so the
		// small render can neither take nor borrow room and has to wait.
		release, err := AcquireApplicationRenderBytes(ctx, 10*DefaultApplicationRenderBudget)
		require.NoError(t, err)
		first := sync.OnceFunc(release)
		defer first()
		large := make(chan func(), 1)
		go func() {
			r, err := AcquireApplicationRenderBytes(ctx, DefaultApplicationEvalThreshold+1)
			if err != nil {
				r = func() {}
			}
			large <- r
		}()
		time.Sleep(20 * time.Millisecond)
		small := make(chan error, 1)
		go func() {
			r, err := AcquireApplicationRenderBytes(ctx, 4<<10)
			if err == nil {
				r()
			}
			small <- err
		}()
		time.Sleep(20 * time.Millisecond)
		// The large waiter gets in and leaves room in the large share.
		first()
		defer (<-large)()
		require.NoError(t, <-small, "the small render was refused while the large share had room")
	})

	t.Run("an earlier deadline shortens the wait", func(t *testing.T) {
		restore := SetApplicationRenderWaitForTest(5 * time.Second)
		defer restore()
		release := fillRenderBudget(t)
		defer release()
		dctx, cancel := context.WithTimeout(ctx, 150*time.Millisecond)
		defer cancel()
		start := time.Now()
		_, err := AcquireApplicationRenderBytes(dctx, 1)
		require.ErrorIs(t, err, ErrApplicationRenderBusy)
		require.Less(t, time.Since(start), time.Second)
	})
}

// releaseAll releases every reservation in *releases. Deferred, it runs even
// when an assertion stops the test, so a failure does not leave the global
// pool full for the tests after it.
func releaseAll(releases *[]func()) {
	for _, r := range *releases {
		r()
	}
	*releases = nil
}

// fillRenderBudget takes the whole render budget in small renders and returns
// a function releasing them.
func fillRenderBudget(t *testing.T) func() {
	t.Helper()
	var releases []func()
	var once sync.Once
	release := func() { once.Do(func() { releaseAll(&releases) }) }
	t.Cleanup(release)
	for i := int64(0); i < ApplicationRenderBudget()/(4<<10); i++ {
		r, err := AcquireApplicationRenderBytes(context.Background(), 4<<10)
		require.NoError(t, err)
		releases = append(releases, r)
	}
	return release
}

// holdSmallShare takes the whole small share, in renders at the threshold or
// under it, until the test ends.
func holdSmallShare(t *testing.T) {
	t.Helper()
	p := currentRenderPool()
	var releases []func()
	t.Cleanup(func() { releaseAll(&releases) })
	for left := p.small; left > 0; {
		w := p.smallMax()
		if w > left {
			w = left
		}
		require.True(t, p.smallSem.TryAcquire(w), "the small share is not free")
		releases = append(releases, func() { p.smallSem.Release(w) })
		left -= w
	}
}

func waitUntil(t *testing.T, cond func() bool, msg string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal(msg)
		}
		time.Sleep(time.Millisecond)
	}
}
