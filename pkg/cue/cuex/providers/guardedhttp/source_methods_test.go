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

package guardedhttp

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	kvhttp "github.com/kubevela/pkg/cue/cuex/providers/http"
	"github.com/stretchr/testify/require"
)

// methodRecorder is a server that records the method of every request it
// receives.
func methodRecorder(t *testing.T) (*httptest.Server, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var seen []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Method)
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(server.Close)
	return server, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), seen...)
	}
}

// A source reads: it may send GET, HEAD and POST, and nothing that changes
// what it calls. Refused methods fail before any request is made.
func TestSourceDoRefusesWritingMethods(t *testing.T) {
	server, seen := methodRecorder(t)
	for _, m := range []string{"PUT", "patch", "DELETE", "CONNECT", "OPTIONS", "TRACE"} {
		_, err := SourceDo(context.Background(), &kvhttp.DoParams{Params: kvhttp.RequestVars{Method: m, URL: server.URL}})
		require.ErrorContains(t, err, "only GET, HEAD and POST are allowed", m)
	}
	require.Empty(t, seen(), "a refused method must not reach the server")
}

// Allowed methods are sent, and sent in the normalised form that was checked:
// a lowercase or padded method goes out as the uppercase method.
func TestSourceDoSendsNormalisedMethod(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"", http.MethodGet},
		{"get", http.MethodGet},
		{" get ", http.MethodGet},
		{http.MethodGet, http.MethodGet},
		{"head", http.MethodHead},
		{http.MethodHead, http.MethodHead},
		{"post", http.MethodPost},
		{http.MethodPost, http.MethodPost},
	} {
		t.Run(tc.in, func(t *testing.T) {
			server, seen := methodRecorder(t)
			params := &kvhttp.DoParams{Params: kvhttp.RequestVars{Method: tc.in, URL: server.URL}}
			ret, err := SourceDo(context.Background(), params)
			require.NoError(t, err)
			require.Equal(t, http.StatusOK, ret.Returns.StatusCode)
			require.Equal(t, []string{tc.want}, seen())
			require.Equal(t, tc.in, params.Params.Method, "the caller's params must not be changed")
		})
	}
}
