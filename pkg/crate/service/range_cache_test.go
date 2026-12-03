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

package service

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Concurrent callers naming one range list the registry once and share the answer.
func TestRangeCacheResolvesAMissOnceForConcurrentCallers(t *testing.T) {
	c := newRangeCache(time.Now)
	var joined sync.WaitGroup
	joined.Add(8)
	c.joined = joined.Done
	var lists atomic.Int32
	release := make(chan struct{})
	resolve := func(context.Context) (string, error) {
		lists.Add(1)
		<-release
		return "1.2.0", nil
	}
	var wg sync.WaitGroup
	got := make([]string, 8)
	for i := range got {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			v, err := c.resolve(context.Background(), "kit|^1", resolve)
			assert.NoError(t, err)
			got[i] = v
		}(i)
	}
	// Every caller has joined the one listing in flight before it returns.
	joined.Wait()
	close(release)
	wg.Wait()
	assert.Equal(t, int32(1), lists.Load())
	for _, v := range got {
		assert.Equal(t, "1.2.0", v)
	}
}

// A caller that gives up returns at once, and the listing it shares carries on for the others.
func TestRangeCacheCancelledCallerLeavesTheSharedListingRunning(t *testing.T) {
	c := newRangeCache(time.Now)
	var joined sync.WaitGroup
	joined.Add(2)
	c.joined = joined.Done
	release := make(chan struct{})
	listErr := make(chan error, 1)
	resolve := func(ctx context.Context) (string, error) {
		<-release
		listErr <- ctx.Err()
		return "1.2.0", nil
	}
	first, cancelFirst := context.WithCancel(context.Background())
	firstErr := make(chan error, 1)
	go func() {
		_, err := c.resolve(first, "kit|^1", resolve)
		firstErr <- err
	}()
	second := make(chan string, 1)
	go func() {
		v, err := c.resolve(context.Background(), "kit|^1", resolve)
		assert.NoError(t, err)
		second <- v
	}()
	joined.Wait()

	cancelFirst()
	select {
	case err := <-firstErr:
		assert.ErrorIs(t, err, context.Canceled)
	case <-time.After(5 * time.Second):
		t.Fatal("the cancelled caller is still waiting on the listing")
	}

	close(release)
	assert.NoError(t, <-listErr, "the listing runs apart from the caller that started it")
	assert.Equal(t, "1.2.0", <-second)
}

// The interval a resolved range is kept for starts when the listing returns, not when it began.
func TestRangeCacheStampsAnEntryWhenItsListingReturns(t *testing.T) {
	start := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	now := start
	c := newRangeCache(func() time.Time { return now })
	_, err := c.resolve(context.Background(), "kit|^1", func(context.Context) (string, error) {
		now = now.Add(5 * time.Minute)
		return "1.2.0", nil
	})
	require.NoError(t, err)

	now = start.Add(RangeResolveInterval + time.Minute)
	lists := 0
	v, err := c.resolve(context.Background(), "kit|^1", func(context.Context) (string, error) {
		lists++
		return "1.3.0", nil
	})
	require.NoError(t, err)
	assert.Equal(t, "1.2.0", v)
	assert.Equal(t, 0, lists, "the entry was stamped when its listing returned, six minutes ago")
}
