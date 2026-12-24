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
package health

import (
	"fmt"
	"maps"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/runtime"
)

// evaluations swaps in an empty cache of the given size for the test, and
// returns how many evaluations have been run rather than remembered.
func evaluations(t testing.TB, size int) *int {
	n, before := 0, results
	results = newResultCache(size)
	results.evaluated = func() { n++ }
	t.Cleanup(func() { results = before })
	return &n
}

const (
	readyHealth  = `isHealth: context.output.status.readyReplicas == parameter.want`
	readyCustom  = `message: "\(context.output.status.readyReplicas) ready"`
	readyDetails = `ready: context.output.status.readyReplicas`
)

func readyRequest() *StatusRequest {
	return &StatusRequest{Health: readyHealth, Custom: readyCustom, Details: readyDetails, Parameter: map[string]interface{}{"want": 3}}
}

func TestGetStatusEvaluatesTheSameInputOnce(t *testing.T) {
	n := evaluations(t, 1<<20)
	want := &StatusResult{Healthy: true, Message: "3 ready", Details: map[string]string{"ready": "3"}}
	for i := 0; i < 3; i++ {
		got, err := GetStatus(benchContext(), readyRequest())
		require.NoError(t, err)
		require.Equal(t, want, got)
		// What a caller does with its result stays with that caller.
		got.Healthy, got.Message, got.Details["ready"] = false, "", "0"
	}
	require.Equal(t, 1, *n)
}

func TestGetStatusEvaluatesAnyChange(t *testing.T) {
	set := func(value interface{}, path ...string) func(map[string]interface{}, *StatusRequest) {
		return func(ctx map[string]interface{}, _ *StatusRequest) {
			m := ctx
			for _, p := range path[:len(path)-1] {
				next, ok := m[p].(map[string]interface{})
				if !ok {
					next = map[string]interface{}{}
					m[p] = next
				}
				m = next
			}
			m[path[len(path)-1]] = value
		}
	}
	for name, change := range map[string]func(map[string]interface{}, *StatusRequest){
		"the live status":            set(2, "output", "status", "readyReplicas"),
		"an annotation":              set("true", "output", "metadata", "annotations", "a"),
		"the resourceVersion alone":  set("2", "output", "metadata", "resourceVersion"),
		"another output":             set(map[string]interface{}{"kind": "Service"}, "outputs", "svc"),
		"the Application's revision": set("app-v2", "appRevision"),
		"a parameter":                func(_ map[string]interface{}, r *StatusRequest) { r.Parameter["want"] = 4 },
		"no parameters":              func(_ map[string]interface{}, r *StatusRequest) { r.Parameter = nil },
		"the health policy":          func(_ map[string]interface{}, r *StatusRequest) { r.Health += " " },
		"the message":                func(_ map[string]interface{}, r *StatusRequest) { r.Custom += " " },
		"the details":                func(_ map[string]interface{}, r *StatusRequest) { r.Details += " " },
		"an ancestor":                func(_ map[string]interface{}, r *StatusRequest) { r.Ancestors = []Snippets{{}} },
		"text moved between snippets": func(_ map[string]interface{}, r *StatusRequest) {
			r.Health, r.Custom = r.Health+"\n"+r.Custom, ""
		},
	} {
		t.Run(name, func(t *testing.T) {
			n := evaluations(t, 1<<20)
			_, err := GetStatus(benchContext(), readyRequest())
			require.NoError(t, err)
			ctx, req := benchContext(), readyRequest()
			change(ctx, req)
			got, gotErr := GetStatus(ctx, req)
			require.Equal(t, 2, *n)

			ctx, req = benchContext(), readyRequest()
			change(ctx, req)
			want, wantErr := evaluateStatus(ctx, req)
			require.Equal(t, want, got)
			require.Equal(t, fmt.Sprint(wantErr), fmt.Sprint(gotErr))
		})
	}
}

func TestGetStatusDoesNotRememberAnError(t *testing.T) {
	n := evaluations(t, 1<<20)
	for i := 1; i <= 2; i++ {
		_, err := GetStatus(benchContext(), &StatusRequest{Health: `isHealth: context.output.nope`})
		require.Error(t, err)
		require.Equal(t, i, *n)
	}
	require.Zero(t, results.used)
}

// kstatus reads the clock: a Pod nothing can schedule fails once it is old
// enough, though the Pod itself has not changed. So it is evaluated every time.
func TestGetStatusDoesNotRememberKStatus(t *testing.T) {
	for name, req := range map[string]*StatusRequest{
		"its own":   {Health: "kstatus: enabled: true"},
		"inherited": {Health: "isHealth: true", Ancestors: []Snippets{{Health: "kstatus: enabled: true"}}},
	} {
		t.Run(name, func(t *testing.T) {
			n := evaluations(t, 1<<20)
			for i := 1; i <= 2; i++ {
				_, err := GetStatus(benchContext(), req)
				require.NoError(t, err)
				require.Equal(t, i, *n)
			}
			require.Zero(t, results.used)
		})
	}
}

func TestGetStatusLeavesItsContextAlone(t *testing.T) {
	for name, status := range map[string]interface{}{
		"no status": nil,
		"a status":  map[string]interface{}{"phase": "running"},
	} {
		t.Run(name, func(t *testing.T) {
			n := evaluations(t, 1<<20)
			build := func() map[string]interface{} {
				ctx := benchContext()
				if status != nil {
					ctx["status"] = maps.Clone(status.(map[string]interface{}))
				}
				return ctx
			}
			ctx := build()
			for i := 0; i < 2; i++ {
				_, err := GetStatus(ctx, readyRequest())
				require.NoError(t, err)
				require.Equal(t, build(), ctx)
			}
			require.Equal(t, 1, *n, "a context used again is the same input")
			_, err := GetStatus(ctx, &StatusRequest{Health: "kstatus: enabled: true"})
			require.NoError(t, err)
			require.Equal(t, build(), ctx)
		})
	}
}

func TestResultCacheKeepsToItsSize(t *testing.T) {
	c := newResultCache(4 * (resultOverhead + 100))
	key := func(i int) (k resultKey) { k[0], k[1] = byte(i), byte(i>>8); return k }
	result := func(size int) *StatusResult { return &StatusResult{Message: strings.Repeat("m", size)} }
	for i := 0; i < 1000; i++ {
		c.add(key(i), result(100))
		require.LessOrEqual(t, c.used, c.size)
	}
	require.Equal(t, 4, c.entries.Len())
	_, ok := c.get(key(996))
	require.True(t, ok)
	c.add(key(1000), result(100))
	_, ok = c.get(key(996))
	require.True(t, ok, "read last, so kept")
	_, ok = c.get(key(997))
	require.False(t, ok, "the least recently used goes first")

	c.add(key(1000), result(100))
	require.Equal(t, 4*(resultOverhead+100), c.used, "the same key twice counts once")
	c.add(key(1001), &StatusResult{Details: map[string]string{"k": strings.Repeat("v", c.size)}})
	require.Equal(t, 4, c.entries.Len(), "a result as large as the cache does not empty it")
}

func TestGetStatusConcurrently(t *testing.T) {
	evaluations(t, 20*(resultOverhead+100))
	results.evaluated = func() {}
	var wg sync.WaitGroup
	for w := 0; w < 8; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 100; i++ {
				ctx := benchContext()
				ctx["output"].(map[string]interface{})["status"].(map[string]interface{})["readyReplicas"] = i % 40
				got, err := GetStatus(ctx, readyRequest())
				if err != nil || got.Message != fmt.Sprintf("%d ready", i%40) || got.Healthy != (i%40 == 3) {
					t.Errorf("%d: %+v %v", i%40, got, err)
					return
				}
				got.Details["ready"] = "changed"
			}
		}()
	}
	wg.Wait()
}

func BenchmarkGetStatus(b *testing.B) {
	base := benchContext()
	for name, change := range map[string]bool{"unchanged": false, "changed": true} {
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			i := 0
			for b.Loop() {
				ctx := maps.Clone(base)
				if change {
					i++
					out := runtime.DeepCopyJSON(map[string]interface{}{"status": map[string]interface{}{"readyReplicas": int64(i)}})
					maps.Copy(out, map[string]interface{}{"kind": "Deployment"})
					ctx["output"] = out
				}
				if _, err := GetStatus(ctx, readyRequest()); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
