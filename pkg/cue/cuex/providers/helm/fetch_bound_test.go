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
	"bytes"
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
	"helm.sh/helm/v3/pkg/registry"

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

// waitForDetachedFetches waits until no shared chart or index fetch and no OCI pull is running
// (detachedFetches), so that a test may change a package variable they read: a fetch an earlier
// test left running after its caller stopped waiting would otherwise read it at the same time.
// Each such fetch ends within its own deadline, which tests shorten or end by closing the server.
func waitForDetachedFetches(t *testing.T) {
	t.Helper()
	require.Eventually(t, func() bool { return detachedFetches.Load() == 0 }, time.Minute, 5*time.Millisecond,
		"%d chart or index fetches are still running", detachedFetches.Load())
}

// swapForTest sets *v to n until the test ends, each time once no detached fetch could be reading
// it (waitForDetachedFetches).
func swapForTest[T any](t *testing.T, v *T, n T) {
	t.Helper()
	waitForDetachedFetches(t)
	old := *v
	*v = n
	t.Cleanup(func() {
		waitForDetachedFetches(t)
		*v = old
	})
}

func withChartMaxBytes(t *testing.T, n int64) {
	t.Helper()
	swapForTest(t, &chartMaxBytes, n)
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
		c, release := ociPullHTTPClient(context.Background(), chartMaxBytes)
		t.Cleanup(release)
		budget := c.Transport.(*ociPullBudget).budget
		require.Positive(t, budget)
	}
	InitChartFetch(MaxChartMaxBytes)
	require.Equal(t, MaxChartMaxBytes, chartMaxBytes)
}

// The shared flight is detached from its first caller's cancellation, so it needs a deadline of
// its own: a server that never finishes must not hold the flight, its goroutine and its
// connection forever once every caller has stopped waiting.
func TestChartFlightHasItsOwnDeadline(t *testing.T) {
	swapForTest(t, &chartFlightTimeout, 300*time.Millisecond)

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
	ctx, cancel := context.WithCancel(context.Background())
	swapForTest(t, &repoIndexes, newRepoIndexCache(ctx))
	t.Cleanup(cancel) // runs before the swap is undone; the cache's fetches do not use ctx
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

// Concurrent asks for one chart of one repository share a download, and the charts of one
// repository take turns: at most one index download per repository is in flight.
func TestRepoIndexFetchesTakeTurnsPerRepository(t *testing.T) {
	withFreshIndexCache(t)
	var mu sync.Mutex
	inFlight, maxInFlight := map[string]int{}, map[string]int{}
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		repo := strings.TrimSuffix(r.URL.Path, "/index.yaml")
		hits.Add(1)
		mu.Lock()
		inFlight[repo]++
		maxInFlight[repo] = max(maxInFlight[repo], inFlight[repo])
		mu.Unlock()
		defer func() { mu.Lock(); inFlight[repo]--; mu.Unlock() }()
		time.Sleep(20 * time.Millisecond)
		_, _ = w.Write([]byte("apiVersion: v1\nentries:\n  app:\n  - {name: app, version: 1.0.0, urls: [a.tgz]}\n  other:\n  - {name: other, version: 1.0.0, urls: [o.tgz]}\n"))
	}))
	t.Cleanup(srv.Close)
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		for _, chart := range []string{"app", "other", "app", "other"} {
			wg.Add(1)
			go func(i int, chart string) {
				defer wg.Done()
				_, err := repoIndexes.chartVersions(context.Background(), fmt.Sprintf("%s/r%d", srv.URL, i), &common.HTTPOption{}, chart)
				assert.NoError(t, err)
			}(i, chart)
		}
	}
	wg.Wait()
	require.Equal(t, int64(12), hits.Load(), "one download per repository and chart")
	require.Len(t, maxInFlight, 6)
	for repo, n := range maxInFlight {
		require.Equal(t, 1, n, "repository %s had index downloads in flight together", repo)
	}
	require.Zero(t, helmDownloads.inUse(), "every download released its bytes")
}

// trickleRepo serves an index that sends one byte and then nothing until the test ends or the
// client goes away (a repository trickling its index), and counts the requests.
func trickleRepo(t *testing.T) (*httptest.Server, *atomic.Int64, <-chan struct{}) {
	t.Helper()
	var hits atomic.Int64
	started := make(chan struct{}, 16)
	stop := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte("a"))
		w.(http.Flusher).Flush()
		started <- struct{}{}
		select {
		case <-stop:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(stop) }) // runs before srv.Close, which waits for the handler
	return srv, &hits, started
}

// A repository that trickles its index delays only lookups in that repository: a lookup in
// another repository, made while the slow download is in flight, completes while it still is.
func TestASlowRepositoryDoesNotDelayAnother(t *testing.T) {
	withFreshIndexCache(t)
	slow, slowHits, started := trickleRepo(t)
	healthy, healthyHits, _ := repoServer(t, 0)
	p := NewProviderWithConfig(nil)

	slowCtx, cancelSlow := context.WithCancel(context.Background())
	defer cancelSlow()
	slowDone := make(chan error, 1)
	go func() {
		_, err := p.fetchRepoChart(slowCtx, &ChartSourceParams{Source: "app", Version: "1.0.0", RepoURL: slow.URL}, "", "")
		slowDone <- err
	}()
	<-started

	// Generous: before the fix this waited for the slow download, which never ends here.
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	got, err := p.fetchRepoChart(ctx, &ChartSourceParams{Source: "app", Version: "1.0.0", RepoURL: healthy.URL}, "", "")
	require.NoError(t, err, "the healthy repository waited for the slow one")
	require.Equal(t, "/app-1.0.0.tgz", string(got))
	require.Equal(t, int64(1), healthyHits.Load())
	select {
	case err := <-slowDone:
		t.Fatalf("the slow download ended before the healthy lookup was checked: %v", err)
	default:
	}
	require.Equal(t, int64(1), slowHits.Load())
	// The slow download holds about what it has received, not the cap.
	require.LessOrEqual(t, helmDownloads.inUse(), int64(64<<10))
	cancelSlow()
	require.ErrorIs(t, <-slowDone, context.Canceled)
}

// Another chart of a repository whose index download is in flight waits for its turn, and its
// own deadline starts with that turn: the wait does not use it up.
func TestRepoIndexDeadlineStartsWithTheRepositorysTurn(t *testing.T) {
	withFreshIndexCache(t)
	swapForTest(t, &repoIndexFetchTimeout, 3*time.Second)
	// The first index request stalls until the client gives up; the others are answered at once.
	var hits atomic.Int64
	first := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) == 1 {
			close(first)
			<-r.Context().Done()
			return
		}
		_, _ = w.Write([]byte("apiVersion: v1\nentries:\n  other:\n  - {name: other, version: 2.0.0, urls: [o.tgz]}\n"))
	}))
	t.Cleanup(srv.Close)

	firstErr := make(chan error, 1)
	go func() {
		_, err := repoIndexes.chartVersions(context.Background(), srv.URL, &common.HTTPOption{}, "app")
		firstErr <- err
	}()
	<-first
	second := make(chan error, 1)
	go func() {
		_, err := repoIndexes.chartVersions(context.Background(), srv.URL, &common.HTTPOption{}, "other")
		second <- err
	}()
	// The second chart's download waits for the repository's turn instead of starting its own.
	require.Eventually(t, func() bool { return repoIndexes.repoTurns.waiting(repoTurnKey(srv.URL)) == 2 }, 30*time.Second, 5*time.Millisecond)
	require.Equal(t, int64(1), hits.Load())

	require.ErrorIs(t, <-firstErr, context.DeadlineExceeded, "the stalled download ends at its deadline")
	require.NoError(t, <-second, "the wait for the turn used up the second download's deadline")
	require.Equal(t, int64(2), hits.Load())
	require.Zero(t, repoIndexes.repoTurns.waiting(repoTurnKey(srv.URL)), "the turn is forgotten once nobody holds it")
}

// reserveDownloads takes n bytes of helmDownloads for the test and returns their release, which
// may be called more than once and is also registered with t.Cleanup, so a failed assertion
// does not leave the shared budget held for the tests after it.
func reserveDownloads(t *testing.T, n int64) func() {
	t.Helper()
	require.NoError(t, helmDownloads.Reserve(n))
	var once sync.Once
	release := func() { once.Do(func() { helmDownloads.Release(n) }) }
	t.Cleanup(release)
	return release
}

// Downloads in progress share one byte budget, twice the chart cap plus an OCI pull's metadata
// allowance: a download that would pass
// it fails at once, saying to retry, and works again once the budget has room.
func TestChartAndIndexDownloadsShareAByteBudget(t *testing.T) {
	withFreshIndexCache(t)
	withChartMaxBytes(t, 256<<10)
	require.Equal(t, int64(512<<10)+ociPullMetadataBytes, helmDownloads.limit())
	srv, _, _ := repoServer(t, 0)
	p := NewProviderWithConfig(nil)
	release := reserveDownloads(t, helmDownloads.limit())
	_, err := p.fetchRepoChart(context.Background(), &ChartSourceParams{Source: "app", Version: "1.0.0", RepoURL: srv.URL}, "", "")
	require.ErrorContains(t, err, "the Helm chart and repository index downloads in progress already hold 1572864 of the 1572864 bytes")
	require.ErrorContains(t, err, "retry shortly")
	_, err = p.fetchURLChart(context.Background(), &ChartSourceParams{Source: srv.URL + "/c.tgz"}, "", "")
	require.ErrorContains(t, err, "retry shortly")
	release()

	got, err := p.fetchRepoChart(context.Background(), &ChartSourceParams{Source: "app", Version: "1.0.0", RepoURL: srv.URL}, "", "")
	require.NoError(t, err)
	require.Equal(t, "/app-1.0.0.tgz", string(got))
	require.Zero(t, helmDownloads.inUse())
}

// An OCI pull is charged to the same budget while it runs.
func TestOCIChartPullSharesTheDownloadBudget(t *testing.T) {
	reg := newFakeOCIRegistry()
	reg.addManifest("1.0.0", reg.addBlob(registry.ConfigMediaType, chartConfig), reg.addBlob(registry.ChartLayerMediaType, bytes.Repeat([]byte("c"), 64<<10)))
	withChartMaxBytes(t, 256<<10)
	release := reserveDownloads(t, helmDownloads.limit()-16<<10)
	_, err := pullWithCap(t, reg, 256<<10)
	require.ErrorContains(t, err, "retry shortly")
	release()
	res, err := pullWithCap(t, reg, 256<<10)
	require.NoError(t, err)
	require.Len(t, res.Chart.Data, 64<<10)
}

// Index parses are bounded by the total size parsed at once: one at the cap takes the whole
// gate, smaller ones share it.
func TestRepoIndexParsesAreBoundedBySize(t *testing.T) {
	withChartMaxBytes(t, 32<<20)
	require.Equal(t, int64(repoIndexParseUnits), parseWeight(32<<20))
	require.Equal(t, int64(repoIndexParseUnits), parseWeight(64<<20))
	require.Equal(t, int64(repoIndexParseUnits/2), parseWeight(16<<20))
	require.Equal(t, int64(1), parseWeight(1))
	require.Equal(t, int64(1), parseWeight(0))
	// The cache's sweeper runs until its context ends.
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	gate := newRepoIndexCache(ctx).parses
	require.True(t, gate.TryAcquire(parseWeight(32<<20)))
	require.False(t, gate.TryAcquire(parseWeight(1)), "a parse ran beside one at the cap")
	gate.Release(parseWeight(32 << 20))
	for i := 0; i < 4; i++ {
		require.True(t, gate.TryAcquire(parseWeight(8<<20)))
	}
	require.False(t, gate.TryAcquire(parseWeight(1)))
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
	swapForTest(t, &repoIndexCacheMaxBytes, 256<<10)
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
