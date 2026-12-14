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
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kubevela/workflow/pkg/utils/httpguard"
)

const minimalIndex = "apiVersion: v1\nentries: {}\n"

func blockLoopback(t *testing.T) {
	t.Helper()
	httpguard.SetEnhancer(func(p httpguard.Policy) httpguard.Policy {
		p.BlockLoopback = true
		return p
	})
	t.Cleanup(func() {
		httpguard.SetEnhancer(func(p httpguard.Policy) httpguard.Policy { return p })
	})
}

// The repository index fetch goes through the outbound HTTP guard: a host the policy denies is
// refused before any request reaches it.
func TestLoadRepoIndexRefusesBlockedHost(t *testing.T) {
	var hits atomic.Int32
	svr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte(minimalIndex))
	}))
	defer svr.Close()

	blockLoopback(t)
	_, err := LoadRepoIndex(context.Background(), svr.URL, &RepoCredential{})
	if err == nil || !strings.Contains(err.Error(), "blocked SSRF") {
		t.Fatalf("want a blocked SSRF error, got %v", err)
	}
	if n := hits.Load(); n != 0 {
		t.Fatalf("the blocked host received %d requests", n)
	}
}

// Cloud metadata is refused whatever the configured policy.
func TestLoadRepoIndexRefusesMetadataAddress(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := LoadRepoIndex(ctx, "http://169.254.169.254/latest/meta-data", &RepoCredential{})
	if err == nil || !strings.Contains(err.Error(), "blocked SSRF") {
		t.Fatalf("want a blocked SSRF error, got %v", err)
	}
}

// A redirect to a denied host is refused too.
func TestLoadRepoIndexRefusesRedirectToBlockedHost(t *testing.T) {
	svr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://169.254.169.254/index.yaml", http.StatusFound)
	}))
	defer svr.Close()

	_, err := LoadRepoIndex(context.Background(), svr.URL, &RepoCredential{})
	if err == nil || !strings.Contains(err.Error(), "blocked SSRF") {
		t.Fatalf("want a blocked SSRF error, got %v", err)
	}
}

// An endless index body is cut off at the cap rather than buffered whole.
func TestLoadRepoIndexBoundsTheBody(t *testing.T) {
	old := maxRepoIndexBytes
	maxRepoIndexBytes = 1 << 10
	t.Cleanup(func() { maxRepoIndexBytes = old })

	svr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(minimalIndex))
		chunk := []byte("# " + strings.Repeat("x", 1022) + "\n")
		for range 1 << 12 {
			if _, err := w.Write(chunk); err != nil {
				return
			}
		}
	}))
	defer svr.Close()

	_, err := LoadRepoIndex(context.Background(), svr.URL, &RepoCredential{})
	if err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Fatalf("want an over-size error, got %v", err)
	}
}

// The fetch honours the caller's context, so a server that never answers does not hold the
// caller past its deadline.
func TestLoadRepoIndexHonoursContext(t *testing.T) {
	release := make(chan struct{})
	svr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer svr.Close()
	defer close(release)

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := LoadRepoIndex(ctx, svr.URL, &RepoCredential{})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("want the caller's deadline, got %v", err)
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("the fetch ignored the context deadline and took %s", d)
	}
}

// An escaped path keeps its escaping, so the index is fetched from the repository's own path,
// and the request names KubeVela as its client, as Helm's getter did.
func TestLoadRepoIndexKeepsEscapedPathAndUserAgent(t *testing.T) {
	var gotPath, gotUA string
	svr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotUA = r.URL.EscapedPath(), r.UserAgent()
		_, _ = w.Write([]byte(minimalIndex))
	}))
	defer svr.Close()

	if _, err := LoadRepoIndex(context.Background(), svr.URL+"/charts/team%2Fa", &RepoCredential{}); err != nil {
		t.Fatal(err)
	}
	if gotPath != "/charts/team%2Fa/index.yaml" {
		t.Fatalf("requested path %q, want /charts/team%%2Fa/index.yaml", gotPath)
	}
	if !strings.HasPrefix(gotUA, "kubevela/") {
		t.Fatalf("User-Agent %q, want kubevela/<revision>", gotUA)
	}
}

// The index path is joined to the repository URL's path, so a query or fragment in the URL
// cannot turn the request into one for another path on the host.
func TestLoadRepoIndexJoinsIndexPath(t *testing.T) {
	var gotPath, gotQuery string
	svr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotQuery = r.URL.Path, r.URL.RawQuery
		_, _ = w.Write([]byte(minimalIndex))
	}))
	defer svr.Close()

	if _, err := LoadRepoIndex(context.Background(), svr.URL+"/charts/admin?x=", &RepoCredential{}); err != nil {
		t.Fatal(err)
	}
	if gotPath != "/charts/admin/index.yaml" {
		t.Fatalf("requested path %q, want /charts/admin/index.yaml", gotPath)
	}
	if gotQuery != "x=" {
		t.Fatalf("requested query %q, want x=", gotQuery)
	}
}

// Only http and https repositories are fetched.
func TestLoadRepoIndexRefusesOtherSchemes(t *testing.T) {
	for _, u := range []string{"file:///etc", "ftp://example.com/charts", "gopher://example.com"} {
		if _, err := LoadRepoIndex(context.Background(), u, &RepoCredential{}); err == nil {
			t.Errorf("%s: want an error", u)
		}
	}
}

// A non-2xx answer is reported as such, not parsed as an index.
func TestLoadRepoIndexReportsHTTPStatus(t *testing.T) {
	svr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "nope", http.StatusUnauthorized)
	}))
	defer svr.Close()
	_, err := LoadRepoIndex(context.Background(), svr.URL, &RepoCredential{})
	if err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("want an HTTP 401 error, got %v", err)
	}
}
