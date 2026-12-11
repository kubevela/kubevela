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

package sources

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"cuelang.org/go/cue"
	cuev1alpha1 "github.com/kubevela/pkg/apis/cue/v1alpha1"
	upstreamcuex "github.com/kubevela/pkg/cue/cuex"
	cuexruntime "github.com/kubevela/pkg/cue/cuex/runtime"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	velacuex "github.com/oam-dev/kubevela/pkg/cue/cuex"
)

func withCompilerPool(t *testing.T) *compilerPool {
	t.Helper()
	prev := prefetchCompilers
	p := &compilerPool{}
	prefetchCompilers = p
	t.Cleanup(func() { prefetchCompilers = prev })
	return p
}

// Compiles on one cuex compiler share its import instances, which CUE writes into as it
// resolves them, so prefetch's concurrent compiles raced (go test -race reported it for every
// prefetch). Each worker now compiles with a compiler of its own, and none with the shared
// one; the compilers are reused by the next prefetch rather than parsed again.
func TestPrefetchWorkersCompileWithCompilersOfTheirOwn(t *testing.T) {
	forgetRefreshBackoffs()
	t.Cleanup(forgetRefreshBackoffs)
	withEvalGate(t)
	pool := withCompilerPool(t)
	const n = 4
	body := structuredBody(1 << 10)

	// The first n requests are answered together, so the n compiles are in flight at once.
	var arrived atomic.Int64
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if arrived.Add(1) == n {
			close(release)
		}
		select {
		case <-release:
		case <-time.After(30 * time.Second):
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)

	var mu sync.Mutex
	used := map[string]SourceCompiler{}
	prefetchCompilerHook = func(binding string, c SourceCompiler) {
		mu.Lock()
		defer mu.Unlock()
		used[binding] = c
	}
	t.Cleanup(func() { prefetchCompilerHook = nil })

	pCtx, props := httpBindingsContext(t, n, srv, nil)
	r := newTestResolver(pCtx)
	shared := r.compiler
	_, isCuex := shared.(*upstreamcuex.Compiler)
	require.True(t, isCuex, "the source compiler is a cuex compiler")
	r.prefetch(props)
	require.Len(t, r.resolved, n, "every binding resolved")

	distinct := map[SourceCompiler]bool{}
	for binding, c := range used {
		assert.NotSame(t, shared, c, "%s compiled with the shared compiler", binding)
		distinct[c] = true
	}
	assert.Len(t, distinct, n, "the workers in flight at once each had their own")
	assert.Equal(t, n, pool.built)

	// The next prefetch reuses them.
	used = map[string]SourceCompiler{}
	pCtx, props = httpBindingsContext(t, n, srv, nil)
	r = newTestResolver(pCtx)
	r.prefetch(props)
	require.Len(t, r.resolved, n)
	assert.Equal(t, n, pool.built, "no compiler was built again")
}

// A compiler built for a worker has the source compiler's packages, each with import
// instances of its own, and the pool forgets its compilers when the packages change.
func TestCompilerPoolFollowsThePackages(t *testing.T) {
	pool := withCompilerPool(t)
	base := velacuex.SourceCompiler.Get()
	c, giveBack, ok := pool.get(base)
	require.True(t, ok)
	own, ok := c.(*upstreamcuex.Compiler)
	require.True(t, ok)
	require.Len(t, own.GetPackages(), len(base.GetPackages()))
	for _, pkg := range own.GetPackages() {
		var orig []string
		for _, b := range base.GetPackages() {
			if b.GetPath() == pkg.GetPath() {
				for _, imp := range b.GetImports() {
					orig = append(orig, imp.ImportPath)
					assert.NotSame(t, imp, pkg.GetImports()[0], "%s shares its import", pkg.GetPath())
				}
			}
		}
		require.Len(t, orig, 1, "%s is one of the source compiler's packages", pkg.GetPath())
		assert.Equal(t, orig[0], pkg.GetImports()[0].ImportPath)
	}
	giveBack()
	again, giveBack, _ := pool.get(base)
	assert.Same(t, c, again, "an idle compiler is reused")
	giveBack()

	other := upstreamcuex.NewCompilerWithInternalPackages(base.GetPackages()[0])
	c2, giveBack, _ := pool.get(other)
	giveBack()
	assert.NotSame(t, c, c2)
	again, giveBack, _ = pool.get(base)
	giveBack()
	assert.NotSame(t, c, again, "compilers of other packages are not kept")
	assert.Equal(t, 3, pool.built)
}

// A worker's compiler keeps the source compiler's external packages (Package objects it loaded
// from the cluster) as external ones, under the same keys, with their providers: a prefetched
// template that imports one resolves as it does with the source compiler. An external package
// at an internal package's path stays beside it rather than replacing it.
func TestCompilerPoolKeepsExternalPackages(t *testing.T) {
	pool := withCompilerPool(t)
	base := upstreamcuex.NewCompilerWithInternalPackages(velacuex.SourcePackages()...)
	external := func(namespace, name, path string, provider *cuev1alpha1.Provider) {
		pkg, err := cuexruntime.NewExternalPackage(&cuev1alpha1.Package{
			ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name},
			Spec: cuev1alpha1.PackageSpec{
				Path:      path,
				Provider:  provider,
				Templates: map[string]string{"consts.cue": "package consts\nvalue: 42\n"},
			},
		})
		require.NoError(t, err)
		base.Externals.Set("external://"+namespace+"/"+name, pkg)
	}
	external("vela-system", "consts", "ext/consts", &cuev1alpha1.Provider{Protocol: cuev1alpha1.ProtocolHTTP, Endpoint: "http://127.0.0.1:1"})
	external("vela-system", "shadow", "vela/kube", nil)

	c, giveBack, ok := pool.get(base)
	require.True(t, ok)
	defer giveBack()
	own, isCuex := c.(*upstreamcuex.Compiler)
	require.True(t, isCuex)
	assert.ElementsMatch(t, base.Internals.Keys(), own.Internals.Keys(), "internal packages keep their keys")
	assert.ElementsMatch(t, base.Externals.Keys(), own.Externals.Keys(), "external packages stay external")
	require.Len(t, own.GetPackages(), len(base.GetPackages()))
	var kubeReads int
	for _, pkg := range own.GetPackages() {
		if pkg.GetPath() == "vela/kube" && pkg.GetProviderFn("get") != nil {
			kubeReads++
		}
	}
	assert.Equal(t, 1, kubeReads, "the external package at vela/kube does not replace the internal one")
	ext, found := own.Externals.Get("external://vela-system/consts")
	require.True(t, found)
	assert.NotNil(t, ext.GetProviderFn("anything"), "an external package keeps its provider")
	assert.NotSame(t, base.GetImports()[0], ext.GetImports()[0])

	src := "import \"ext/consts\"\nout: consts.value\n"
	want, err := base.CompileString(context.Background(), src)
	require.NoError(t, err)
	got, err := own.CompileString(context.Background(), src)
	require.NoError(t, err)
	wantOut, err := want.LookupPath(cue.ParsePath("out")).Int64()
	require.NoError(t, err)
	gotOut, err := got.LookupPath(cue.ParsePath("out")).Int64()
	require.NoError(t, err)
	assert.Equal(t, int64(42), wantOut)
	assert.Equal(t, wantOut, gotOut)
}

// The compilers given out at once are bounded across the process, not per render: while one
// render's workers hold every lease, another render's workers build none and leave their
// bindings to the lazy path rather than wait on the first render's sources.
func TestCompilerPoolBoundsTheCompilersOutAcrossRenders(t *testing.T) {
	forgetRefreshBackoffs()
	t.Cleanup(forgetRefreshBackoffs)
	withEvalGate(t)
	pool := withCompilerPool(t)
	const n = 4
	pool.maxLeases = n
	body := structuredBody(1 << 10)

	// The first render's requests are held until all n are in flight, so its workers hold
	// every lease, and then until the second render is done.
	var arrived atomic.Int64
	allIn := make(chan struct{})
	release := make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if arrived.Add(1) == n {
			close(allIn)
		}
		select {
		case <-release:
		case <-time.After(30 * time.Second):
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	}))
	t.Cleanup(slow.Close)
	var fastRequests atomic.Int64
	fast := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fastRequests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	}))
	t.Cleanup(fast.Close)

	pCtx1, props1 := httpBindingsContext(t, n, slow, nil)
	first := newTestResolver(pCtx1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		first.prefetch(props1)
	}()
	select {
	case <-allIn:
	case <-time.After(30 * time.Second):
		t.Fatal("the first render's requests did not all arrive")
	}

	pCtx2, props2 := httpBindingsContext(t, n, fast, nil)
	second := newTestResolver(pCtx2)
	second.prefetch(props2)
	assert.Zero(t, len(second.resolved), "the second render's workers had no compiler, so they fetched nothing")
	assert.Zero(t, fastRequests.Load())

	close(release)
	<-done
	assert.Len(t, first.resolved, n, "the first render's bindings all resolved")
	assert.Equal(t, n, pool.built, "no more compilers were built than the bound")
	pool.mu.Lock()
	assert.Zero(t, pool.leased, "every lease was given back")
	pool.mu.Unlock()

	// The second render's bindings resolve on the lazy path, with the source compiler.
	for i := 0; i < n; i++ {
		_, err := second.resolve(fmt.Sprintf("big%d", i))
		require.NoError(t, err)
	}
}

// A lease is given back with its compiler, which the next worker reuses.
func TestCompilerPoolLeases(t *testing.T) {
	pool := withCompilerPool(t)
	pool.maxLeases = 2
	base := velacuex.SourceCompiler.Get()
	a, giveBackA, ok := pool.get(base)
	require.True(t, ok)
	_, giveBackB, ok := pool.get(base)
	require.True(t, ok)
	_, _, ok = pool.get(base)
	assert.False(t, ok, "a third worker gets no compiler while two are out")
	assert.Equal(t, 2, pool.built)
	giveBackA()
	again, giveBackAgain, ok := pool.get(base)
	require.True(t, ok)
	assert.Same(t, a, again)
	assert.Equal(t, 2, pool.built)
	giveBackAgain()
	giveBackB()
	assert.Zero(t, pool.leased)
}
