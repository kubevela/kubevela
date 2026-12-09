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
	"testing"

	kvhttp "github.com/kubevela/pkg/cue/cuex/providers/http"
	"github.com/stretchr/testify/require"
)

// A source reads: it may send GET, HEAD and POST, and nothing that changes
// what it calls. Refused methods fail before any request is made.
func TestSourceDoRefusesWritingMethods(t *testing.T) {
	for _, m := range []string{"PUT", "patch", "DELETE", "CONNECT", "OPTIONS", "TRACE"} {
		_, err := SourceDo(context.Background(), &kvhttp.DoParams{Params: kvhttp.RequestVars{Method: m, URL: "http://127.0.0.1:1/"}})
		require.ErrorContains(t, err, "only GET, HEAD and POST are allowed", m)
	}
	for _, m := range []string{"", "get", http.MethodHead, http.MethodPost} {
		_, err := SourceDo(context.Background(), &kvhttp.DoParams{Params: kvhttp.RequestVars{Method: m, URL: "http://127.0.0.1:1/"}})
		if err != nil {
			require.NotContains(t, err.Error(), "only GET, HEAD and POST are allowed", m)
		}
	}
}
