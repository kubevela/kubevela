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
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// testBudget is a ReadBudget of max bytes that records the most it ever held.
type testBudget struct {
	mu        sync.Mutex
	max, used int64
	peak      int64
}

var errTestBudget = errors.New("test budget exhausted")

func (b *testBudget) Reserve(n int64) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.used+n > b.max {
		return errTestBudget
	}
	b.used += n
	b.peak = max(b.peak, b.used)
	return nil
}

func (b *testBudget) Release(n int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.used -= n
}

func (b *testBudget) held() int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.used
}

func TestHTTPGetWithBudgetHoldsTheBodyUntilReleased(t *testing.T) {
	body := strings.Repeat("x", 300<<10)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/chunked" {
			// No Content-Length: the buffer doubles.
			for i := 0; i < len(body); i += 10 << 10 {
				_, _ = w.Write([]byte(body[i : i+10<<10]))
				w.(http.Flusher).Flush()
			}
			return
		}
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()
	for _, path := range []string{"/sized", "/chunked"} {
		b := &testBudget{max: 4 << 20}
		got, release, err := HTTPGetWithBudget(context.Background(), srv.URL+path, &HTTPOption{}, HTTPGetLimits{MaxBytes: 1 << 20}, b)
		require.NoError(t, err, path)
		require.Equal(t, body, string(got), path)
		require.Equal(t, int64(cap(got)), b.held(), "%s: the buffer stays reserved until released", path)
		// Never more than the body and the buffer it grew from, about three times the body.
		require.LessOrEqual(t, b.peak, int64(3*len(body)+budgetedReadFirstChunk), path)
		release()
		release()
		require.Zero(t, b.held(), path)
	}
}

// A body that declares a large Content-Length and then trickles reserves about twice what it has
// sent, not its declared size.
func TestHTTPGetWithBudgetDoesNotReserveADeclaredLength(t *testing.T) {
	const declared, sent = 8 << 20, 40 << 10
	wrote := make(chan struct{})
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(declared))
		_, _ = w.Write([]byte(strings.Repeat("x", sent)))
		w.(http.Flusher).Flush()
		close(wrote)
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	defer close(release)

	b := &testBudget{max: 64 << 20}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, _, err := HTTPGetWithBudget(ctx, srv.URL, &HTTPOption{}, HTTPGetLimits{MaxBytes: 16 << 20}, b)
		done <- err
	}()
	<-wrote
	require.Eventually(t, func() bool { return b.held() >= sent }, 30*time.Second, 10*time.Millisecond)
	require.LessOrEqual(t, b.held(), int64(4*sent), "the declared length was reserved ahead of the bytes")
	cancel()
	require.Error(t, <-done)
	require.Zero(t, b.held(), "a failed download holds nothing")
}

// Downloads that together would pass the budget fail at once with the budget's error, holding
// nothing, rather than wait.
func TestHTTPGetWithBudgetFailsWhenTheBudgetIsSpent(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(strings.Repeat("x", 200<<10)))
	}))
	defer srv.Close()
	b := &testBudget{max: 640 << 10}
	_, _, err := HTTPGetWithBudget(context.Background(), srv.URL, &HTTPOption{}, HTTPGetLimits{MaxBytes: 1 << 20}, &testBudget{max: 16 << 10})
	require.ErrorIs(t, err, errTestBudget)
	require.NoError(t, b.Reserve(400<<10))
	_, _, err = HTTPGetWithBudget(context.Background(), srv.URL, &HTTPOption{}, HTTPGetLimits{MaxBytes: 1 << 20}, b)
	require.ErrorIs(t, err, errTestBudget)
	require.Equal(t, int64(400<<10), b.held())
	b.Release(400 << 10)
	_, release, err := HTTPGetWithBudget(context.Background(), srv.URL, &HTTPOption{}, HTTPGetLimits{MaxBytes: 1 << 20}, b)
	require.NoError(t, err)
	release()
}

// growBudget is a testBudget that also records the Grow calls it gets.
type growBudget struct {
	testBudget
	grows [][2]int64
}

func (b *growBudget) Grow(from, to int64) error {
	b.mu.Lock()
	b.grows = append(b.grows, [2]int64{from, to})
	b.mu.Unlock()
	return b.Reserve(to)
}

// A budget that implements ReadBudgetGrower is told each growth as the buffer it replaces and the
// new one, the first buffer still being a plain reservation.
func TestHTTPGetWithBudgetTellsAGrowerEachGrowth(t *testing.T) {
	body := strings.Repeat("x", 200<<10)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()
	b := &growBudget{testBudget: testBudget{max: 4 << 20}}
	got, release, err := HTTPGetWithBudget(context.Background(), srv.URL, &HTTPOption{}, HTTPGetLimits{MaxBytes: 1 << 20}, b)
	require.NoError(t, err)
	require.Equal(t, body, string(got))
	require.Equal(t, [][2]int64{{32 << 10, 64 << 10}, {64 << 10, 128 << 10}, {128 << 10, 200 << 10}}, b.grows)
	require.Equal(t, int64(cap(got)), b.held())
	release()
	require.Zero(t, b.held())
}

// The cap and the status check apply as they do to HTTPGetWithLimits.
func TestHTTPGetWithBudgetKeepsTheLimits(t *testing.T) {
	srv, _ := endlessServer(t, strings.Repeat("y", 4096))
	b := &testBudget{max: 64 << 20}
	_, _, err := HTTPGetWithBudget(context.Background(), srv.URL, &HTTPOption{}, HTTPGetLimits{MaxBytes: 256 << 10, MaxBytesHint: "raise it"}, b)
	require.ErrorContains(t, err, "exceeds the 262144-byte limit (raise it)")
	require.Zero(t, b.held())

	notFound := httptest.NewServer(http.NotFoundHandler())
	defer notFound.Close()
	_, _, err = HTTPGetWithBudget(context.Background(), notFound.URL, &HTTPOption{}, HTTPGetLimits{}, b)
	require.ErrorContains(t, err, "HTTP 404")
	require.Zero(t, b.held())
}

// TestHTTPGetRedactsCredentialsInANon2xxExcerpt checks that a server echoing the request's
// credentials in an error body does not put them in the returned error, which callers log,
// while the status line and the rest of the excerpt still say what went wrong.
func TestHTTPGetRedactsCredentialsInANon2xxExcerpt(t *testing.T) {
	secrets := []string{"dXNlcjpwYXNz", "abc.def-ghi", "s3cr3t", "hunter2", "tok123", "key456"}
	body := strings.Join([]string{
		"access denied for this chart",
		"Authorization: Basic dXNlcjpwYXNz",
		"proxy-authorization=Bearer abc.def-ghi",
		"retry at https://alice:s3cr3t@charts.example.com/index.yaml",
		`{"password": "hunter2", "access_token":"tok123"}`,
		"api_key=key456&x=1",
	}, "\n")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()

	_, err := HTTPGetWithOption(context.Background(), srv.URL, nil)
	require.Error(t, err)
	msg := err.Error()
	require.Contains(t, msg, "HTTP 401 Unauthorized")
	require.Contains(t, msg, "access denied for this chart")
	require.Contains(t, msg, "charts.example.com")
	for _, s := range secrets {
		require.NotContains(t, msg, s)
	}
}

func TestRedactCredentials(t *testing.T) {
	cases := map[string]string{
		"Authorization: Bearer x.y.z":     "Authorization: [REDACTED]",
		"WWW-Authenticate: Basic realm=x": "WWW-Authenticate: Basic realm=x",
		"Bearer abc123, retry":            "Bearer [REDACTED], retry",
		"see http://u:p@h/x":              "see http://[REDACTED]@h/x",
		"password=pw&user=u":              "password=[REDACTED]&user=u",
		"plain text":                      "plain text",
		// JSON bodies: authorization and credential fields, whatever the key's prefix, with
		// escaped quotes in the value, inside a JSON string, or cut off by the excerpt's end.
		`{"error":"denied","authorization":"tok123"}`:          `{"error":"denied","authorization":[REDACTED]}`,
		`{"Authorization": "Bearer x.y.z"}`:                    `{"Authorization": [REDACTED]}`,
		`{"password":"a\"b c","user":"u"}`:                     `{"password":[REDACTED],"user":"u"}`,
		`{"api_key":"k1","x-api-key":"k2","apiKey":"k3"}`:      `{"api_key":[REDACTED],"x-api-key":[REDACTED],"apiKey":[REDACTED]}`,
		`{"auth_token":"t","github_token":"g","secret":"s"}`:   `{"auth_token":[REDACTED],"github_token":[REDACTED],"secret":[REDACTED]}`,
		`{"msg":"{\"token\":\"s3cr3t\",\"n\":1}"}`:             `{"msg":"{\"token\":[REDACTED],\"n\":1}"}`,
		`{"client_secret": "cut off by the excerpt`:            `{"client_secret": [REDACTED]`,
		`{"author":"x","tokens_used":3,"token_type":"bearer"}`: `{"author":"x","tokens_used":3,"token_type":"bearer"}`,
	}
	for in, want := range cases {
		require.Equal(t, want, redactCredentials(in), in)
	}
}
