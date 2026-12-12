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
package componentdefinition

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
)

// Admitting a ComponentDefinition must not run the provider functions its
// template names: a vela/http call in it is not made at admission.
func TestHandleRunsNoProviderFunction(t *testing.T) {
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()
	// No context reference: an unresolved reference would stop the provider calls
	// before they are made, and this test would prove nothing.
	tmpl := "import \"vela/http\"\n" +
		"req: http.#Get & {$params: url: \"" + srv.URL + "\"}\n" +
		"output: {apiVersion: \"v1\", kind: \"ConfigMap\", data: body: req.$returns.body}\n" +
		"parameter: {}\n"
	// A component template may not import vela/http, so the definition is
	// refused, and without the call being made.
	resp := budgetHandle(t, "calls-http", tmpl)
	require.False(t, resp.Allowed)
	require.Contains(t, resp.Result.Message, "templates may not reach the network")
	require.Zero(t, hits.Load(), "admission called the http provider")
}
