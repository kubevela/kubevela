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

package subproc

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"k8s.io/klog/v2"
)

// The test binary is its own child: Run re-execs it with EnvChild set, and
// TestMain hands that invocation to MaybeRunChild before any test runs.
func TestMain(m *testing.M) {
	MaybeRunChild()
	os.Exit(m.Run())
}

var sink [][]byte

func init() {
	Register("test/ok", func(payload []byte) error { return nil })
	Register("test/echo-error", func(payload []byte) error { return errors.New(string(payload)) })
	Register("test/alloc", func([]byte) error {
		// Keep every allocation live, so the heap only grows.
		for {
			sink = append(sink, make([]byte, 1<<20))
		}
	})
	Register("test/alloc-slow", func([]byte) error {
		// Grows at about the pace of a CUE evaluation; the pages are never
		// touched, so the child's heap watchdog, not the parent's RSS check,
		// is what stops it.
		for {
			sink = append(sink, make([]byte, 1<<20))
			time.Sleep(time.Millisecond)
		}
	})
	Register("test/spin", func([]byte) error {
		x := 0
		for {
			x++
		}
	})
	Register("test/sleep", func([]byte) error {
		time.Sleep(time.Hour)
		return nil
	})
	RegisterWith("test/cached-ok", Options{Deterministic: true}, func([]byte) error { return nil })
	RegisterWith("test/cached-error", Options{Deterministic: true}, func(payload []byte) error { return errors.New(string(payload)) })
	RegisterWith("test/cached-spin", Options{Deterministic: true}, func([]byte) error {
		x := 0
		for {
			x++
		}
	})
	RegisterInSlot("test/other-slot", "test/ok-other-slot", func([]byte) error { return nil })
	Register("test/panic", func([]byte) error { panic("boom") })
	Register("test/crash-with-stderr", func([]byte) error {
		fmt.Fprintln(os.Stderr, "fatal error: test crash")
		fmt.Fprintln(os.Stderr, "template echo: "+stderrMarker)
		os.Exit(2)
		return nil
	})
	Register("test/print", func([]byte) error {
		fmt.Println("INFO: an op that prints to stdout")
		return nil
	})
	Register("test/crash", func([]byte) error {
		os.Exit(3)
		return nil
	})
	RegisterOutput("test/upper", Options{Deterministic: true}, func(payload []byte) ([]byte, error) {
		return bytes.ToUpper(payload), nil
	})
	RegisterOutput("test/huge-output", Options{}, func([]byte) ([]byte, error) {
		return bytes.Repeat([]byte("x"), maxOutput+1), nil
	})
}

// An op with an output sends it back from the child; a remembered success, or
// an output too large to send, returns none, and Run discards it.
func TestRunOutputReturnsTheChildsOutput(t *testing.T) {
	enable(t)
	ForgetResultsForTest()
	limits := Limits{Memory: DefaultMemoryBudget, Timeout: 30 * time.Second}
	before := Spawns()
	out, err := RunOutput(context.Background(), "test/upper", []byte("post-render"), limits)
	if err != nil || string(out) != "POST-RENDER" || Spawns() != before+1 {
		t.Fatalf("RunOutput = %q, %v (spawns %d); want the child's output from one child", out, err, Spawns()-before)
	}
	out, err = RunOutput(context.Background(), "test/upper", []byte("post-render"), limits)
	if err != nil || out != nil || Spawns() != before+1 {
		t.Fatalf("a remembered success: RunOutput = %q, %v (spawns %d); want no output and no child", out, err, Spawns()-before)
	}
	out, err = RunOutput(context.Background(), "test/huge-output", nil, limits)
	if err != nil || out != nil {
		t.Fatalf("an output over maxOutput: RunOutput = %d bytes, %v; want none", len(out), err)
	}
	if err := Run(context.Background(), "test/upper", []byte("other"), limits); err != nil {
		t.Fatalf("Run of an op with an output = %v", err)
	}
	SetEnabled(false)
	if out, err := RunOutput(context.Background(), "test/upper", []byte("x"), limits); err != nil || out != nil {
		t.Fatalf("disabled: RunOutput = %q, %v; want nothing", out, err)
	}
}

func enable(t *testing.T) {
	t.Helper()
	prev := SetEnabled(true)
	t.Cleanup(func() { SetEnabled(prev) })
}

var testLimits = Limits{Memory: 64 << 20, Timeout: 3 * time.Second}

func TestRunDisabledIsNoop(t *testing.T) {
	prev := SetEnabled(false)
	defer SetEnabled(prev)
	// An op that would spin forever returns at once: nothing is spawned.
	start := time.Now()
	if err := Run(context.Background(), "test/spin", nil, testLimits); err != nil {
		t.Fatalf("disabled Run returned %v", err)
	}
	if time.Since(start) > time.Second {
		t.Fatalf("disabled Run took %s", time.Since(start))
	}
}

func TestRunOK(t *testing.T) {
	enable(t)
	if err := Run(context.Background(), "test/ok", []byte("x"), testLimits); err != nil {
		t.Fatalf("Run: %v", err)
	}
}

// What an op prints to stdout does not reach the result the parent reads.
func TestRunOpPrintingToStdoutSucceeds(t *testing.T) {
	enable(t)
	if err := Run(context.Background(), "test/print", nil, testLimits); err != nil {
		t.Fatalf("Run: %v", err)
	}
}

func TestRunOpError(t *testing.T) {
	enable(t)
	err := Run(context.Background(), "test/echo-error", []byte("bad template"), testLimits)
	var opErr *OpError
	if !errors.As(err, &opErr) || opErr.Msg != "bad template" {
		t.Fatalf("want OpError(bad template), got %v", err)
	}
}

func TestRunPanicIsOpError(t *testing.T) {
	enable(t)
	err := Run(context.Background(), "test/panic", nil, testLimits)
	var opErr *OpError
	if !errors.As(err, &opErr) || !strings.Contains(opErr.Msg, "boom") {
		t.Fatalf("want OpError(panic boom), got %v", err)
	}
}

func TestRunMemoryBudget(t *testing.T) {
	enable(t)
	start := time.Now()
	err := Run(context.Background(), "test/alloc", nil, testLimits)
	var budget *ErrBudgetExceeded
	if !errors.As(err, &budget) || budget.Kind != KindMemory {
		t.Fatalf("want memory ErrBudgetExceeded, got %v", err)
	}
	if !strings.Contains(err.Error(), "64MiB") {
		t.Fatalf("message does not name the limit: %q", err.Error())
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("memory budget took %s to trip", d)
	}
}

func TestRunMemoryWatchdog(t *testing.T) {
	enable(t)
	limits := Limits{Memory: 32 << 20, Timeout: 3 * time.Second}
	err := Run(context.Background(), "test/alloc-slow", nil, limits)
	var budget *ErrBudgetExceeded
	if !errors.As(err, &budget) || budget.Kind != KindMemory {
		t.Fatalf("want memory ErrBudgetExceeded, got %v", err)
	}
}

func TestRunTimeBudget(t *testing.T) {
	enable(t)
	limits := Limits{Memory: 64 << 20, Timeout: 500 * time.Millisecond}
	start := time.Now()
	err := Run(context.Background(), "test/spin", nil, limits)
	var budget *ErrBudgetExceeded
	if !errors.As(err, &budget) || budget.Kind != KindTime {
		t.Fatalf("want time ErrBudgetExceeded, got %v", err)
	}
	if !strings.Contains(err.Error(), "500ms") {
		t.Fatalf("message does not name the limit: %q", err.Error())
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("time budget took %s to trip", d)
	}
}

func TestRunDeadlineFollowsContext(t *testing.T) {
	enable(t)
	// A request deadline shorter than the budget wins, less the margin.
	ctx, cancel := context.WithTimeout(context.Background(), deadlineMargin+300*time.Millisecond)
	defer cancel()
	start := time.Now()
	err := Run(ctx, "test/sleep", nil, Limits{Memory: 64 << 20, Timeout: time.Minute})
	var budget *ErrBudgetExceeded
	if !errors.As(err, &budget) || budget.Kind != KindTime {
		t.Fatalf("want time ErrBudgetExceeded, got %v", err)
	}
	if d := time.Since(start); d > deadlineMargin+time.Second {
		t.Fatalf("Run ignored the context deadline: took %s", d)
	}
}

func TestRunCancelKillsChild(t *testing.T) {
	enable(t)
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(300 * time.Millisecond)
		cancel()
	}()
	start := time.Now()
	err := Run(ctx, "test/sleep", nil, testLimits)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("want context.Canceled, got %v", err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("cancel took %s to stop the child", d)
	}
}

func TestRunChildCrashIsDenied(t *testing.T) {
	enable(t)
	err := Run(context.Background(), "test/crash", nil, testLimits)
	var failed *ErrChildFailed
	if !errors.As(err, &failed) || failed.ExitCode != 3 {
		t.Fatalf("want ErrChildFailed(3), got %v", err)
	}
}

func TestRunUnknownOp(t *testing.T) {
	enable(t)
	err := Run(context.Background(), "test/no-such-op", nil, testLimits)
	var failed *ErrChildFailed
	if !errors.As(err, &failed) {
		t.Fatalf("want ErrChildFailed, got %v", err)
	}
}

func TestRunSemaphore(t *testing.T) {
	enable(t)
	// Hold every slot with sleeping children, then ask for one more.
	held := make(chan error, MaxConcurrent)
	holdCtx, release := context.WithCancel(context.Background())
	for i := 0; i < MaxConcurrent; i++ {
		go func() { held <- Run(holdCtx, "test/sleep", nil, Limits{Memory: 64 << 20, Timeout: time.Minute}) }()
	}
	waitFor(t, func() bool { return len(slotOf("test/sleep")) == MaxConcurrent })

	// Busy once the caller's own deadline comes with the slot still taken.
	busyCtx, cancelBusy := context.WithTimeout(context.Background(), deadlineMargin+300*time.Millisecond)
	defer cancelBusy()
	start := time.Now()
	err := Run(busyCtx, "test/ok", nil, testLimits)
	if !errors.Is(err, ErrBusy) {
		t.Fatalf("want ErrBusy, got %v", err)
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("busy wait took %s", d)
	}

	// A caller that waits while a slot frees gets it, and its whole time
	// budget after that: here it waits longer than its budget.
	done := make(chan error, 1)
	go func() {
		done <- Run(context.Background(), "test/ok", nil, Limits{Memory: 64 << 20, Timeout: 200 * time.Millisecond})
	}()
	time.Sleep(500 * time.Millisecond)
	release()
	for i := 0; i < MaxConcurrent; i++ {
		<-held
	}
	if err := <-done; err != nil {
		t.Fatalf("waiting caller: %v", err)
	}
}

func TestChildEnvIsMinimal(t *testing.T) {
	t.Setenv("CUE_EXPERIMENT", "evalv3=0")
	t.Setenv("GODEBUG", "x=1")
	t.Setenv("GOGC", "50")
	t.Setenv("GOMEMLIMIT", "1GiB")
	t.Setenv("GOTRACEBACK", "all")
	t.Setenv("KUBEVELA_SECRET_TOKEN", "do-not-pass")
	// Credentials whose names start with GO, as a prefix match on "GO" let through.
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", "/var/run/secrets/gcp.json")
	t.Setenv("GOOGLE_CLOUD_PROJECT", "do-not-pass")
	t.Setenv("GOPRIVATE_TOKEN", "do-not-pass")
	env := childEnv()
	joined := strings.Join(env, "\n")
	for _, want := range []string{"CUE_EXPERIMENT=evalv3=0", "GODEBUG=x=1", "GOGC=50", "GOMEMLIMIT=1GiB", "GOTRACEBACK=all", EnvChild + "=1"} {
		if !strings.Contains(joined, want) {
			t.Errorf("child env lacks %s", want)
		}
	}
	for _, leak := range []string{"KUBEVELA_SECRET_TOKEN", "GOOGLE_", "GOPRIVATE_TOKEN"} {
		if strings.Contains(joined, leak) {
			t.Errorf("child env leaks %s", leak)
		}
	}
}

// stderrMarker stands for template text a crashing child might print.
const stderrMarker = "TEMPLATE-TEXT-MARKER"

// captureKlog sends klog to a buffer at verbosity v for the rest of the test.
func captureKlog(t *testing.T, v string) *bytes.Buffer {
	t.Helper()
	fs := flag.NewFlagSet("klog", flag.ContinueOnError)
	klog.InitFlags(fs)
	if err := fs.Set("v", v); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	klog.LogToStderr(false)
	klog.SetOutput(&logs)
	t.Cleanup(func() {
		_ = fs.Set("v", "0")
		klog.SetOutput(nil)
		klog.LogToStderr(true)
	})
	return &logs
}

// A failed child's stderr may echo the template, so by default only the
// runtime's one-line reason is logged; the whole of it only at -v=4.
func TestRunLogsChildStderrOnlyVerbosely(t *testing.T) {
	enable(t)
	for _, tc := range []struct {
		v          string
		wantMarker bool
	}{{"0", false}, {"4", true}} {
		logs := captureKlog(t, tc.v)
		err := Run(context.Background(), "test/crash-with-stderr", nil, testLimits)
		var failed *ErrChildFailed
		if !errors.As(err, &failed) || failed.ExitCode != 2 {
			t.Fatalf("-v=%s: want ErrChildFailed(2), got %v", tc.v, err)
		}
		klog.Flush()
		out := logs.String()
		if !strings.Contains(out, "fatal error: test crash") {
			t.Errorf("-v=%s: the log lacks the child's reason: %q", tc.v, out)
		}
		if got := strings.Contains(out, stderrMarker); got != tc.wantMarker {
			t.Errorf("-v=%s: the log has the rest of stderr: %v, want %v: %q", tc.v, got, tc.wantMarker, out)
		}
	}
}

// stderrLog keeps the head and the tail, and never the same bytes twice.
func TestStderrLog(t *testing.T) {
	write := func(n int) (*stderrLog, string) {
		w := newStderrLog()
		var all strings.Builder
		for i := 0; i < n; i++ {
			c := byte('a' + i%26)
			_, _ = w.Write([]byte{c})
			all.WriteByte(c)
		}
		return w, all.String()
	}
	for _, n := range []int{10, stderrHead, stderrHead + 1, 2 << 10, stderrHead + stderrTail} {
		w, all := write(n)
		if got := w.String(); got != all {
			t.Errorf("%d bytes: logged %d bytes, want them once (%d)", n, len(got), len(all))
		}
	}
	w, all := write(10 << 10)
	want := all[:stderrHead] + "\n...\n" + all[len(all)-stderrTail:]
	if got := w.String(); got != want {
		t.Errorf("10KiB: got %d bytes, want head + ... + tail (%d)", len(got), len(want))
	}
}

func TestTail(t *testing.T) {
	var w tailWriter
	w.max = 8
	_, _ = w.Write([]byte("0123456789"))
	_, _ = w.Write([]byte("ab"))
	if got := string(w.Bytes()); got != "456789ab" {
		t.Fatalf("tail = %q", got)
	}
}

// BenchmarkRoundTrip measures what the guard adds to an admission request
// whose template is cheap: one spawn of this test binary and a trivial op.
func BenchmarkRoundTrip(b *testing.B) {
	prev := SetEnabled(true)
	defer SetEnabled(prev)
	for i := 0; i < b.N; i++ {
		if err := Run(context.Background(), "test/ok", nil, DefaultLimits()); err != nil {
			b.Fatal(err)
		}
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not met")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// A child that cannot be started is refused, with a message that says so and
// where to look, not a bare exit status.
func TestRunUnstartableChild(t *testing.T) {
	enable(t)
	prev := childExecutable
	childExecutable = func() string { return "/nonexistent/vela-core" }
	t.Cleanup(func() { childExecutable = prev })
	before := Spawns()
	err := Run(context.Background(), "test/ok", nil, testLimits)
	var failed *ErrChildFailed
	if !errors.As(err, &failed) {
		t.Fatalf("want ErrChildFailed, got %v", err)
	}
	msg := err.Error()
	for _, want := range []string{"could not be started", "vela-core log", "--admission-eval-isolation"} {
		if !strings.Contains(msg, want) {
			t.Errorf("message %q lacks %q", msg, want)
		}
	}
	if strings.Contains(msg, "exit status -1") {
		t.Errorf("message %q still reports a bare exit status", msg)
	}
	if Spawns() != before {
		t.Errorf("a child that never started was counted as spawned")
	}
}

func TestChildFailureAndBusyPointToTheLog(t *testing.T) {
	crashed := (&ErrChildFailed{ExitCode: 3}).Error()
	for _, msg := range []string{crashed, ErrBusy.Error()} {
		for _, want := range []string{"vela-core log", "--admission-eval-isolation"} {
			if !strings.Contains(msg, want) {
				t.Errorf("message %q lacks %q", msg, want)
			}
		}
	}
	if !strings.Contains(crashed, "exit status 3") {
		t.Errorf("message %q lacks the exit status", crashed)
	}
}

func TestChildExecutable(t *testing.T) {
	exe := defaultChildExecutable()
	if _, err := os.Stat("/proc/self/exe"); runtime.GOOS == "linux" && err == nil {
		// The running image, even if the file it was started from has since
		// been replaced or removed.
		if exe != "/proc/self/exe" {
			t.Fatalf("child executable is %q, want /proc/self/exe", exe)
		}
		return
	}
	// Without procfs, the os.Executable fallback.
	if exe == "" {
		t.Fatal("no child executable")
	}
}

func TestSelfTest(t *testing.T) {
	enable(t)
	if err := SelfTest(context.Background()); err != nil {
		t.Fatalf("self-test of a working child: %v", err)
	}
	prev := childExecutable
	childExecutable = func() string { return "/nonexistent/vela-core" }
	t.Cleanup(func() { childExecutable = prev })
	var failed *ErrChildFailed
	if err := SelfTest(context.Background()); !errors.As(err, &failed) {
		t.Fatalf("self-test of an unstartable child: want ErrChildFailed, got %v", err)
	}
}

// With Run off, StartSelfTest spawns nothing.
func TestStartSelfTestDisabledIsNoop(t *testing.T) {
	prev := SetEnabled(false)
	defer SetEnabled(prev)
	before := Spawns()
	StartSelfTest()
	time.Sleep(50 * time.Millisecond)
	if Spawns() != before {
		t.Fatal("StartSelfTest spawned a child with Run off")
	}
}

// Ops in different slots do not wait for each other: a slot held by one kind
// of evaluation leaves the others free, each still one at a time.
func TestRunSlotsAreSeparate(t *testing.T) {
	enable(t)
	holdCtx, release := context.WithCancel(context.Background())
	held := make(chan error, 1)
	go func() { held <- Run(holdCtx, "test/sleep", nil, Limits{Memory: 64 << 20, Timeout: time.Minute}) }()
	waitFor(t, func() bool { return len(slotOf("test/sleep")) == MaxConcurrent })
	defer func() {
		release()
		<-held
	}()

	// The other slot's child has a deadline of its own, long enough for a
	// re-exec on a loaded machine: it only must not wait for the held slot.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := Run(ctx, "test/ok-other-slot", nil, testLimits); err != nil {
		t.Fatalf("an op in another slot waited for the held one: %v", err)
	}
	// The held slot itself is still one at a time. A fresh deadline, so what
	// the launch above took cannot turn the busy refusal into a time one.
	busyCtx, cancelBusy := context.WithTimeout(context.Background(), deadlineMargin+200*time.Millisecond)
	defer cancelBusy()
	if err := Run(busyCtx, "test/ok", nil, testLimits); !errors.Is(err, ErrBusy) {
		t.Fatalf("want ErrBusy from the held slot, got %v", err)
	}
}

func TestMaxChildren(t *testing.T) {
	// The default slot, the test slot registered in init.
	if got, want := MaxChildren(), 2*MaxConcurrent; got != want {
		t.Fatalf("MaxChildren() = %d, want %d", got, want)
	}
}

// A deterministic op's success is remembered: the same op, payload, limits and
// child environment again spawns nothing. Anything that differs spawns, and a
// failure of any kind is never remembered.
func TestRunRemembersDeterministicSuccesses(t *testing.T) {
	enable(t)
	ctx := context.Background()
	spawned := func(t *testing.T, op, payload string, limits Limits) (uint64, error) {
		t.Helper()
		before := Spawns()
		err := Run(ctx, op, []byte(payload), limits)
		return Spawns() - before, err
	}
	payload := "remember-" + t.Name() + time.Now().String()

	n, err := spawned(t, "test/cached-ok", payload, testLimits)
	if err != nil || n != 1 {
		t.Fatalf("first run: %d spawns, %v", n, err)
	}
	n, err = spawned(t, "test/cached-ok", payload, testLimits)
	if err != nil || n != 0 {
		t.Fatalf("repeat: %d spawns, %v; want none", n, err)
	}
	if n, _ := spawned(t, "test/cached-ok", payload+"x", testLimits); n != 1 {
		t.Errorf("another payload: %d spawns, want 1", n)
	}
	if n, _ := spawned(t, "test/cached-ok", payload, Limits{Memory: testLimits.Memory, Timeout: testLimits.Timeout + time.Second}); n != 1 {
		t.Errorf("other limits: %d spawns, want 1", n)
	}
	t.Run("another CUE environment", func(t *testing.T) {
		t.Setenv("CUE_EXPERIMENT", "evalv3=0")
		if n, _ := spawned(t, "test/cached-ok", payload, testLimits); n != 1 {
			t.Errorf("other CUE_EXPERIMENT: %d spawns, want 1", n)
		}
	})
	if n, _ := spawned(t, "test/ok", payload, testLimits); n != 1 {
		t.Errorf("an op not marked deterministic: %d spawns, want 1", n)
	}
	if n, _ := spawned(t, "test/ok", payload, testLimits); n != 1 {
		t.Errorf("an op not marked deterministic, again: %d spawns, want 1", n)
	}

	for i := 0; i < 2; i++ {
		n, err := spawned(t, "test/cached-error", payload, testLimits)
		var opErr *OpError
		if !errors.As(err, &opErr) || n != 1 {
			t.Fatalf("op error, run %d: %d spawns, %v; want a spawn every time", i, n, err)
		}
	}
	short := Limits{Memory: 64 << 20, Timeout: 200 * time.Millisecond}
	for i := 0; i < 2; i++ {
		n, err := spawned(t, "test/cached-spin", payload, short)
		var budget *ErrBudgetExceeded
		if !errors.As(err, &budget) || n != 1 {
			t.Fatalf("budget refusal, run %d: %d spawns, %v; want a spawn every time", i, n, err)
		}
	}
}

// Callers queued for the slot with the same payload spawn once between them:
// the cache is read again once the slot is held.
func TestRunConcurrentRepeatsSpawnOnce(t *testing.T) {
	enable(t)
	payload := []byte("burst-" + time.Now().String())
	before := Spawns()
	errs := make(chan error, 10)
	for i := 0; i < 10; i++ {
		go func() { errs <- Run(context.Background(), "test/cached-ok", payload, testLimits) }()
	}
	for i := 0; i < 10; i++ {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	if n := Spawns() - before; n != 1 {
		t.Fatalf("%d spawns for 10 identical requests, want 1", n)
	}
}

func TestResultCacheIsBounded(t *testing.T) {
	c := newResultCache(4)
	for i := 0; i < 10; i++ {
		c.add(resultKey{byte(i)})
	}
	if c.len() != 4 {
		t.Fatalf("cache holds %d entries, want 4", c.len())
	}
	if !c.has(resultKey{9}) || c.has(resultKey{0}) {
		t.Fatal("cache did not evict the least recently used")
	}
}

func TestBudgetExceededNamesWhatWasExceeded(t *testing.T) {
	l := Limits{Memory: 256 << 20, Timeout: 5 * time.Second}
	for kind, want := range map[string]string{
		KindTime:   "exceeded the admission time budget of 5s (memory budget 256MiB)",
		KindMemory: "exceeded the admission memory budget of 256MiB (time budget 5s)",
	} {
		e := &ErrBudgetExceeded{Kind: kind, Limits: l}
		if e.Exceeded() != want {
			t.Errorf("%s: Exceeded() = %q, want %q", kind, e.Exceeded(), want)
		}
		if e.Error() != "template evaluation "+want {
			t.Errorf("%s: Error() = %q", kind, e.Error())
		}
	}
}
