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
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"cuelang.org/go/cue"
	"github.com/kubevela/pkg/cue/cuex"

	"github.com/oam-dev/kubevela/pkg/cue/cuex/providers/readbudget"
)

// A response is reserved with its size once read, before CUE is handed it, and a refusal fails
// the request instead of returning the body.
func TestResponseIsReservedBeforeCUESeesIt(t *testing.T) {
	body := strings.Repeat("x", 4096)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()
	src := fmt.Sprintf("import \"vela/http\"\nr: http.#Do & {$params: {method: \"GET\", url: %q}}\n", srv.URL)
	compiler := cuex.NewCompilerWithInternalPackages(Package)

	var reserved int64
	ctx := readbudget.WithReserver(context.Background(), func(_ context.Context, n int64) error {
		reserved += n
		return nil
	})
	v, err := compiler.CompileString(ctx, src)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := v.LookupPath(cue.ParsePath("r.$returns.body")).String()
	if got != body || reserved < int64(len(body)) {
		t.Fatalf("reserved %d bytes for a body of %d (returned %d)", reserved, len(body), len(got))
	}

	refused := errors.New("no room for this response")
	ctx = readbudget.WithReserver(context.Background(), func(context.Context, int64) error { return refused })
	if _, err := compiler.CompileString(ctx, src); err == nil || !strings.Contains(err.Error(), refused.Error()) {
		t.Fatalf("a refused reservation fails the request, got %v", err)
	}
}

// The headers and trailers CUE is handed with the body are charged with it: a response of large
// headers and an empty body is not free.
func TestResponseHeadersAndTrailersAreReserved(t *testing.T) {
	header := strings.Repeat("h", 16<<10)
	trailer := strings.Repeat("t", 2<<10)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Trailer", "X-Big-Trailer")
		w.Header().Set("X-Big-Header", header)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
		w.Header().Set("X-Big-Trailer", trailer)
	}))
	defer srv.Close()
	src := fmt.Sprintf("import \"vela/http\"\nr: http.#Do & {$params: {method: \"GET\", url: %q}}\n", srv.URL)
	compiler := cuex.NewCompilerWithInternalPackages(Package)

	var reserved int64
	ctx := readbudget.WithReserver(context.Background(), func(_ context.Context, n int64) error {
		reserved += n
		return nil
	})
	v, err := compiler.CompileString(ctx, src)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := v.LookupPath(cue.ParsePath("r.$returns.trailer[\"X-Big-Trailer\"][0]")).String()
	if got != trailer {
		t.Fatalf("the trailer was not returned to CUE (got %d bytes)", len(got))
	}
	// The body, both big values and their names, plus the server's few short default headers.
	least := int64(len("ok") + len(header) + len("X-Big-Header") + len(trailer) + len("X-Big-Trailer"))
	if reserved < least || reserved > least+1024 {
		t.Fatalf("reserved %d bytes, want the body, headers and trailers: %d to %d", reserved, least, least+1024)
	}
}
