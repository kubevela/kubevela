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
	"sync/atomic"
	"testing"

	upstreamcuex "github.com/kubevela/pkg/cue/cuex"
	"github.com/stretchr/testify/require"
)

// httpCounter is a server that counts the requests it receives.
func httpCounter(t *testing.T) (*httptest.Server, *atomic.Int64) {
	t.Helper()
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte("ok"))
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}

// Validating a submitted ComponentDefinition or TraitDefinition template must
// not run its provider functions: admission would otherwise make the requests
// (vela/http) or cluster reads (vela/kube) the template names, from vela-core,
// on behalf of whoever may write a definition. A component or trait template
// may not import vela/http at all, so it is refused before it is compiled.
func TestValidateCuexTemplateCallsNoProvider(t *testing.T) {
	upstreamcuex.DefaultCompiler.Set(upstreamcuex.NewCompilerWithDefaultInternalPackages())
	srv, hits := httpCounter(t)
	for name, tmpl := range map[string]string{
		"a call":                      "import \"vela/http\"\nreq: http.#Do & {$params: url: \"" + srv.URL + "\"}\n",
		"a call whose result is read": "import \"vela/http\"\nreq: http.#Get & {$params: url: \"" + srv.URL + "\"}\noutput: {apiVersion: \"v1\", kind: \"ConfigMap\", data: body: req.$returns.body}\n",
	} {
		t.Run(name, func(t *testing.T) {
			require.ErrorContains(t, ValidateCuexTemplate(context.Background(), tmpl), "templates may not reach the network")
			require.Zero(t, hits.Load(), "admission called the http provider")
			// Compiled as a render would, the template does call it.
			_, _ = upstreamcuex.DefaultCompiler.Get().CompileString(context.Background(), tmpl)
			require.NotZero(t, hits.Load(), "the template makes no call; the test proves nothing")
			hits.Store(0)
		})
	}
}

// A template that is invalid on its own is still refused without its providers.
func TestValidateCuexTemplateStillRefusesInvalidTemplatesWithProviders(t *testing.T) {
	upstreamcuex.DefaultCompiler.Set(upstreamcuex.NewCompilerWithDefaultInternalPackages())
	srv, hits := httpCounter(t)
	tmpl := "import \"vela/http\"\nreq: http.#Do & {$params: {url: \"" + srv.URL + "\", method: \"FETCH\"}}\n"
	require.Error(t, ValidateCuexTemplate(context.Background(), tmpl))
	require.Zero(t, hits.Load())
}
