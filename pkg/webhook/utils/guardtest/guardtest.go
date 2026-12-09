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

// Package guardtest holds what the admission handlers' tests share to check
// that submitted CUE is evaluated within a budget. It is used by
// tests only.
package guardtest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	goruntime "runtime"
	"runtime/metrics"
	"strings"
	"testing"
	"time"

	admissionv1 "k8s.io/api/admission/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	"github.com/oam-dev/kubevela/pkg/utils/subproc"
)

// Case is a sub-kilobyte template whose evaluation grows exponentially.
type Case struct {
	Name     string
	Template string
	// Env is set for the case. The child takes CUE_* from the parent, so
	// CUE_EXPERIMENT selects the evaluator the child runs.
	Env map[string]string
}

// Cases are the expensive templates. Doubling a list is shared structure under
// evalv3, where validating it stays cheap, so it is judged under evalv2, which
// the vela-core chart selects with CUE_EXPERIMENT=evalv3=0.
var Cases = []Case{
	{Name: "doubling string", Template: Doubling(func(prev string) string { return prev + " + " + prev })},
	{Name: "nested comprehension", Template: `L: [for i, _ in [0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0] {i}]
out: [for a in L for b in L for c in L for d in L for e in L for f in L {a + b + c + d + e + f}]
`},
	{
		Name:     "doubling list (evalv2)",
		Template: Doubling(func(prev string) string { return "[" + prev + ", " + prev + "]" }),
		Env:      map[string]string{"CUE_EXPERIMENT": "evalv3=0"},
	},
}

// Doubling returns a0: "x" then a1 to a40, each built from the one before.
func Doubling(next func(prev string) string) string {
	var b strings.Builder
	b.WriteString("a0: \"x\"\n")
	for i := 1; i <= 40; i++ {
		fmt.Fprintf(&b, "a%d: %s\n", i, next(fmt.Sprintf("a%d", i-1)))
	}
	return b.String()
}

// Budget is what handler tests run the guard with: enough for a real
// template, small and quick enough not to load a shared machine.
var Budget = subproc.Limits{Memory: 128 << 20, Timeout: 2 * time.Second}

// Prompt is how long a denial may take: well under the API server's 10s
// webhook timeout.
var Prompt = Budget.Timeout + 2*time.Second

// Denial is a fragment of every budget denial's message.
const Denial = "exceeded the admission"

// Enable turns the guard on for t with Budget. The test binary's TestMain must
// call subproc.MaybeRunChild first.
func Enable(t *testing.T) {
	t.Helper()
	prev := subproc.SetEnabled(true)
	prevLimits := subproc.DefaultLimits()
	subproc.SetDefaultLimits(Budget)
	// Budget refusals are remembered for a while, a time refusal on a loaded
	// machine too: each test starts from what it evaluates itself.
	subproc.ForgetResultsForTest()
	t.Cleanup(func() {
		subproc.SetEnabled(prev)
		subproc.SetDefaultLimits(prevLimits)
	})
}

// Run runs each case as a subtest, with its environment set, and checks that
// check takes no longer than Prompt.
func Run(t *testing.T, check func(t *testing.T, template string)) {
	t.Helper()
	Enable(t)
	for _, c := range Cases {
		t.Run(c.Name, func(t *testing.T) {
			if len(c.Template) > 1024 {
				t.Fatalf("template is %d bytes, want sub-kilobyte", len(c.Template))
			}
			for k, v := range c.Env {
				t.Setenv(k, v)
			}
			start := time.Now()
			check(t, c.Template)
			if d := time.Since(start); d > Prompt {
				t.Fatalf("took %s, want under %s", d, Prompt)
			}
		})
	}
}

// opHold sleeps in the definition child slot (subproc.DefaultSlot), so a test
// can keep it taken. Registered in init, so the test binary, which is its own
// child, has it too.
const opHold = "guardtest/hold"

func init() {
	subproc.Register(opHold, func([]byte) error {
		time.Sleep(time.Hour)
		return nil
	})
}

// HoldDefinitionSlot keeps the definition and ConfigTemplate child slot taken
// until t ends: a guard that asks for it is then refused as busy at its
// deadline.
func HoldDefinitionSlot(t *testing.T) {
	t.Helper()
	// A deadline of its own: without one, Run assumes the default request
	// deadline and the hold child is killed after about 10s.
	ctx, release := context.WithTimeout(context.Background(), time.Hour)
	before := subproc.Spawns()
	held := make(chan error, 1)
	go func() {
		held <- subproc.Run(ctx, opHold, nil, subproc.Limits{Memory: 512 << 20, Timeout: time.Hour})
	}()
	deadline := time.Now().Add(5 * time.Second)
	for subproc.Spawns() == before {
		if time.Now().After(deadline) {
			t.Fatal("the hold child did not start")
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Cleanup(func() {
		release()
		if err := <-held; !errors.Is(err, context.Canceled) {
			t.Errorf("the hold child ended before it was released: %v", err)
		}
	})
}

// Handler is an admission handler's Handle.
type Handler func(ctx context.Context, req admission.Request) admission.Response

// CheckMetadataOnlyUpdate checks that an UPDATE of a definition or
// ConfigTemplate that changes only its labels (as keep.sh and GitOps tools do
// to every built-in definition) evaluates its template neither in the child
// nor in-process. build returns the object with the given template, its
// TypeMeta set.
//
// With a cheap template: the update is admitted at once while the child slot
// is held, spawning nothing, and a CREATE of the same object is refused as
// busy (so the hold is real). With the expensive doubling template, as stored
// before the guard existed: the update is admitted, spawning nothing and
// allocating little. A watchdog exits the test binary if its heap passes
// 512MiB, so a regression that evaluates the template in-process fails the
// test instead of exhausting the machine.
func CheckMetadataOnlyUpdate(t *testing.T, handle Handler, gvr metav1.GroupVersionResource, cheap string, build func(template string) runtime.Object) {
	t.Helper()
	Enable(t)
	// A success remembered from another test would admit the object without a
	// child either way.
	subproc.ForgetResultsForTest()
	stop := heapWatchdog(512 << 20)
	defer stop()

	t.Run("cheap template, slot held", func(t *testing.T) {
		HoldDefinitionSlot(t)
		obj := build(cheap)
		// A deadline that leaves a second to wait for the slot.
		ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
		defer cancel()
		before := subproc.Spawns()
		start := time.Now()
		resp := handle(ctx, metadataOnlyUpdate(t, gvr, obj))
		if !resp.Allowed {
			t.Fatalf("metadata-only update refused: %v", resp.Result)
		}
		if n := subproc.Spawns() - before; n != 0 {
			t.Fatalf("metadata-only update spawned %d children", n)
		}
		if d := time.Since(start); d > time.Second {
			t.Fatalf("metadata-only update took %s", d)
		}
		ctx2, cancel2 := context.WithTimeout(context.Background(), 1500*time.Millisecond)
		defer cancel2()
		resp = handle(ctx2, request(t, admissionv1.Create, gvr, obj, nil))
		if resp.Allowed || resp.Result == nil || !strings.Contains(resp.Result.Message, "busy") {
			t.Fatalf("a create while the slot is held: want refused as busy, got %v", resp.Result)
		}
	})

	t.Run("expensive stored template", func(t *testing.T) {
		obj := build(Cases[0].Template)
		var before, after goruntime.MemStats
		goruntime.GC()
		goruntime.ReadMemStats(&before)
		spawns := subproc.Spawns()
		resp := handle(context.Background(), metadataOnlyUpdate(t, gvr, obj))
		goruntime.ReadMemStats(&after)
		if !resp.Allowed {
			t.Fatalf("metadata-only update of a stored template refused: %v", resp.Result)
		}
		if n := subproc.Spawns() - spawns; n != 0 {
			t.Fatalf("metadata-only update spawned %d children", n)
		}
		// Decoding and comparing the objects takes well under this; evaluating
		// the doubling template takes gigabytes.
		if alloc := after.TotalAlloc - before.TotalAlloc; alloc > 32<<20 {
			t.Fatalf("metadata-only update allocated %dMiB: the template was evaluated in-process", alloc>>20)
		}
	})
}

// metadataOnlyUpdate is an UPDATE of obj whose only change is a label.
func metadataOnlyUpdate(t *testing.T, gvr metav1.GroupVersionResource, obj runtime.Object) admission.Request {
	t.Helper()
	old := obj.DeepCopyObject()
	setLabels(t, old, map[string]string{"keep": "1"})
	updated := obj.DeepCopyObject()
	setLabels(t, updated, map[string]string{"keep": "2"})
	return request(t, admissionv1.Update, gvr, updated, old)
}

// heapWatchdog exits the process if its live heap passes limit, and returns
// a function stopping the watch.
func heapWatchdog(limit uint64) (stop func()) {
	done := make(chan struct{})
	go func() {
		sample := []metrics.Sample{{Name: "/memory/classes/heap/objects:bytes"}}
		tick := time.NewTicker(10 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-done:
				return
			case <-tick.C:
			}
			metrics.Read(sample)
			if sample[0].Value.Kind() == metrics.KindUint64 && sample[0].Value.Uint64() > limit {
				fmt.Fprintf(os.Stderr, "guardtest: heap passed %dMiB: a template is being evaluated in-process without a bound\n", limit>>20)
				os.Exit(3)
			}
		}
	}()
	return func() { close(done) }
}

func setLabels(t *testing.T, obj runtime.Object, labels map[string]string) {
	t.Helper()
	m, err := meta.Accessor(obj)
	if err != nil {
		t.Fatal(err)
	}
	m.SetLabels(labels)
}

func request(t *testing.T, op admissionv1.Operation, gvr metav1.GroupVersionResource, obj, old runtime.Object) admission.Request {
	t.Helper()
	raw, err := json.Marshal(obj)
	if err != nil {
		t.Fatal(err)
	}
	req := admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{
		UID: "test-uid", Operation: op, Resource: gvr, Object: runtime.RawExtension{Raw: raw},
	}}
	if old != nil {
		oldRaw, err := json.Marshal(old)
		if err != nil {
			t.Fatal(err)
		}
		req.OldObject = runtime.RawExtension{Raw: oldRaw}
	}
	return req
}
