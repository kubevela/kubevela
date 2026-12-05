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
	"math/rand"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	wfprocess "github.com/kubevela/workflow/pkg/cue/process"

	"github.com/oam-dev/kubevela/pkg/cue/process"
)

// bigBindingsContext declares n independent bindings, each resolving to a value of about size bytes.
func bigBindingsContext(t *testing.T, n, size int) wfprocess.Context {
	t.Helper()
	bindings := map[string]map[string]interface{}{}
	types := map[string]string{}
	for i := 0; i < n; i++ {
		name := fmt.Sprintf("big%d", i)
		bindings[name] = map[string]interface{}{"which": fmt.Sprintf("%d-%s", i, strings.Repeat("x", size))}
		types[name] = "echo"
	}
	pCtx := process.NewContext(process.ContextData{Namespace: "default", CompName: "web", AppName: "app"})
	pCtx.PushData(process.ContextAppSources, bindings)
	pCtx.PushData(process.ContextAppSourceTypes, types)
	pCtx.PushData(process.ContextAppSourceTemplates, map[string]string{"echo": `
schema: {v: string}
$internal: {key: "echo", keyInputs: []}
parameter: {which: string}
output: {v: parameter.which}
`})
	return pCtx
}

func withResolvedBytesBudget(t *testing.T, n int64) {
	t.Helper()
	prev := resolvedBytesBudget
	resolvedBytesBudget = n
	t.Cleanup(func() { resolvedBytesBudget = prev })
}

func memoBytes(r *sourceResolver) int64 {
	var n int64
	for _, v := range r.resolved {
		n += estimateSize(map[string]interface{}(v))
	}
	return n
}

// One render holds at most resolvedBytesBudget of resolved source values: the binding that would
// take it over fails the render with an error naming the limit, and is not kept.
func TestRenderResolvedBytesAreBounded(t *testing.T) {
	const size = 100 << 10
	// Room for two values, not three.
	budget := int64(2*size + size/2)

	props := map[string]interface{}{}
	for i := 0; i < 4; i++ {
		props[fmt.Sprintf("p%d", i)] = fmt.Sprintf("$(source.big%d.v)", i)
	}

	for _, prefetch := range []bool{false, true} {
		t.Run(fmt.Sprintf("prefetch=%v", prefetch), func(t *testing.T) {
			withResolvedBytesBudget(t, budget)
			pCtx := bigBindingsContext(t, 4, size)
			r := newSourceResolver(pCtx.GetCtx(), contextValuesFor(pCtx), SurfaceComponent, sourceInputsFromContext(pCtx))
			if prefetch {
				peak := watchPrefetchPeak(t)
				r.prefetch(props)
				assert.LessOrEqual(t, *peak, budget, "prefetch held more than the budget while it ran")
				assert.LessOrEqual(t, memoBytes(r), budget, "prefetch kept more than the budget")
			}
			_, err := resolveSourceNode(props, r)
			require.Error(t, err)
			assert.Contains(t, err.Error(), fmt.Sprintf("limit of %d bytes", budget))
			assert.LessOrEqual(t, memoBytes(r), budget, "the render held more than the budget")

			failed := 0
			for _, s := range r.statuses {
				if s.Phase == PhaseFailed {
					failed++
					assert.Contains(t, s.Message, "resolved source values")
				}
			}
			assert.Equal(t, 1, failed, "the binding over the budget is reported failed")
		})
	}
}

// watchPrefetchPeak records the most a prefetch holds at once, while it runs.
func watchPrefetchPeak(t *testing.T) *int64 {
	t.Helper()
	var peak int64
	prefetchRetainedHook = func(held int64) {
		if held > peak {
			peak = held
		}
	}
	t.Cleanup(func() { prefetchRetainedHook = nil })
	return &peak
}

// Prefetch resolves independent bindings concurrently, and a render reads many: if it kept every
// value until all had arrived and charged them only then, one render would hold every binding's
// value at once whatever the budget. It charges each as it arrives instead, and never holds more
// than the budget.
func TestPrefetchHoldsNoMoreThanTheBudget(t *testing.T) {
	const size = 100 << 10
	withResolvedBytesBudget(t, int64(2*size+size/2))
	props := map[string]interface{}{}
	for i := 0; i < 8; i++ {
		props[fmt.Sprintf("p%d", i)] = fmt.Sprintf("$(source.big%d.v)", i)
	}
	pCtx := bigBindingsContext(t, 8, size)
	r := newSourceResolver(pCtx.GetCtx(), contextValuesFor(pCtx), SurfaceComponent, sourceInputsFromContext(pCtx))
	peak := watchPrefetchPeak(t)
	r.prefetch(props)
	assert.LessOrEqual(t, *peak, resolvedBytesBudget, "prefetch held more than the budget while it ran")
	assert.Empty(t, r.resolved, "a prefetch that overflows keeps nothing, and leaves the bindings to the lazy path")
	assert.Zero(t, r.memoBudget.bytes)
}

// When the budget cannot hold every binding, which one fails does not depend on which network
// call finished first: prefetch keeps nothing, and the lazy path charges in a fixed order.
func TestRenderOverBudgetFailsTheSameBindingEveryTime(t *testing.T) {
	const size = 100 << 10
	withResolvedBytesBudget(t, int64(2*size+size/2))
	props := map[string]interface{}{}
	for i := 0; i < 4; i++ {
		props[fmt.Sprintf("p%d", i)] = fmt.Sprintf("$(source.big%d.v)", i)
	}
	rnd := rand.New(rand.NewSource(1))
	var rndMu sync.Mutex
	prefetchResolvedHook = func(string) {
		rndMu.Lock()
		d := time.Duration(rnd.Intn(3)) * time.Millisecond
		rndMu.Unlock()
		time.Sleep(d)
	}
	t.Cleanup(func() { prefetchResolvedHook = nil })

	failedBinding := func() string {
		pCtx := bigBindingsContext(t, 4, size)
		r := newSourceResolver(pCtx.GetCtx(), contextValuesFor(pCtx), SurfaceComponent, sourceInputsFromContext(pCtx))
		r.prefetch(props)
		_, err := resolveSourceNode(props, r)
		require.Error(t, err)
		var failed []string
		for name, s := range r.statuses {
			if s.Phase == PhaseFailed {
				failed = append(failed, name)
			}
		}
		require.Len(t, failed, 1)
		return failed[0]
	}
	want := failedBinding()
	for i := 0; i < 20; i++ {
		assert.Equal(t, want, failedBinding(), "run %d", i)
	}
}

// Values within the budget resolve as before, and a binding read twice is counted once.
func TestRenderResolvedBytesWithinBudget(t *testing.T) {
	const size = 10 << 10
	withResolvedBytesBudget(t, 3*size)
	pCtx := bigBindingsContext(t, 2, size)
	r := newSourceResolver(pCtx.GetCtx(), contextValuesFor(pCtx), SurfaceComponent, sourceInputsFromContext(pCtx))
	out, err := resolveSourceNode(map[string]interface{}{
		"a": "$(source.big0.v)", "b": "$(source.big1.v)", "c": "$(source.big0.v)", "d": "$(source.big1.v)",
	}, r)
	require.NoError(t, err)
	assert.Equal(t, out.(map[string]interface{})["a"], out.(map[string]interface{})["c"])
	assert.Len(t, r.resolved, 2)
}

// The per-render budget is the shared cache's budget: --source-cache-max-bytes sets both, so the
// one flag raises or lowers what a render may hold, and 0 restores the default for both.
func TestResolvedBytesBudgetFollowsTheSourceCacheFlag(t *testing.T) {
	assert.Equal(t, DefaultSourceCacheMaxBytes, resolvedBytesBudget)
	t.Cleanup(func() { SetSharedSourceCacheMaxBytes(0) })
	SetSharedSourceCacheMaxBytes(256 << 20)
	assert.Equal(t, int64(256<<20), resolvedBytesBudget)
	SetSharedSourceCacheMaxBytes(0)
	assert.Equal(t, DefaultSourceCacheMaxBytes, resolvedBytesBudget)
}

// A value that brings the render to exactly its budget is admitted; one byte more is not.
func TestResolvedBytesBudgetBoundary(t *testing.T) {
	values := map[string]interface{}{"v": "x"}
	size := estimateSize(values)
	withResolvedBytesBudget(t, 3*size)
	r := &sourceResolver{}
	for _, name := range []string{"a", "b", "c"} {
		_, ok := r.admitResolved(name, values, 0)
		require.True(t, ok, "%s fits: the render is at or below its budget", name)
	}
	assert.Equal(t, 3*size, r.memoBudget.bytes)
	_, ok := r.admitResolved("d", map[string]interface{}{"v": ""}, 1)
	assert.False(t, ok, "one byte over the budget")
}

// BenchmarkRenderChargesALayer1Hit measures a render that reads a binding the shared in-memory
// cache already holds: resolving it and charging it to the render's budget.
func BenchmarkRenderChargesALayer1Hit(b *testing.B) {
	sharedSourceLRU.Clear()
	b.Cleanup(sharedSourceLRU.Clear)
	items := make([]interface{}, 5000)
	for i := range items {
		items[i] = map[string]interface{}{"name": fmt.Sprintf("item-%d", i), "value": strings.Repeat("v", 16)}
	}
	pCtx := process.NewContext(process.ContextData{Namespace: "default", CompName: "web", AppName: "app"})
	pCtx.PushData(process.ContextAppSources, map[string]map[string]interface{}{"big": {}})
	pCtx.PushData(process.ContextAppSourceTypes, map[string]string{"big": "list"})
	pCtx.PushData(process.ContextAppSourceTemplates, map[string]string{"list": `
$internal: {key: "bench-list", keyInputs: []}
parameter: {}
output: {items: []}
`})
	// The persistent store holds the value; the first render promotes it into Layer 1.
	stored := &fakeSourceCacheStore{found: true, data: map[string]interface{}{"items": items}, expires: time.Now().Add(time.Hour)}
	pCtx.PushData(process.ContextAppSourceCacheStore, NewLRUSourceCacheStore(stored))
	render := func() {
		r := newSourceResolver(pCtx.GetCtx(), contextValuesFor(pCtx), SurfaceComponent, sourceInputsFromContext(pCtx))
		values, err := r.resolve("big")
		if err != nil {
			b.Fatal(err)
		}
		if err := r.chargeResolved("big", values); err != nil {
			b.Fatal(err)
		}
	}
	render() // the Layer 1 miss that promotes the stored value
	if stored.reads != 1 {
		b.Fatalf("store read %d times, want 1", stored.reads)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		render()
	}
	b.StopTimer()
	if stored.reads != 1 {
		b.Fatalf("store read %d times; the renders did not hit Layer 1", stored.reads)
	}
}

// A Layer 1 hit reports the size Layer 1 computed when it stored the value, and the render
// charges that size instead of walking the value again.
func TestRenderChargesALayer1HitWithTheStoredSize(t *testing.T) {
	sharedSourceLRU.Clear()
	t.Cleanup(sharedSourceLRU.Clear)
	value := map[string]interface{}{"items": []interface{}{"a", "b"}}
	stored := &fakeSourceCacheStore{found: true, data: value, expires: time.Now().Add(time.Hour)}
	lru := NewLRUSourceCacheStore(stored)

	got, err := lru.Read(context.Background(), "k-size", time.Minute)
	require.NoError(t, err)
	assert.Equal(t, estimateSize(value), got.Size, "the promoting read reports the size it stored")
	got, err = lru.Read(context.Background(), "k-size", time.Minute)
	require.NoError(t, err)
	assert.Equal(t, 1, stored.reads, "a Layer 1 hit")
	assert.Equal(t, estimateSize(value), got.Size, "a hit reports the stored size")

	// Planted with a size no walk would give, to show the render charges what Layer 1 reports.
	pCtx := process.NewContext(process.ContextData{Namespace: "default", CompName: "web", AppName: "app"})
	pCtx.PushData(process.ContextAppSources, map[string]map[string]interface{}{"big": {}})
	pCtx.PushData(process.ContextAppSourceTypes, map[string]string{"big": "list"})
	pCtx.PushData(process.ContextAppSourceTemplates, map[string]string{"list": `
$internal: {key: "planted-size", keyInputs: []}
parameter: {}
output: {items: []}
`})
	pCtx.PushData(process.ContextAppSourceCacheStore, NewLRUSourceCacheStore(&fakeSourceCacheStore{found: true, data: value, expires: time.Now().Add(time.Hour)}))
	r := newSourceResolver(pCtx.GetCtx(), contextValuesFor(pCtx), SurfaceComponent, sourceInputsFromContext(pCtx))
	values, err := r.resolve("big")
	require.NoError(t, err)
	require.NoError(t, r.chargeResolved("big", values))
	charged := r.memoBudget.bytes
	assert.Equal(t, estimateSize(value), charged, "a promoted value is charged its stored size")

	planted := map[string]sourceLRUEntry{}
	for k, el := range sharedSourceLRU.items {
		entry := el.Value.(*byteLRUItem).value.(sourceLRUEntry)
		entry.size = 12345
		planted[k] = entry
	}
	require.Len(t, planted, 2)
	for k, entry := range planted {
		sharedSourceLRU.Add(k, entry, entry.size, entry.expiresAt)
	}
	r = newSourceResolver(pCtx.GetCtx(), contextValuesFor(pCtx), SurfaceComponent, sourceInputsFromContext(pCtx))
	values, err = r.resolve("big")
	require.NoError(t, err)
	require.NoError(t, r.chargeResolved("big", values))
	assert.EqualValues(t, 12345, r.memoBudget.bytes, "a hit is charged the size Layer 1 holds, with no walk")
}
