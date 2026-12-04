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

package common

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kubevela/workflow/pkg/utils/httpguard"
	"github.com/stretchr/testify/require"
)

// endlessServer streams chunk forever, until the client goes away, and counts what it sent.
func endlessServer(t *testing.T, chunk string) (*httptest.Server, *atomic.Int64) {
	t.Helper()
	var sent atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		flusher, _ := w.(http.Flusher)
		for {
			if r.Context().Err() != nil {
				return
			}
			n, err := w.Write([]byte(chunk))
			sent.Add(int64(n))
			if err != nil {
				return
			}
			if flusher != nil {
				flusher.Flush()
			}
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &sent
}

// stallingServer sends the headers and one byte, then never finishes the body.
func stallingServer(t *testing.T) *httptest.Server {
	t.Helper()
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("a"))
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	t.Cleanup(func() { close(release); srv.Close() })
	return srv
}

func withHTTPGuardBounds(t *testing.T, timeout time.Duration, maxBytes int64) {
	t.Helper()
	oldTimeout, oldBytes := httpguard.MaxRequestTimeout, httpguard.MaxResponseBytes
	httpguard.MaxRequestTimeout, httpguard.MaxResponseBytes = timeout, maxBytes
	t.Cleanup(func() { httpguard.MaxRequestTimeout, httpguard.MaxResponseBytes = oldTimeout, oldBytes })
}

func TestHTTPGetWithLimitsCapsAnEndlessBody(t *testing.T) {
	srv, _ := endlessServer(t, strings.Repeat("x", 4096))
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	_, err := HTTPGetWithLimits(ctx, srv.URL, nil, HTTPGetLimits{Timeout: 10 * time.Second, MaxBytes: 64 << 10})
	require.Error(t, err)
	require.Contains(t, err.Error(), "exceeds the 65536-byte limit")
	require.NoError(t, ctx.Err(), "the cap, not the test deadline, must stop the read")
}

func TestHTTPGetWithLimitsAcceptsABodyAtTheCap(t *testing.T) {
	body := strings.Repeat("y", 1024)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(body)) }))
	defer srv.Close()

	got, err := HTTPGetWithLimits(context.Background(), srv.URL, nil, HTTPGetLimits{Timeout: 10 * time.Second, MaxBytes: 1024})
	require.NoError(t, err)
	require.Equal(t, body, string(got))

	_, err = HTTPGetWithLimits(context.Background(), srv.URL, nil, HTTPGetLimits{Timeout: 10 * time.Second, MaxBytes: 1023})
	require.ErrorContains(t, err, "exceeds the 1023-byte limit")
}

func TestHTTPGetWithLimitsTimesOutAStalledBody(t *testing.T) {
	srv := stallingServer(t)
	start := time.Now()
	_, err := HTTPGetWithLimits(context.Background(), srv.URL, nil, HTTPGetLimits{Timeout: 300 * time.Millisecond, MaxBytes: 1 << 20})
	require.Error(t, err)
	require.Less(t, time.Since(start), 5*time.Second)
}

func TestHTTPGetWithOptionHasDefaultBounds(t *testing.T) {
	require.Positive(t, int64(DefaultHTTPGetTimeout))
	require.Positive(t, DefaultHTTPGetMaxBytes)
	srv, _ := endlessServer(t, strings.Repeat("z", 64<<10))
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	_, err := HTTPGetWithOption(ctx, srv.URL, nil)
	require.ErrorContains(t, err, fmt.Sprintf("exceeds the %d-byte limit", DefaultHTTPGetMaxBytes))
	require.NoError(t, ctx.Err())
}

func TestHTTPGetKubernetesObjectsCapsAnEndlessBody(t *testing.T) {
	// The workflow response cap does not apply to ref-objects; MaxRefObjectsResponseBytes does.
	withHTTPGuardBounds(t, 10*time.Second, 64<<10)
	// One document that never ends.
	srv, sent := endlessServer(t, "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: x\ndata:\n"+strings.Repeat("  k: v\n", 512))
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	_, err := HTTPGetKubernetesObjects(ctx, srv.URL)
	require.Error(t, err)
	require.Contains(t, err.Error(), fmt.Sprintf("exceeds the %d-byte limit", MaxRefObjectsResponseBytes))
	require.NoError(t, ctx.Err())
	// The server may have buffered some more into the socket, but nowhere near unbounded.
	require.Less(t, sent.Load(), 2*MaxRefObjectsResponseBytes)
}

// bundleServer serves one YAML document: a ConfigMap whose data pads it to about size bytes.
func bundleServer(t *testing.T, size int) *httptest.Server {
	t.Helper()
	head := "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: big\ndata:\n  blob: "
	body := head + strings.Repeat("a", size-len(head)) + "\n"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(body)) }))
	t.Cleanup(srv.Close)
	return srv
}

// A ref-objects URL names a manifest bundle, which often passes the workflow HTTP response cap
// (1 MiB by default); it has its own, larger cap.
func TestHTTPGetKubernetesObjectsAcceptsABundleOverTheWorkflowCap(t *testing.T) {
	withHTTPGuardBounds(t, 10*time.Second, 1<<20)
	objs, err := HTTPGetKubernetesObjects(context.Background(), bundleServer(t, 2<<20).URL)
	require.NoError(t, err)
	require.Len(t, objs, 1)

	_, err = HTTPGetKubernetesObjects(context.Background(), bundleServer(t, 17<<20).URL)
	require.ErrorContains(t, err, fmt.Sprintf("exceeds the %d-byte limit", MaxRefObjectsResponseBytes))
	require.Equal(t, int64(16<<20), MaxRefObjectsResponseBytes)
}

func TestHTTPGetKubernetesObjectsBoundsTheDocumentCount(t *testing.T) {
	withHTTPGuardBounds(t, 10*time.Second, 1<<20)
	doc := "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: x\n"
	docs := func(n int) string { return strings.TrimSuffix(strings.Repeat(doc+"---\n", n), "---\n") }
	many := docs(MaxKubernetesObjectsPerURL + 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(many)) }))
	defer srv.Close()

	_, err := HTTPGetKubernetesObjects(context.Background(), srv.URL)
	require.ErrorContains(t, err, fmt.Sprintf("more than %d objects", MaxKubernetesObjectsPerURL))

	exact := docs(MaxKubernetesObjectsPerURL)
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(exact)) }))
	defer srv2.Close()
	objs, err := HTTPGetKubernetesObjects(context.Background(), srv2.URL)
	require.NoError(t, err)
	require.Len(t, objs, MaxKubernetesObjectsPerURL)
}

func TestHTTPGetKubernetesObjectsTimesOut(t *testing.T) {
	withHTTPGuardBounds(t, 300*time.Millisecond, 1<<20)
	srv := stallingServer(t)
	start := time.Now()
	_, err := HTTPGetKubernetesObjects(context.Background(), srv.URL)
	require.Error(t, err)
	require.Less(t, time.Since(start), 5*time.Second)
}

// exactBundleServer serves one YAML document of exactly size bytes and counts its requests.
func exactBundleServer(t *testing.T, name string, size int) (*httptest.Server, *atomic.Int64) {
	t.Helper()
	head := "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: " + name + "\ndata:\n  blob: "
	body := head + strings.Repeat("a", size-len(head)-1) + "\n"
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}

// The ref-objects URLs of one Application share one budget: several URLs, each under the per-URL
// cap, whose sum passes MaxRefObjectsBytesPerApplication are refused, with an error naming it.
func TestRefObjectsBudgetRefusesURLsWhoseBytesTogetherExceedIt(t *testing.T) {
	withHTTPGuardBounds(t, 10*time.Second, 1<<20)
	budget := NewRefObjectsBudget()
	for i := 0; i < 2; i++ {
		srv, _ := exactBundleServer(t, fmt.Sprintf("cm-%d", i), 6<<20)
		objs, err := HTTPGetKubernetesObjectsWithBudget(context.Background(), srv.URL, budget)
		require.NoError(t, err)
		require.Len(t, objs, 1)
	}
	srv, _ := exactBundleServer(t, "cm-2", 6<<20)
	_, err := HTTPGetKubernetesObjectsWithBudget(context.Background(), srv.URL, budget)
	require.ErrorContains(t, err, fmt.Sprintf("%d bytes", MaxRefObjectsBytesPerApplication))
	require.ErrorContains(t, err, "all ref-objects URLs of one Application")
	require.Equal(t, MaxRefObjectsResponseBytes, MaxRefObjectsBytesPerApplication)
}

// The decoded object count is shared the same way.
func TestRefObjectsBudgetRefusesURLsWhoseObjectsTogetherExceedIt(t *testing.T) {
	withHTTPGuardBounds(t, 10*time.Second, 1<<20)
	docs := func(prefix string, n int) string {
		var b strings.Builder
		for i := 0; i < n; i++ {
			if i > 0 {
				b.WriteString("---\n")
			}
			fmt.Fprintf(&b, "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: %s-%d\n", prefix, i)
		}
		return b.String()
	}
	budget := NewRefObjectsBudget()
	serve := func(body string) string {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(body)) }))
		t.Cleanup(srv.Close)
		return srv.URL
	}
	objs, err := HTTPGetKubernetesObjectsWithBudget(context.Background(), serve(docs("a", 600)), budget)
	require.NoError(t, err)
	require.Len(t, objs, 600)
	// Exactly the rest of the budget is accepted.
	objs, err = HTTPGetKubernetesObjectsWithBudget(context.Background(), serve(docs("b", MaxRefObjectsPerApplication-600)), budget)
	require.NoError(t, err)
	require.Len(t, objs, MaxRefObjectsPerApplication-600)
	_, err = HTTPGetKubernetesObjectsWithBudget(context.Background(), serve(docs("c", 1)), budget)
	require.ErrorContains(t, err, fmt.Sprintf("more than %d objects", MaxRefObjectsPerApplication))
	require.ErrorContains(t, err, "all ref-objects URLs of one Application")
	require.Equal(t, MaxKubernetesObjectsPerURL, MaxRefObjectsPerApplication)
}

// A single URL of exactly MaxRefObjectsResponseBytes is accepted under the budget; one byte more
// is refused.
func TestRefObjectsBudgetAcceptsOneURLAtTheCap(t *testing.T) {
	withHTTPGuardBounds(t, 10*time.Second, 1<<20)
	srv, _ := exactBundleServer(t, "exact", int(MaxRefObjectsResponseBytes))
	objs, err := HTTPGetKubernetesObjectsWithBudget(context.Background(), srv.URL, NewRefObjectsBudget())
	require.NoError(t, err)
	require.Len(t, objs, 1)

	over, _ := exactBundleServer(t, "over", int(MaxRefObjectsResponseBytes)+1)
	_, err = HTTPGetKubernetesObjectsWithBudget(context.Background(), over.URL, NewRefObjectsBudget())
	require.ErrorContains(t, err, fmt.Sprintf("exceeds the %d-byte limit", MaxRefObjectsResponseBytes))
}

// With a Content-Length within the cap, the body is read into one buffer of that size rather than
// one grown by doubling; a body without one is read as before.
func TestHTTPGetWithLimitsPresizesFromContentLength(t *testing.T) {
	const size = 8 << 20
	body := strings.Repeat("p", size)
	raw := []byte(body) // converted once, so the server allocates nothing per request
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/chunked" {
			w.(http.Flusher).Flush() // headers first, so no Content-Length
		} else {
			w.Header().Set("Content-Length", fmt.Sprint(size))
		}
		_, _ = w.Write(raw)
	}))
	defer srv.Close()
	limits := HTTPGetLimits{Timeout: 10 * time.Second, MaxBytes: size}

	var got []byte
	var err error
	allocated := allocatedDuring(func() { got, err = HTTPGetWithLimits(context.Background(), srv.URL+"/sized", nil, limits) })
	require.NoError(t, err)
	require.Equal(t, body, string(got))
	require.Less(t, allocated, uint64(size*3/2), "one buffer of the declared size")

	got, err = HTTPGetWithLimits(context.Background(), srv.URL+"/chunked", nil, limits)
	require.NoError(t, err)
	require.Equal(t, body, string(got))

	_, err = HTTPGetWithLimits(context.Background(), srv.URL+"/sized", nil, HTTPGetLimits{Timeout: 10 * time.Second, MaxBytes: size - 1})
	require.ErrorContains(t, err, fmt.Sprintf("exceeds the %d-byte limit", size-1))
}

// A declared Content-Length alone does not reserve the cap: a server that declares the cap and
// sends a few bytes makes the client allocate far less than the cap, not a buffer of it.
func TestHTTPGetWithLimitsDoesNotTrustADeclaredLengthUpFront(t *testing.T) {
	const size = 64 << 20
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", fmt.Sprint(size))
		_, _ = w.Write([]byte("0123456789"))
	}))
	defer srv.Close()
	limits := HTTPGetLimits{Timeout: 10 * time.Second, MaxBytes: size}
	var err error
	allocated := allocatedDuring(func() { _, err = HTTPGetWithLimits(context.Background(), srv.URL, nil, limits) })
	require.Error(t, err, "the body is shorter than declared")
	require.Less(t, allocated, uint64(8<<20), "the declared size was allocated up front")
}

func allocatedDuring(f func()) uint64 {
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	f()
	runtime.ReadMemStats(&after)
	return after.TotalAlloc - before.TotalAlloc
}
