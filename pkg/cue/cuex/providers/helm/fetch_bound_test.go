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

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/oam-dev/kubevela/pkg/utils/common"
)

func endlessChartServer(t *testing.T) *httptest.Server {
	t.Helper()
	chunk := []byte(strings.Repeat("x", 32<<10))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for {
			if r.Context().Err() != nil {
				return
			}
			if _, err := w.Write(chunk); err != nil {
				return
			}
			w.(http.Flusher).Flush()
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func withChartMaxBytes(t *testing.T, n int64) {
	t.Helper()
	old := chartMaxBytes
	chartMaxBytes = n
	t.Cleanup(func() { chartMaxBytes = old })
}

func TestFetchURLChartCapsAnEndlessBody(t *testing.T) {
	withChartMaxBytes(t, 256<<10)
	srv := endlessChartServer(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	_, err := NewProviderWithConfig(nil).fetchURLChart(ctx, &ChartSourceParams{Source: srv.URL + "/endless.tgz"}, "", "")
	require.ErrorContains(t, err, fmt.Sprintf("exceeds the %d-byte limit", 256<<10))
	require.NoError(t, ctx.Err())
}

func TestFetchRepoChartCapsAnEndlessIndex(t *testing.T) {
	withChartMaxBytes(t, 256<<10)
	srv := endlessChartServer(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	_, err := NewProviderWithConfig(nil).fetchRepoChart(ctx, &ChartSourceParams{Source: "app", Version: "1.0.0", RepoURL: srv.URL}, "", "")
	require.ErrorContains(t, err, "failed to fetch repository index")
	require.ErrorContains(t, err, fmt.Sprintf("exceeds the %d-byte limit", 256<<10))
	require.NoError(t, ctx.Err())
}

func TestInitChartFetchFallsBackToTheDefault(t *testing.T) {
	withChartMaxBytes(t, chartMaxBytes)
	InitChartFetch(0)
	require.Equal(t, DefaultChartMaxBytes, chartMaxBytes)
	InitChartFetch(-1)
	require.Equal(t, DefaultChartMaxBytes, chartMaxBytes)
	InitChartFetch(1 << 20)
	require.Equal(t, int64(1<<20), chartMaxBytes)
}

// A value too large to be meant is capped, so the OCI pull budget (the cap plus
// ociPullMetadataBytes) cannot overflow and fail every pull.
func TestInitChartFetchCapsAHugeValue(t *testing.T) {
	withChartMaxBytes(t, chartMaxBytes)
	for _, v := range []int64{math.MaxInt64, math.MaxInt64 - ociPullMetadataBytes + 1, MaxChartMaxBytes + 1} {
		InitChartFetch(v)
		require.Equal(t, MaxChartMaxBytes, chartMaxBytes)
		budget := ociPullHTTPClient(context.Background(), chartMaxBytes).Transport.(*ociPullBudget).budget
		require.Positive(t, budget)
	}
	InitChartFetch(MaxChartMaxBytes)
	require.Equal(t, MaxChartMaxBytes, chartMaxBytes)
}

// The shared flight is detached from its first caller's cancellation, so it needs a deadline of
// its own: a server that never finishes must not hold the flight, its goroutine and its
// connection forever once every caller has stopped waiting.
func TestChartFlightHasItsOwnDeadline(t *testing.T) {
	old := chartFlightTimeout
	chartFlightTimeout = 300 * time.Millisecond
	t.Cleanup(func() { chartFlightTimeout = old })

	released := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("a"))
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
			close(released)
		case <-time.After(30 * time.Second):
		}
	}))
	defer srv.Close()

	callerCtx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err := NewProviderWithConfig(nil).fetchChart(callerCtx, &ChartSourceParams{Source: srv.URL + "/stall.tgz", Version: "1.0.0"}, nil, "", "")
	require.ErrorIs(t, err, context.DeadlineExceeded)

	select {
	case <-released:
	case <-time.After(10 * time.Second):
		t.Fatal("the chart flight kept its connection open past its deadline")
	}
}

const wantChartMaxBytesHint = "(raise --helm-chart-max-bytes / helmChart.maxBytes)"

// An over-cap chart or index says which setting raises the cap.
func TestOverCapChartAndIndexErrorsNameTheSetting(t *testing.T) {
	withChartMaxBytes(t, 256<<10)
	srv := endlessChartServer(t)
	// A deadline, so a cap regression fails here rather than waiting for chartHTTPFetchTimeout.
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_, err := NewProviderWithConfig(nil).fetchURLChart(ctx, &ChartSourceParams{Source: srv.URL + "/endless.tgz"}, "", "")
	require.ErrorContains(t, err, wantChartMaxBytesHint)
	_, err = NewProviderWithConfig(nil).fetchRepoChart(ctx, &ChartSourceParams{Source: "app", Version: "1.0.0", RepoURL: srv.URL + "/endless"}, "", "")
	require.ErrorContains(t, err, wantChartMaxBytesHint)
	require.NoError(t, ctx.Err())
}

// A chart of exactly chartMaxBytes is accepted; one byte more is refused.
func TestChartAtTheCapIsAccepted(t *testing.T) {
	withChartMaxBytes(t, 64<<10)
	body := strings.Repeat("c", 64<<10)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/over.tgz" {
			_, _ = w.Write([]byte(body + "c"))
			return
		}
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()
	got, err := NewProviderWithConfig(nil).fetchURLChart(context.Background(), &ChartSourceParams{Source: srv.URL + "/exact.tgz"}, "", "")
	require.NoError(t, err)
	require.Len(t, got, 64<<10)
	_, err = NewProviderWithConfig(nil).fetchURLChart(context.Background(), &ChartSourceParams{Source: srv.URL + "/over.tgz"}, "", "")
	require.ErrorContains(t, err, fmt.Sprintf("exceeds the %d-byte limit", 64<<10))
}

// repoServer serves an index.yaml listing chart "app" at 1.0.0 and 1.1.0 (and "other" at 2.0.0)
// under any path prefix, the archives as their version string, and counts index requests. Each
// index request waits for delay, so concurrent ones overlap.
func repoServer(t *testing.T, delay time.Duration) (*httptest.Server, *atomic.Int64, *atomic.Int64) {
	t.Helper()
	var hits, inFlight, maxInFlight atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/index.yaml") {
			hits.Add(1)
			n := inFlight.Add(1)
			defer inFlight.Add(-1)
			for {
				m := maxInFlight.Load()
				if n <= m || maxInFlight.CompareAndSwap(m, n) {
					break
				}
			}
			time.Sleep(delay)
			_, _ = w.Write([]byte(`apiVersion: v1
entries:
  app:
  - name: app
    version: 1.0.0
    urls: [app-1.0.0.tgz]
  - name: app
    version: 1.1.0
    urls: [app-1.1.0.tgz]
  other:
  - name: other
    version: 2.0.0
    urls: [other-2.0.0.tgz]
`))
			return
		}
		_, _ = w.Write([]byte(r.URL.Path))
	}))
	t.Cleanup(srv.Close)
	return srv, &hits, &maxInFlight
}

func withFreshIndexCache(t *testing.T) {
	t.Helper()
	old := repoIndexes
	ctx, cancel := context.WithCancel(context.Background())
	repoIndexes = newRepoIndexCache(ctx)
	t.Cleanup(func() { cancel(); repoIndexes = old })
}

// Within the TTL, charts of one repository and credentials resolve against the chart's entries
// fetched once; other credentials, or the TTL passing, fetch the index again.
func TestRepoIndexEntriesAreCachedBriefly(t *testing.T) {
	withFreshIndexCache(t)
	srv, hits, _ := repoServer(t, 0)
	p := NewProviderWithConfig(nil)
	ctx := context.Background()
	got, err := p.fetchRepoChart(ctx, &ChartSourceParams{Source: "app", Version: "1.0.0", RepoURL: srv.URL}, "", "")
	require.NoError(t, err)
	require.Equal(t, "/app-1.0.0.tgz", string(got))
	got, err = p.fetchRepoChart(ctx, &ChartSourceParams{Source: "app", Version: "1.1.0", RepoURL: srv.URL}, "", "")
	require.NoError(t, err)
	require.Equal(t, "/app-1.1.0.tgz", string(got))
	require.Equal(t, int64(1), hits.Load(), "the second version resolves from the cached entries")

	// Only the requested chart's entries are kept: another chart fetches the index.
	_, err = p.fetchRepoChart(ctx, &ChartSourceParams{Source: "other", Version: "2.0.0", RepoURL: srv.URL}, "", "")
	require.NoError(t, err)
	require.Equal(t, int64(2), hits.Load())

	// Other credentials do not share the entry.
	key := repoIndexKey(srv.URL, &common.HTTPOption{Username: "u", Password: "p"}, "app")
	require.NotEqual(t, repoIndexKey(srv.URL, &common.HTTPOption{}, "app"), key)
	require.NotEqual(t, repoIndexKey(srv.URL, &common.HTTPOption{Username: "u", Password: "q"}, "app"), key)
	_, err = repoIndexes.chartVersions(ctx, srv.URL, &common.HTTPOption{Username: "u", Password: "p"}, "app")
	require.NoError(t, err)
	require.Equal(t, int64(3), hits.Load(), "a lookup with other credentials misses the cache")

	// Past the TTL the index is fetched again.
	repoIndexes.now = func() time.Time { return time.Now().Add(repoIndexTTL + time.Second) }
	_, err = p.fetchRepoChart(ctx, &ChartSourceParams{Source: "app", Version: "1.0.0", RepoURL: srv.URL}, "", "")
	require.NoError(t, err)
	require.Equal(t, int64(4), hits.Load())

	// A version the cached entries lack is reported as before.
	_, err = p.fetchRepoChart(ctx, &ChartSourceParams{Source: "app", Version: "9.9.9", RepoURL: srv.URL}, "", "")
	require.ErrorContains(t, err, `version "9.9.9" of chart app not found`)
}

// At most repoIndexConcurrency index downloads and parses run at once, however many distinct
// repositories are asked for together; concurrent asks for the same one share a download.
func TestRepoIndexFetchesAreBounded(t *testing.T) {
	withFreshIndexCache(t)
	srv, hits, maxInFlight := repoServer(t, 100*time.Millisecond)
	p := NewProviderWithConfig(nil)
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		for j := 0; j < 3; j++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				_, err := p.fetchRepoChart(context.Background(), &ChartSourceParams{Source: "app", Version: "1.0.0", RepoURL: fmt.Sprintf("%s/r%d", srv.URL, i)}, "", "")
				assert.NoError(t, err)
			}(i)
		}
	}
	wg.Wait()
	require.LessOrEqual(t, maxInFlight.Load(), int64(repoIndexConcurrency))
	require.Equal(t, int64(6), hits.Load(), "one download per repository")
	// Parsing a maximal index keeps about 420 MiB live; two at once would not fit the default
	// 1Gi limit beside the chart cache.
	require.Equal(t, 1, repoIndexConcurrency)
	require.LessOrEqual(t, maxInFlight.Load(), int64(1))
}

// bigIndexServer serves, under any path prefix, an index.yaml whose chart "big" has versions
// versions with a description of descBytes each, and counts index requests.
func bigIndexServer(t *testing.T, versions, descBytes int) (*httptest.Server, *atomic.Int64) {
	t.Helper()
	var b strings.Builder
	b.WriteString("apiVersion: v1\nentries:\n  big:\n")
	desc := strings.Repeat("d", descBytes)
	for i := 0; i < versions; i++ {
		fmt.Fprintf(&b, "  - name: big\n    version: 1.0.%d\n    description: %s\n    urls: [big-1.0.%d.tgz]\n", i, desc, i)
	}
	index := b.String()
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/index.yaml") {
			hits.Add(1)
			_, _ = w.Write([]byte(index))
			return
		}
		_, _ = w.Write([]byte(r.URL.Path))
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}

// The index cache is bounded by the estimated size of what it retains, not by its entry count:
// tenant-chosen keys cannot make it hold many large version lists, and one chart's entries too
// large for it are not cached at all.
func TestRepoIndexCacheIsBoundedInBytes(t *testing.T) {
	old := repoIndexCacheMaxBytes
	repoIndexCacheMaxBytes = 256 << 10
	t.Cleanup(func() { repoIndexCacheMaxBytes = old })
	withFreshIndexCache(t)
	ctx := context.Background()

	// About 100 KiB of entries: over a quarter of the cap, so never cached.
	srv, hits := bigIndexServer(t, 50, 2<<10)
	for i := 0; i < 2; i++ {
		_, err := repoIndexes.chartVersions(ctx, srv.URL, &common.HTTPOption{}, "big")
		require.NoError(t, err)
	}
	require.Equal(t, int64(2), hits.Load(), "an entry too large for the cache is fetched again")
	require.Zero(t, repoIndexes.entries.CurrentBytes())

	// About 20 KiB each: cached, but many distinct keys keep the total within the cap.
	small, smallHits := bigIndexServer(t, 10, 2<<10)
	for i := 0; i < 40; i++ {
		_, err := repoIndexes.chartVersions(ctx, fmt.Sprintf("%s/r%d", small.URL, i), &common.HTTPOption{}, "big")
		require.NoError(t, err)
		require.LessOrEqual(t, repoIndexes.entries.CurrentBytes(), repoIndexCacheMaxBytes)
	}
	require.Positive(t, repoIndexes.entries.CurrentBytes())
	_, err := repoIndexes.chartVersions(ctx, small.URL+"/r39", &common.HTTPOption{}, "big")
	require.NoError(t, err)
	require.Equal(t, int64(40), smallHits.Load(), "the most recent entry is still cached")
}

// The shared index download does not belong to its first caller: that caller giving up does not
// fail the others waiting on it, and a waiter whose own context ends stops waiting at once.
func TestRepoIndexWaitersDoNotShareTheFirstCallersContext(t *testing.T) {
	withFreshIndexCache(t)
	requested := make(chan struct{}, 1)
	release := make(chan struct{})
	var requests atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		select {
		case requested <- struct{}{}:
		default:
		}
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		_, _ = w.Write([]byte("apiVersion: v1\nentries:\n  app:\n  - name: app\n    version: 1.0.0\n    urls: [app-1.0.0.tgz]\n"))
	}))
	t.Cleanup(srv.Close)
	var releaseOnce sync.Once
	releaseServer := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(releaseServer) // runs before srv.Close, which waits for the handler

	firstCtx, cancelFirst := context.WithCancel(context.Background())
	firstErr := make(chan error, 1)
	go func() {
		_, err := repoIndexes.chartVersions(firstCtx, srv.URL, &common.HTTPOption{}, "app")
		firstErr <- err
	}()
	<-requested

	type result struct {
		versions int
		err      error
	}
	second := make(chan result, 1)
	go func() {
		v, err := repoIndexes.chartVersions(context.Background(), srv.URL, &common.HTTPOption{}, "app")
		second <- result{len(v), err}
	}()
	waiterCtx, cancelWaiter := context.WithCancel(context.Background())
	waiterErr := make(chan error, 1)
	go func() {
		_, err := repoIndexes.chartVersions(waiterCtx, srv.URL, &common.HTTPOption{}, "app")
		waiterErr <- err
	}()

	cancelWaiter()
	select {
	case err := <-waiterErr:
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(30 * time.Second):
		t.Fatal("a cancelled waiter kept waiting for the shared download")
	}
	cancelFirst()
	select {
	case err := <-firstErr:
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(30 * time.Second):
		t.Fatal("the cancelled first caller kept waiting")
	}
	releaseServer()
	select {
	case r := <-second:
		require.NoError(t, r.err, "the first caller's cancellation failed another caller")
		require.Equal(t, 1, r.versions)
	case <-time.After(30 * time.Second):
		t.Fatal("the second caller got no result")
	}
	require.Equal(t, int64(1), requests.Load(), "every caller shares the one download")
}
