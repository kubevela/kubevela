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
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	ctrlwebhook "sigs.k8s.io/controller-runtime/pkg/webhook"
)

// The API server calls a webhook with ?timeout=<its timeoutSeconds>; the handler's context
// must carry that deadline, so the evaluation answers before the API server gives up.
func TestWithAPIServerTimeoutSetsTheRequestDeadline(t *testing.T) {
	seen := func(target string, parent context.Context) (time.Duration, bool) {
		var left time.Duration
		var ok bool
		h := WithAPIServerTimeout(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			var d time.Time
			d, ok = r.Context().Deadline()
			left = time.Until(d)
		}))
		req := httptest.NewRequest(http.MethodPost, target, nil).WithContext(parent)
		h.ServeHTTP(httptest.NewRecorder(), req)
		return left, ok
	}

	left, ok := seen("/validate?timeout=5s", context.Background())
	require.True(t, ok, "?timeout=5s sets a deadline")
	assert.InDelta(t, 5*time.Second, left, float64(time.Second))

	left, ok = seen("/validate?timeout=30s", context.Background())
	require.True(t, ok)
	assert.InDelta(t, 30*time.Second, left, float64(time.Second))

	// A caller that reaches the port directly cannot ask for more than the API
	// server ever sends (timeoutSeconds is at most 30).
	left, ok = seen("/validate?timeout=24h", context.Background())
	require.True(t, ok, "an over-long timeout is capped, not dropped")
	assert.LessOrEqual(t, left, maxAPIServerTimeout)
	assert.Greater(t, left, maxAPIServerTimeout-time.Second)

	for _, target := range []string{"/validate", "/validate?timeout=", "/validate?timeout=abc", "/validate?timeout=-1s", "/validate?timeout=0s"} {
		_, ok = seen(target, context.Background())
		assert.False(t, ok, "%s sets no deadline", target)
	}

	// An earlier deadline the request already has is kept.
	parent, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	left, ok = seen("/validate?timeout=10s", parent)
	require.True(t, ok)
	assert.LessOrEqual(t, left, 2*time.Second)
}

type capturingServer struct {
	ctrlwebhook.Server
	hooks map[string]http.Handler
}

func (s *capturingServer) Register(path string, hook http.Handler) { s.hooks[path] = hook }

// Every handler registered through the wrapped server gets the API server's deadline.
func TestServerWithAPIServerTimeoutWrapsEveryHandler(t *testing.T) {
	inner := &capturingServer{hooks: map[string]http.Handler{}}
	var ok bool
	ServerWithAPIServerTimeout(inner).Register("/validate", http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, ok = r.Context().Deadline()
	}))
	require.Contains(t, inner.hooks, "/validate")
	inner.hooks["/validate"].ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/validate?timeout=5s", nil))
	assert.True(t, ok)
}
