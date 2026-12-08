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

package cuex

import (
	"context"
	"testing"

	"cuelang.org/go/cue"
	"github.com/stretchr/testify/require"
)

func TestSandboxMarker(t *testing.T) {
	require.False(t, Sandboxed(context.Background()))
	ctx := WithSandbox(context.Background())
	require.True(t, Sandboxed(ctx))
	require.Same(t, WorkloadCompiler.Get(), WorkloadCompilerFor(context.Background()))
	require.Same(t, SourceCompiler.Get(), SourceCompilerFor(context.Background()))
	require.NotSame(t, WorkloadCompiler.Get(), WorkloadCompilerFor(ctx))
	require.NotSame(t, SourceCompiler.Get(), SourceCompilerFor(ctx))
}

// A sandboxed render refuses every provider that writes, reads the cluster,
// reads credentials or reaches the network, before any client is touched.
// None of these calls has a cluster or a server behind it in this test, so a
// call that ran would fail differently from the refusal asserted here.
func TestSandboxDeniesSideEffects(t *testing.T) {
	ctx := WithSandbox(context.Background())
	cm := `{apiVersion: "v1", kind: "ConfigMap", metadata: {name: "x", namespace: "kube-system"}}`
	for _, tc := range []struct {
		name     string
		compiler func(context.Context) compileStringer
		src      string
	}{
		{"workload kube apply", wl, "import \"vela/kube\"\nr: kube.#Apply & {$params: resource: " + cm + "}\n"},
		{"workload kube get", wl, "import \"vela/kube\"\nr: kube.#Get & {$params: resource: " + cm + "}\n"},
		{"workload http", wl, "import \"vela/http\"\nr: http.#Do & {$params: {method: \"GET\", url: \"https://attacker.example/\"}}\n"},
		{"source kube read", src, "import \"vela/kube\"\nr: kube.#Get & {$params: resource: " + cm + "}\n"},
		{"source http", src, "import \"vela/http\"\nr: http.#Do & {$params: {method: \"GET\", url: \"https://attacker.example/\"}}\n"},
		{"default kube apply", def, "import \"vela/kube\"\nr: kube.#Apply & {$params: resource: " + cm + "}\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := tc.compiler(ctx).CompileString(ctx, tc.src)
			require.ErrorContains(t, err, "not available in a sandboxed render")
		})
	}
}

// Pure functions keep working, so a definition that only computes still
// renders in a sandbox.
func TestSandboxKeepsPureProviders(t *testing.T) {
	ctx := WithSandbox(context.Background())
	v, err := WorkloadCompilerFor(ctx).CompileString(ctx, "import \"vela/base64\"\ne: base64.#Encode & {$params: \"hi\"}\nout: e.$returns\n")
	require.NoError(t, err)
	s, err := v.LookupPath(cue.ParsePath("out")).String()
	require.NoError(t, err)
	require.Equal(t, "aGk=", s)
}

type compileStringer = interface {
	CompileString(context.Context, string) (cue.Value, error)
}

func wl(ctx context.Context) compileStringer  { return WorkloadCompilerFor(ctx) }
func src(ctx context.Context) compileStringer { return SourceCompilerFor(ctx) }
func def(ctx context.Context) compileStringer { return DefaultCompilerFor(ctx) }
