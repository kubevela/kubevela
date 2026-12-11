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
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"cuelang.org/go/cue"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	wfprocess "github.com/kubevela/workflow/pkg/cue/process"

	"github.com/oam-dev/kubevela/pkg/cue/cuex/providers/readbudget"
	"github.com/oam-dev/kubevela/pkg/cue/process"
)

// httpGetTemplate is the shipped http-get definition's shape: the response body is parsed as
// JSON in CUE, which is where a large value costs its memory.
const httpGetTemplate = `
import (
	"encoding/json"
	"vela/http"
)
schema: {content: _}
$internal: {key: "hg", keyInputs: []}
parameter: {url: string}
_res: http.#Get & {$params: url: parameter.url}
output: content: json.Unmarshal(_res.$returns.body)
`

// structuredBody is a JSON document of at least n bytes made of small objects with a
// description each, as a typical API response is. It decodes to about 7.5 times its size,
// within decodedBytesPerReadByte; a value of many smaller maps decodes to more.
func structuredBody(n int) []byte {
	var items []map[string]interface{}
	for i := 0; ; i++ {
		items = append(items, map[string]interface{}{"name": fmt.Sprintf("item-%d", i), "value": i, "enabled": true, "tags": []string{"a", "b"}, "description": strings.Repeat("d", 40)})
		if i%50 == 0 {
			b, _ := json.Marshal(map[string]interface{}{"items": items})
			if len(b) >= n {
				return b
			}
		}
	}
}

// jsonServer serves body as JSON at every path.
func jsonServer(t *testing.T, body []byte) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// countingStore misses on every read and counts the values written, which the resolver does
// once it has decoded a value.
type countingStore struct{ writes atomic.Int64 }

func (s *countingStore) Read(context.Context, string, time.Duration) (process.SourceCacheRead, error) {
	return process.SourceCacheRead{}, nil
}

func (s *countingStore) Write(context.Context, string, string, map[string]interface{}, process.SourceCacheWriteMeta) error {
	s.writes.Add(1)
	return nil
}

// httpBindingsContext declares n http-get bindings of srv, each its own URL.
func httpBindingsContext(t *testing.T, n int, srv *httptest.Server, store process.SourceCacheStore) (wfprocess.Context, map[string]interface{}) {
	t.Helper()
	bindings := map[string]map[string]interface{}{}
	types := map[string]string{}
	props := map[string]interface{}{}
	for i := 0; i < n; i++ {
		name := fmt.Sprintf("big%d", i)
		bindings[name] = map[string]interface{}{"url": fmt.Sprintf("%s/%d", srv.URL, i)}
		types[name] = "hg"
		props[fmt.Sprintf("p%d", i)] = fmt.Sprintf("$(source.%s.content.items[0].name)", name)
	}
	pCtx := process.NewContext(process.ContextData{Namespace: "default", CompName: "web", AppName: "app"})
	pCtx.PushData(process.ContextAppSources, bindings)
	pCtx.PushData(process.ContextAppSourceTypes, types)
	pCtx.PushData(process.ContextAppSourceTemplates, map[string]string{"hg": httpGetTemplate})
	if store != nil {
		pCtx.PushData(process.ContextAppSourceCacheStore, store)
	}
	return pCtx, props
}

func newTestResolver(pCtx wfprocess.Context) *sourceResolver {
	return newSourceResolver(pCtx.GetCtx(), contextValuesFor(pCtx), SurfaceComponent, sourceInputsFromContext(pCtx))
}

// decodedSizeOf is what one value of body is charged once decoded.
func decodedSizeOf(t *testing.T, srv *httptest.Server) int64 {
	t.Helper()
	pCtx, _ := httpBindingsContext(t, 1, srv, nil)
	v, err := newTestResolver(pCtx).resolve("big0")
	require.NoError(t, err)
	return estimateSize(v)
}

// withEvalGate gives the test its own evaluation gate.
func withEvalGate(t *testing.T) *evalGate {
	t.Helper()
	prev := sourceEvalGate
	g := newEvalGate()
	sourceEvalGate = g
	t.Cleanup(func() { sourceEvalGate = prev })
	return g
}

// A response is reserved against the render's budget when it has been read, before CUE parses
// it: the value that does not fit fails the render with the budget error and is never decoded.
// Charging only the decoded value let a render parse every one of its values first, at about a
// hundred times its size each, which is what took the controller past its memory limit.
func TestRenderReservesAResponseBeforeDecodingIt(t *testing.T) {
	withEvalGate(t)
	body := structuredBody(32 << 10)
	srv := jsonServer(t, body)
	decoded := decodedSizeOf(t, srv)
	read := int64(len(body))
	require.Greater(t, decoded, 4*read, "a structured value decodes to several times its JSON")
	require.LessOrEqual(t, decoded, decodedBytesPerReadByte*read, "this shape decodes to no more than it is reserved at")

	// Seven values fit once decoded; the eighth's reservation does not.
	budget := 7*decoded + 4*read

	t.Run("lazy", func(t *testing.T) {
		withResolvedBytesBudget(t, budget)
		store := &countingStore{}
		pCtx, props := httpBindingsContext(t, 8, srv, store)
		r := newTestResolver(pCtx)
		_, err := resolveSourceNode(props, r)
		require.Error(t, err)
		assert.Contains(t, err.Error(), fmt.Sprintf("limit of %d bytes", budget))
		assert.Contains(t, err.Error(), "read fewer or smaller sources")
		assert.Equal(t, int64(7), store.writes.Load(), "the value over the budget is refused before it is decoded")
		assert.LessOrEqual(t, r.budget.used, budget)

		failed := 0
		for _, s := range r.statuses {
			if s.Phase == PhaseFailed {
				failed++
			}
		}
		assert.Equal(t, 1, failed)
	})

	t.Run("prefetch", func(t *testing.T) {
		withResolvedBytesBudget(t, budget)
		store := &countingStore{}
		pCtx, props := httpBindingsContext(t, 8, srv, store)
		r := newTestResolver(pCtx)
		var peak atomic.Int64
		budgetUsedHook = func(used int64) {
			for {
				cur := peak.Load()
				if used <= cur || peak.CompareAndSwap(cur, used) {
					return
				}
			}
		}
		t.Cleanup(func() { budgetUsedHook = nil })

		r.prefetch(props)
		assert.LessOrEqual(t, store.writes.Load(), int64(7), "prefetch decodes no more values than the budget holds")
		assert.LessOrEqual(t, peak.Load(), budget, "reservations and kept values stay within the budget")
		assert.Empty(t, r.resolved, "a prefetch that overflows keeps nothing")
		assert.Zero(t, r.budget.used, "and gives back everything it reserved")

		_, err := resolveSourceNode(props, r)
		require.Error(t, err)
		assert.Contains(t, err.Error(), fmt.Sprintf("limit of %d bytes", budget))
	})
}

// A budget refusal is not an upstream failure: it does not hold the source's refresh back for
// other Applications, and it is reported as the budget error rather than as a compile failure.
func TestBudgetRefusalHoldsNoRefresh(t *testing.T) {
	forgetRefreshBackoffs()
	t.Cleanup(forgetRefreshBackoffs)
	withEvalGate(t)
	body := structuredBody(32 << 10)
	srv := jsonServer(t, body)
	withResolvedBytesBudget(t, int64(len(body)))
	pCtx, _ := httpBindingsContext(t, 1, srv, &countingStore{})
	r := newTestResolver(pCtx)
	_, err := r.resolve("big0")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "read fewer or smaller sources")
	assert.NotContains(t, err.Error(), "compile source definition")
	// The cache key is a prefix and a hash of the identity, so it is read back from the status
	// the refusal set, as resolve keyed it, rather than assumed.
	key := r.statuses["big0"].Config
	require.NotEmpty(t, key)
	require.NotEqual(t, "hg", key, "the key is the hashed cache identity, not the type's prefix")
	_, held := heldRefresh(key, time.Now())
	assert.False(t, held, "a budget refusal puts no hold on the source")
	assert.Zero(t, r.budget.used)
}

// A budget refusal backs off like any failed refresh, for the Application it refused: the next
// render reports the refusal without fetching the response again (each reconcile fetched it,
// about once a second). Another Application reading the same entry is not held by it, and a
// prefetch, whose refusals depend on the order its bindings arrived in, records no hold.
func TestBudgetRefusalBacksOffForItsApplication(t *testing.T) {
	forgetRefreshBackoffs()
	t.Cleanup(forgetRefreshBackoffs)
	withEvalGate(t)
	body := structuredBody(32 << 10)
	var gets atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		gets.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)
	withResolvedBytesBudget(t, int64(len(body)))

	render := func(app string) error {
		pCtx, _ := httpBindingsContext(t, 1, srv, &countingStore{})
		pCtx.PushData(process.ContextAppName, app)
		_, err := newTestResolver(pCtx).resolve("big0")
		return err
	}

	err := render("app")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "read fewer or smaller sources")
	require.Equal(t, int64(1), gets.Load())

	for i := 0; i < 3; i++ {
		err = render("app")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "read fewer or smaller sources", "the held render reports the refusal")
		assert.Contains(t, err.Error(), "next attempt in")
	}
	assert.Equal(t, int64(1), gets.Load(), "the refused Application does not fetch again while held")

	require.Error(t, render("other"))
	assert.Equal(t, int64(2), gets.Load(), "another Application is not held by it")

	t.Run("prefetch records no hold", func(t *testing.T) {
		forgetRefreshBackoffs()
		gets.Store(0)
		pCtx, props := httpBindingsContext(t, 2, srv, &countingStore{})
		pCtx.PushData(process.ContextAppName, "prefetched")
		r := newTestResolver(pCtx)
		r.prefetch(props)
		// Once the first response is refused prefetch starts nothing more, so whether the
		// second worker fetched first is the scheduler's choice.
		prefetched := gets.Load()
		require.GreaterOrEqual(t, prefetched, int64(1))
		require.LessOrEqual(t, prefetched, int64(2))
		assert.Zero(t, refreshBackoffs.Len(), "a prefetch refusal holds nothing")
		_, err := resolveSourceNode(props, r)
		require.Error(t, err)
		assert.Equal(t, prefetched+1, gets.Load(), "the lazy path fetches the binding it refuses once")
		assert.Equal(t, 1, refreshBackoffs.Len(), "and holds it")
	})
}

// Parsing a response in CUE costs about a hundred times its size while it runs, and a render
// parses up to eight at once. The process-wide gate bounds the responses being parsed at once,
// across every render: the others wait for room instead of all running together.
func TestResponsesBeingDecodedAreBoundedAcrossTheProcess(t *testing.T) {
	g := withEvalGate(t)
	body := structuredBody(16 << 10)
	read := int64(len(body))

	// The first eight requests (prefetch's) are answered together, so all eight responses
	// reach the gate at about the same time.
	var arrived atomic.Int64
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if n := arrived.Add(1); n == 8 {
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

	// Room for three responses being decoded at once, and for all eight values once decoded.
	limit := 3 * evalBytesPerReadByte * read
	g.limit = func() int64 { return limit }
	withResolvedBytesBudget(t, 10*decodedBytesPerReadByte*read)

	var peak atomic.Int64
	var acquired atomic.Int64
	evalGateHook = func(used int64) {
		acquired.Add(1)
		for {
			cur := peak.Load()
			if used <= cur || peak.CompareAndSwap(cur, used) {
				return
			}
		}
	}
	t.Cleanup(func() { evalGateHook = nil })

	pCtx, props := httpBindingsContext(t, 8, srv, nil)
	r := newTestResolver(pCtx)
	r.prefetch(props)
	out, err := resolveSourceNode(props, r)
	require.NoError(t, err, "the render waits for room rather than failing")
	assert.Equal(t, "item-0", out.(map[string]interface{})["p7"])
	assert.Equal(t, int64(8), acquired.Load(), "every response passed the gate")
	assert.LessOrEqual(t, peak.Load(), limit, "no more than the gate's budget was being decoded at once")
	assert.Zero(t, g.used, "everything was given back")
}

// gateWatchingStore records what the evaluation gate holds while each value is written. The
// persistent store renders a value through its Config template on write, a CUE evaluation that
// costs more than the parse did.
type gateWatchingStore struct {
	countingStore
	g          *evalGate
	heldAtLast atomic.Int64
}

func (s *gateWatchingStore) Write(ctx context.Context, key, sourceType string, data map[string]interface{}, meta process.SourceCacheWriteMeta) error {
	s.g.mu.Lock()
	s.heldAtLast.Store(s.g.used)
	s.g.mu.Unlock()
	return s.countingStore.Write(ctx, key, sourceType, data, meta)
}

// A resolution keeps its room in the evaluation gate until its value is written to the source
// cache, and only then gives it back. The persistent write renders the value through CUE again,
// at more heap than the parse (a 700 KiB value peaks near 120 MiB); it ran after the room was
// given back, so prefetch's bindings could all be writing at once, unbounded, which is what
// took the controller past its memory limit with 32 large bindings.
func TestTheCacheWriteHoldsTheEvalGate(t *testing.T) {
	forgetRefreshBackoffs()
	t.Cleanup(forgetRefreshBackoffs)
	g := withEvalGate(t)
	body := structuredBody(16 << 10)
	srv := jsonServer(t, body)
	store := &gateWatchingStore{g: g}
	pCtx, _ := httpBindingsContext(t, 1, srv, store)
	r := newTestResolver(pCtx)
	_, err := r.resolve("big0")
	require.NoError(t, err)
	require.Equal(t, int64(1), store.writes.Load())
	assert.GreaterOrEqual(t, store.heldAtLast.Load(), int64(evalBytesPerReadByte*len(body)), "the write runs inside the gate")
	assert.Zero(t, g.used, "and the room is given back once it is written")
}

// The gate's rules, step by step: a reservation that holds nothing waits for room; one whose
// resolution already holds some takes what it needs when it fits beside the others, as long as
// its own total fits the budget (TestEvalGateNeverRunsPastItsLimit has it waiting when it does not
// fit); one that could never fit fails at once.
func TestEvalGateRules(t *testing.T) {
	g := newEvalGate()
	const limit = 100
	g.limit = func() int64 { return limit }
	ctx := context.Background()

	a, b := &evalHolder{}, &evalHolder{}
	require.NoError(t, g.acquire(ctx, a, 60))

	waiting := make(chan struct{})
	evalGateWaitHook = func() { close(waiting) }
	t.Cleanup(func() { evalGateWaitHook = nil })
	done := make(chan error, 1)
	go func() { done <- g.acquire(ctx, b, 60) }()
	<-waiting
	select {
	case err := <-done:
		t.Fatalf("a reservation that does not fit waits; got %v", err)
	default:
	}

	// a already holds 60 and the 40 left fit, so it takes them ahead of b: its own 100 fits, 101
	// would not.
	require.NoError(t, g.acquire(ctx, a, 40))
	err := g.acquire(ctx, a, 1)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "limit of 100 bytes")

	g.release(a)
	require.NoError(t, <-done, "released room goes to the waiter")
	assert.Equal(t, int64(60), g.used)
	g.release(b)
	assert.Zero(t, g.used)

	err = g.acquire(ctx, &evalHolder{}, limit+1)
	require.Error(t, err, "a response that could never fit fails at once")
	assert.Contains(t, err.Error(), "--source-cache-max-bytes")

	// A waiter gives up with its context.
	require.NoError(t, g.acquire(ctx, a, limit))
	cctx, cancel := context.WithCancel(ctx)
	evalGateWaitHook = func() { cancel() }
	err = g.acquire(cctx, &evalHolder{}, 1)
	require.ErrorIs(t, err, context.Canceled)
	g.release(a)
	assert.Zero(t, g.used)
}

// The gate is a strict bound, also for a resolution that already holds room and reads another
// response: it waits for room instead of taking it past the limit. Only one such resolution waits
// at a time, ahead of new ones, so two that each hold part cannot wait for each other: a second
// one that cannot have its room at once fails with the budget error instead, and gives back what
// it holds when its resolution ends.
func TestEvalGateNeverRunsPastItsLimit(t *testing.T) {
	g := newEvalGate()
	const limit = 100
	g.limit = func() int64 { return limit }
	ctx := context.Background()
	var peak atomic.Int64
	evalGateHook = func(used int64) {
		if used > peak.Load() {
			peak.Store(used)
		}
	}
	waits := make(chan struct{}, 4)
	evalGateWaitHook = func() { waits <- struct{}{} }
	t.Cleanup(func() { evalGateHook, evalGateWaitHook = nil, nil })

	a, b, c := &evalHolder{}, &evalHolder{}, &evalHolder{}
	require.NoError(t, g.acquire(ctx, a, 60))
	require.NoError(t, g.acquire(ctx, b, 40))

	// a reads a second response: its own 90 fits the limit, but the gate is full, so it waits.
	// waiting fails the test if the acquire returns instead of waiting.
	waiting := func(done chan error, who string) {
		t.Helper()
		select {
		case <-waits:
		case err := <-done:
			t.Fatalf("%s did not wait for room: %v", who, err)
		case <-time.After(30 * time.Second):
			t.Fatalf("%s neither waited nor returned", who)
		}
	}
	aDone := make(chan error, 1)
	go func() { aDone <- g.acquire(ctx, a, 30) }()
	waiting(aDone, "a")
	// c, a new resolution, waits too, behind a.
	cDone := make(chan error, 1)
	go func() { cDone <- g.acquire(ctx, c, 20) }()
	waiting(cDone, "c")
	// b, which holds room as well, cannot wait while a does: it fails at once.
	err := g.acquire(ctx, b, 10)
	require.Error(t, err)
	assert.NotErrorIs(t, err, context.Canceled)
	assert.Contains(t, err.Error(), "limit of 100 bytes")
	select {
	case err := <-aDone:
		t.Fatalf("a took room past the limit: %v", err)
	case err := <-cDone:
		t.Fatalf("c took room past the limit: %v", err)
	default:
	}
	g.mu.Lock()
	assert.Equal(t, int64(limit), g.used)
	g.mu.Unlock()

	// b's resolution ends: a, waiting while it holds, has its room first; c, which would not fit
	// beside it, waits on.
	g.release(b)
	require.NoError(t, <-aDone)
	select {
	case err := <-cDone:
		t.Fatalf("c was let in past the limit: %v", err)
	default:
	}
	g.release(a)
	require.NoError(t, <-cDone)
	g.release(c)
	assert.Zero(t, g.used)
	assert.LessOrEqual(t, peak.Load(), int64(limit), "the gate never held more than its limit")
}

// The gate is four times --source-cache-max-bytes, and never less than 256 MiB, so lowering the
// flag to save cache memory does not start refusing responses parsed before.
func TestEvalBudgetFollowsTheFlag(t *testing.T) {
	withResolvedBytesBudget(t, DefaultSourceCacheMaxBytes)
	assert.Equal(t, int64(256<<20), evalBudget())
	withResolvedBytesBudget(t, 16<<20)
	assert.Equal(t, int64(256<<20), evalBudget())
	withResolvedBytesBudget(t, 128<<20)
	assert.Equal(t, int64(512<<20), evalBudget())
}

// gateWaitCompiler stands in for a template whose response reaches the evaluation gate while the
// gate is full and the render's context ends during the wait, as a render deadline does.
type gateWaitCompiler struct{ failingCompiler }

func (c *gateWaitCompiler) CompileString(ctx context.Context, _ string) (cue.Value, error) {
	c.attempts++
	waitCtx, cancel := context.WithCancel(ctx)
	cancel()
	if err := readbudget.Reserve(waitCtx, 1); err != nil {
		return cue.Value{}, err
	}
	return cue.Value{}, errors.New("the reservation was expected to wait and be cancelled")
}

// A gate wait that the render's context ends is not a budget refusal: the source did not ask for
// more than the render may hold, so the stale value is served where the definition allows it,
// as for any other refresh that did not finish.
func TestAGateWaitCancelledByTheContextServesStale(t *testing.T) {
	forgetRefreshBackoffs()
	t.Cleanup(forgetRefreshBackoffs)
	g := withEvalGate(t)
	g.limit = func() int64 { return evalBytesPerReadByte }
	// Another resolution holds the whole gate, so this one waits.
	other := &evalHolder{}
	require.NoError(t, g.acquire(context.Background(), other, evalBytesPerReadByte))
	t.Cleanup(func() { g.release(other) })

	c := &gateWaitCompiler{}
	r := backoffResolver(c)
	got, err := r.resolve("cfg")
	require.NoError(t, err, "the stale value is served")
	assert.Equal(t, map[string]interface{}{"host": "db.internal"}, got)
	assert.Equal(t, 1, c.attempts)
	assert.False(t, r.budgetRefused, "a cancelled wait is not a budget refusal")
	assert.Equal(t, r.reservedFor["cfg"], r.budget.used, "what was reserved is left for the served value's charge to settle")
	assert.Equal(t, int64(evalBytesPerReadByte), g.used, "the gate holds only the other resolution's room")
}

// A response the evaluation gate refused because other renders held its room depends on the
// process's load, which changes within seconds, so the Application's hold lasts only while the
// gate could not grant what was refused: the next render asks again once it could. While the
// gate stays full it does not, so the Application is not fetching on every reconcile. A
// refusal for the render's own budget is held for the whole wait, whatever the gate holds.
func TestAGateBusyRefusalIsHeldOnlyWhileTheGateIsFull(t *testing.T) {
	forgetRefreshBackoffs()
	t.Cleanup(forgetRefreshBackoffs)
	g := withEvalGate(t)
	g.limit = func() int64 { return 1000 }
	ctx := context.Background()

	var a, b evalHolder
	require.NoError(t, g.acquire(ctx, &a, 600))
	require.NoError(t, g.acquire(ctx, &b, 100))
	g.mu.Lock()
	g.upgrading = &evalHolder{held: 1} // another render waiting for room while it holds some
	g.mu.Unlock()
	err := g.acquire(ctx, &b, 400)
	var busy *evalGateBusyError
	require.ErrorAs(t, err, &busy, "b's second response is refused for the others' load")
	require.Equal(t, int64(500), busy.needs, "what b needed in all")

	now := time.Now()
	recordRefreshFailureSince("busy", time.Hour, now, now, fmt.Errorf("source %q: %w", "big0", err), false)
	recordRefreshFailureSince("over", time.Hour, now, now, errors.New("over the render's budget"), false)
	require.True(t, backoffHoldsRefresh("busy", now), "held while the gate is full")

	g.release(&b)
	g.mu.Lock()
	g.upgrading = nil
	g.mu.Unlock()
	require.True(t, backoffHoldsRefresh("busy", now), "600 held, so 500 more still does not fit")

	g.release(&a)
	require.False(t, backoffHoldsRefresh("busy", now), "the gate could grant it now, so the next render asks")
	require.True(t, backoffHoldsRefresh("over", now), "a refusal for the render's budget waits out its hold")
}

// A binding this Application's last render could not take is held for the budget, and the
// render it is part of fails on it. Prefetch keeps nothing for that render: holding the other
// values until it fails is memory the budget refused it.
func TestPrefetchKeepsNothingWhenABindingIsHeldForTheBudget(t *testing.T) {
	forgetRefreshBackoffs()
	t.Cleanup(forgetRefreshBackoffs)
	withEvalGate(t)
	body := structuredBody(32 << 10)
	srv := jsonServer(t, body)
	decoded := decodedSizeOf(t, srv)
	read := int64(len(body))
	pCtx, props := httpBindingsContext(t, 8, srv, &countingStore{})

	// The last render took seven values and was refused the eighth, which is now held.
	withResolvedBytesBudget(t, 7*decoded+4*read)
	_, err := resolveSourceNode(props, newTestResolver(pCtx))
	require.Error(t, err)

	// This render's budget holds every value, so the held one is all that stops it.
	withResolvedBytesBudget(t, 100*decoded)
	r := newTestResolver(pCtx)
	r.prefetch(props)
	assert.Empty(t, r.resolved, "a prefetch with a binding held for the budget keeps nothing")
	assert.Zero(t, r.budget.held(), "and gives back everything it reserved")

	_, err = resolveSourceNode(props, r)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "refused for the budget")
}
