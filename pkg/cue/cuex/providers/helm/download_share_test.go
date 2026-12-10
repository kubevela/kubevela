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
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"helm.sh/helm/v3/pkg/registry"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/auth"
)

// stallingIndexServer serves an index.yaml that declares declared bytes, sends sent of them
// and then nothing until the test ends (a repository trickling a large index), under any path
// prefix. stop ends the stalled responses; it may be called more than once.
func stallingIndexServer(t *testing.T, declared, sent int) (srv *httptest.Server, stop func()) {
	t.Helper()
	stopped := make(chan struct{})
	stop = sync.OnceFunc(func() { close(stopped) })
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(declared))
		_, _ = w.Write([]byte(strings.Repeat("x", sent)))
		w.(http.Flusher).Flush()
		select {
		case <-stopped:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(stop) // runs before srv.Close, which waits for the handler
	return srv, stop
}

// sizedIndexServer serves, under any path prefix, an index.yaml of about size bytes with a
// Content-Length, listing chart "app" at 1.0.0, and the archives as their path.
func sizedIndexServer(t *testing.T, size int) *httptest.Server {
	t.Helper()
	head := "apiVersion: v1\nentries:\n  app:\n  - name: app\n    version: 1.0.0\n    urls: [app-1.0.0.tgz]\n    description: "
	index := head + strings.Repeat("d", max(size-len(head)-1, 0)) + "\n"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/index.yaml") {
			w.Header().Set("Content-Length", strconv.Itoa(len(index)))
			_, _ = w.Write([]byte(index))
			return
		}
		_, _ = w.Write([]byte(r.URL.Path))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// One namespace's stalled downloads hold at most its share of the download budget, so another
// namespace's index download still fits. This is the reported case scaled down: team-a's three
// repositories declare a large index, send part of it and stall; team-b then fetches an index
// of its own. Before the share, team-a held three buffers (1.5 MiB of the 2 MiB budget here) and
// team-b was refused until team-a's downloads timed out.
func TestOneNamespaceCannotHoldTheWholeDownloadBudget(t *testing.T) {
	withFreshIndexCache(t)
	withChartMaxBytes(t, 1<<20)
	require.Zero(t, helmDownloads.inUse())
	const declared, sent, buffer = 900 << 10, 300 << 10, 512 << 10
	stalled, stopStalled := stallingIndexServer(t, declared, sent)
	p := NewProviderWithConfig(nil)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	const attempts = 3
	var failed atomic.Int32
	done := make(chan error, attempts)
	for i := range attempts {
		go func() {
			_, err := p.fetchRepoChart(ctx, &ChartSourceParams{Source: "app", Version: "1.0.0", RepoURL: fmt.Sprintf("%s/r%d", stalled.URL, i)}, "team-a", "team-a")
			if err != nil && ctx.Err() == nil {
				failed.Add(1)
			}
			done <- err
		}()
	}
	// Each team-a download that is still running holds a buffer of 512 KiB (it grew to it once
	// 256 KiB had come); the rest have failed and hold nothing. Counted in bytes, not time.
	require.Eventually(t, func() bool {
		return helmDownloads.inUse() == int64(attempts-int(failed.Load()))*buffer
	}, 30*time.Second, 5*time.Millisecond, "team-a's downloads did not settle: %d bytes held, %d failed", helmDownloads.inUse(), failed.Load())
	require.LessOrEqual(t, helmDownloads.inUseBy("team-a"), helmDownloads.namespaceLimit(), "team-a holds more than one namespace's share")
	require.Positive(t, failed.Load(), "every team-a download kept its buffer")

	// A 400 KiB index for team-b: its last growth holds 656 KiB for a moment.
	healthy := sizedIndexServer(t, 400<<10)
	got, err := p.fetchRepoChart(context.Background(), &ChartSourceParams{Source: "app", Version: "1.0.0", RepoURL: healthy.URL}, "team-b", "team-b")
	require.NoError(t, err, "team-a's stalled downloads refused team-b's index")
	require.Equal(t, "/app-1.0.0.tgz", string(got))
	require.Zero(t, helmDownloads.inUseBy("team-b"))

	// The shared index downloads run on after their callers stop waiting; they end with the
	// responses.
	cancel()
	for range attempts {
		<-done
	}
	stopStalled()
	require.Eventually(t, func() bool { return helmDownloads.inUse() == 0 }, 30*time.Second, 5*time.Millisecond)
}

// A namespace's share is checked against what its downloads hold once a buffer has grown, so one
// download at the cap fits in a namespace's share, while a second refused for the namespace says
// so and holds nothing; the namespace's entry goes once it holds nothing.
func TestDownloadShareOfANamespace(t *testing.T) {
	withChartMaxBytes(t, 1<<20)
	require.Equal(t, int64(1<<20), helmDownloads.namespaceLimit())
	a := helmDownloads.forNamespace("team-a")

	// One download growing to the cap: 512 KiB held, then 1 MiB reserved beside it while it is copied.
	require.NoError(t, a.Reserve(512<<10))
	require.NoError(t, a.Grow(512<<10, 1<<20))
	a.Release(512 << 10)
	require.Equal(t, int64(1<<20), helmDownloads.inUseBy("team-a"))

	// The namespace's share is full: another download of it is refused, the other namespaces' is not.
	err := a.Reserve(32 << 10)
	require.ErrorContains(t, err, `the Helm chart and repository index downloads of namespace "team-a" in progress already hold 1048576 of the 1048576 bytes one namespace may hold`)
	require.ErrorContains(t, err, "retry shortly")
	require.Equal(t, int64(1<<20), helmDownloads.inUse(), "a refused reservation was kept")
	b := helmDownloads.forNamespace("team-b")
	require.NoError(t, b.Reserve(32<<10))
	b.Release(32 << 10)

	// A growth that would leave the namespace over its share once copied is refused too.
	a.Release(1 << 20)
	require.NoError(t, a.Reserve(600<<10))
	require.NoError(t, a.Reserve(256<<10))
	require.ErrorContains(t, a.Grow(256<<10, 512<<10), `namespace "team-a"`)
	a.Release(600<<10 + 256<<10)

	// An OCI pull may hold the cap plus its metadata allowance, the namespace's other downloads
	// still only the cap.
	o := helmDownloads.forOCIPull("team-a")
	require.NoError(t, o.Reserve(1<<20+ociPullMetadataBytes))
	require.ErrorContains(t, o.Reserve(1), "already hold 2097152 of the 2097152 bytes one namespace may hold")
	require.ErrorContains(t, a.Reserve(1), "already hold 2097152 of the 1048576 bytes one namespace may hold")
	o.Release(1<<20 + ociPullMetadataBytes)

	// The shared budget still bounds every namespace together, the copy included.
	require.NoError(t, b.Reserve(1<<20))
	c := helmDownloads.forNamespace("team-c")
	require.NoError(t, c.Reserve(512<<10))
	require.NoError(t, c.Grow(512<<10, 1<<20))
	d := helmDownloads.forOCIPull("team-d")
	require.NoError(t, d.Reserve(512<<10))
	require.ErrorContains(t, d.Reserve(1), "already hold 3145728 of the 3145728 bytes they may hold together")
	d.Release(512 << 10)
	c.Release(512<<10 + 1<<20)
	b.Release(1 << 20)

	require.Zero(t, helmDownloads.inUse())
	helmDownloads.mu.Lock()
	defer helmDownloads.mu.Unlock()
	require.Empty(t, helmDownloads.byNamespace, "namespaces holding nothing are still kept")
}

// A download is charged to the Application's namespace as the controller or webhook recorded
// it, then to the one the template names, then to the release's (a CLI render records nothing).
func TestDownloadNamespace(t *testing.T) {
	recorded := auth.WithApplicationIdentity(context.Background(),
		&v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: "team-a"}})
	require.Equal(t, "team-a", downloadNamespace(recorded, "", "elsewhere"))
	require.Equal(t, "team-a", downloadNamespace(context.Background(), "team-a", "elsewhere"))
	require.Equal(t, "elsewhere", downloadNamespace(context.Background(), "", "elsewhere"))
	// The namespace travels on the context, so a shared index download started for team-a is
	// charged to team-a.
	require.Equal(t, "team-a", downloadNamespaceOf(withDownloadNamespace(context.Background(), "team-a")))
	require.Equal(t, "", downloadNamespaceOf(context.Background()))
}

// Releasing nothing (an OCI pull that ended before it read a byte) on a budget no namespace has
// been charged to yet leaves it as it was.
func TestReleasingNothingOnAFreshDownloadBudget(t *testing.T) {
	b := &downloadBudget{}
	require.NotPanics(t, func() { b.forNamespace("team-a").Release(0) })
	require.Zero(t, b.inUse())
	require.Empty(t, b.byNamespace, "releasing nothing added a namespace")

	// The same through a pull's own release, on the budget the pulls share.
	ctx, cancel := context.WithCancel(withDownloadNamespace(context.Background(), "team-never-read"))
	defer cancel()
	_, release := ociPullHTTPClient(ctx, 1<<20)
	require.NotPanics(t, release)
	require.Zero(t, helmDownloads.inUseBy("team-never-read"))
}

// A pull of a chart at the cap reads its manifest and config on top of the chart, as the pull's
// own budget allows (ociPullMetadataBytes), and fits in one namespace's share of the download
// budget, which used to be the cap alone.
func TestOCIChartPullAtTheCapFitsANamespaceShare(t *testing.T) {
	const capBytes = 256 << 10
	withChartMaxBytes(t, capBytes)
	reg := newFakeOCIRegistry()
	chart := bytes.Repeat([]byte("c"), capBytes)
	reg.addManifest("1.0.0", reg.addBlob(registry.ConfigMediaType, chartConfig), reg.addBlob(registry.ChartLayerMediaType, chart))
	res, err := pullWithCap(t, reg, capBytes)
	require.NoError(t, err)
	require.Equal(t, chart, res.Chart.Data)
}
