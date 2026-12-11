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

// Package subproc runs a registered operation in a child copy of the current
// binary, under a memory budget and a wall-clock deadline.
//
// CUE evaluation can be neither cancelled nor memory-bounded in-process, so an
// admission webhook that evaluates a template someone submitted cannot stop a
// template built to double a value per field from taking the whole process
// down. Running the same evaluation first in a child that can be killed bounds
// it: if the child exceeds its budget it is killed and the caller refuses the
// request; if it finishes, the work is known to fit and the caller may repeat it
// in-process.
//
// The package imports nothing from KubeVela, so any package can register an op
// without an import cycle. A binary that serves the ops calls MaybeRunChild
// first in main(), then Enable, and StartSelfTest once its flags are applied;
// until Enable is called Run does nothing, so
// libraries and tests that reach a guarded call never spawn a process.
package subproc

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"runtime/debug"
	"runtime/metrics"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"k8s.io/klog/v2"
	"k8s.io/utils/lru"
)

const (
	// EnvChild marks a process started by Run as a child.
	EnvChild = "KUBEVELA_EVAL_CHILD"

	// DefaultMemoryBudget is the memory a child may use: its Go heap (the
	// child's watchdog) and, on Linux, its whole resident memory (the
	// parent's check), which is what counts against the pod. The child counts
	// against the same cgroup as its parent, and the vela-core chart's pod
	// limit is 1Gi; a vela-core child is about 85MiB resident before it
	// evaluates anything, and the remaining ~170MiB is far more than any
	// bundled definition needs (they evaluate in a few MiB) while leaving the
	// controllers most of the pod.
	DefaultMemoryBudget int64 = 256 << 20
	// DefaultTimeout is how long a child may run. The API server's default
	// webhook timeout is 10s; 5s leaves the handler time to do the rest of its
	// checks and answer, and is two orders of magnitude above what a bundled
	// definition takes to evaluate.
	DefaultTimeout = 5 * time.Second
	// MaxConcurrent bounds how many children of one slot run at once. Each
	// slot (RegisterInSlot) has its own, so the memory children can add to the
	// pod together is MaxChildren() * the memory budget.
	MaxConcurrent = 1
	// DefaultSlot is the slot of an op registered with Register.
	DefaultSlot = "default"
	// ApplicationSlot is the slot of the CUE whoever writes an Application
	// supplies: its admission render, and a Helm post-render template, which
	// the controller evaluates too. They take turns apart from the definitions
	// administrators write, which share DefaultSlot.
	ApplicationSlot = "webhook/application"

	// deadlineMargin is kept back from a caller's deadline, so the caller
	// still has time to answer after the child is killed.
	deadlineMargin = 500 * time.Millisecond
	// defaultRequestTimeout is the deadline assumed for a caller whose
	// context has none. vela-core's webhook server gives each admission
	// request the API server's own deadline (webhookutils.WithAPIServerTimeout);
	// a request without one gets the API server's default webhook timeout
	// (timeoutSeconds: 10), also the chart's admissionWebhookTimeout default.
	defaultRequestTimeout = 10 * time.Second
	// watchdogInterval is how often a child samples its heap.
	watchdogInterval = 10 * time.Millisecond
	// stderrHead and stderrTail are how much of the start and end of a child's
	// stderr is kept for the log.
	stderrHead = 1 << 10
	stderrTail = 4 << 10
	// maxRequest bounds what a child reads from stdin. An admission request
	// is at most a few MiB (etcd's object limit is 1.5MiB by default).
	maxRequest = 64 << 20
	// maxResult bounds what the parent reads from a child's stdout, and
	// maxOpError how much of an op's error the child sends back.
	maxResult  = 1 << 20
	maxOpError = 64 << 10
	// maxOutput is the largest output an op registered with RegisterOutput
	// sends back; a larger one is dropped, and Run then returns no output.
	maxOutput = 4 << 20

	// exitMemory is the code a child exits with when its watchdog trips.
	exitMemory = 97
	// exitBadRequest is the code for a request the child cannot run.
	exitBadRequest = 98
)

// Limits bound one child.
type Limits struct {
	// Memory is the memory budget in bytes. On Linux it bounds the child's
	// whole resident memory (peak RSS, read from /proc by the parent), which
	// includes the runtime and binary, not only the Go heap; elsewhere it bounds
	// the Go heap through SetMemoryLimit and the in-child watchdog.
	Memory int64
	// Timeout is the wall-clock budget.
	Timeout time.Duration
}

// DefaultLimits returns the limits Run uses unless configured otherwise: the
// package defaults, or what SetDefaultLimits last set.
func DefaultLimits() Limits {
	defaultsMu.RLock()
	defer defaultsMu.RUnlock()
	return defaults
}

// SetDefaultLimits sets what DefaultLimits returns. A zero field keeps the
// package default.
func SetDefaultLimits(l Limits) {
	if l.Memory <= 0 {
		l.Memory = DefaultMemoryBudget
	}
	if l.Timeout <= 0 {
		l.Timeout = DefaultTimeout
	}
	defaultsMu.Lock()
	defer defaultsMu.Unlock()
	defaults = l
}

var (
	defaultsMu sync.RWMutex
	defaults   = Limits{Memory: DefaultMemoryBudget, Timeout: DefaultTimeout}

	enabled atomic.Bool
	spawns  atomic.Uint64

	opsMu sync.RWMutex
	ops   = map[string]func([]byte) ([]byte, error){}
	// opSlots maps an op to its slot's semaphore, and slots a slot's name to
	// it. Both are filled by registration, from init().
	opSlots = map[string]chan struct{}{}
	slots   = map[string]chan struct{}{DefaultSlot: make(chan struct{}, MaxConcurrent)}
	// deterministic are the ops whose successes are remembered (results).
	deterministic = map[string]bool{}
	// results holds the deterministic ops' successes.
	results = newResultCache(resultCacheEntries)
	// refusals holds the deterministic ops' recent budget refusals.
	refusals = newRefusalCache(resultCacheEntries)

	// rssPollInterval is how often the parent reads a running child's
	// resident memory (Linux). It sees what the child's own heap watchdog
	// cannot: memory outside the Go heap, and growth while the child's one P
	// is busy in a long copy. At 5ms a child copying at memory bandwidth
	// passes its budget by tens of MiB at most before it is killed. A
	// variable so that tests can turn the check off.
	rssPollInterval = 5 * time.Millisecond
)

// Enable turns Run on. Only a binary that calls MaybeRunChild first in main()
// may call it, since Run re-execs that binary. It spawns nothing: the binary
// calls StartSelfTest once its configuration has settled whether Run stays on.
func Enable() { enabled.Store(true) }

var selfTestOnce sync.Once

// StartSelfTest checks in the background, once per process, that a child can
// be started (SelfTest), if Run is on.
func StartSelfTest() {
	if !Enabled() {
		return
	}
	selfTestOnce.Do(func() { go func() { _ = SelfTest(context.Background()) }() })
}

// opSelfTest is the op SelfTest runs: it does nothing.
const opSelfTest = "subproc/self-test"

func init() { Register(opSelfTest, func([]byte) error { return nil }) }

// SelfTest starts a child that does nothing and returns why it failed, if it
// did, logging the failure with what to do about it. A child that cannot be
// started (a read-only or noexec binary, a seccomp profile refusing fork, a
// binary that does not call MaybeRunChild) would otherwise surface only as
// every guarded admission being refused.
func SelfTest(ctx context.Context) error {
	err := Run(ctx, opSelfTest, nil, Limits{Memory: DefaultMemoryBudget, Timeout: DefaultTimeout})
	if err != nil {
		klog.ErrorS(err, "The admission evaluation child failed its self-test: every definition and ConfigTemplate admission, "+
			"and every Application admission over --admission-eval-application-threshold, will be refused. "+
			"Check that vela-core can execute its own binary (/proc/self/exe) and fork in this container. "+
			"--admission-eval-isolation=false evaluates in-process instead, without any bound on memory or time.",
			"executable", childExecutable())
	}
	return err
}

// childExecutable is the binary a child runs. A variable so that tests can
// make it unstartable.
var childExecutable = defaultChildExecutable

// defaultChildExecutable is /proc/self/exe on Linux: the image this process
// runs, even if the file it was started from has been replaced or removed
// since, which os.Executable's path would not be. Elsewhere, os.Executable.
func defaultChildExecutable() string {
	const self = "/proc/self/exe"
	if runtime.GOOS == "linux" {
		if _, err := os.Stat(self); err == nil {
			return self
		}
	}
	if exe, err := os.Executable(); err == nil {
		return exe
	}
	return self
}

// Enabled reports whether Run spawns children.
func Enabled() bool { return enabled.Load() }

// Spawns returns how many children Run has started. It lets callers and
// tests check that a fast path spawned nothing.
func Spawns() uint64 { return spawns.Load() }

// SetEnabled sets whether Run spawns children and returns the previous
// setting.
func SetEnabled(on bool) bool { return enabled.Swap(on) }

// Register makes fn runnable as op in a child, in DefaultSlot. Call it from
// init(), so the child, which runs no flag parsing or setup, has it too.
func Register(op string, fn func(payload []byte) error) {
	RegisterInSlot(DefaultSlot, op, fn)
}

// RegisterInSlot is RegisterWith for an op in slot.
func RegisterInSlot(slot, op string, fn func(payload []byte) error) {
	RegisterWith(op, Options{Slot: slot}, fn)
}

// Options are how Run treats an op.
type Options struct {
	// Slot is the slot the op's children take turns in, DefaultSlot if empty.
	// Each slot runs MaxConcurrent children at once, independently of the
	// others, so a slot keeps callers of different trust from queueing behind
	// one another: one that keeps its slot busy delays only the ops that share
	// it. Every slot adds a child's memory budget to what children may hold at
	// once (MaxChildren).
	Slot string
	// Deterministic marks an op whose outcome depends only on its payload,
	// the limits and the environment the child inherits (childEnv): it reads
	// no clock, file, network or randomness. Run then remembers each success
	// and returns nil for the same op, payload, limits and environment
	// without spawning. Budget refusals are remembered for a while
	// (refusalTTL) and answered the same way; an op's own errors and child
	// failures are not remembered, so they are evaluated again each time.
	Deterministic bool
}

// RegisterWith is Register with options.
func RegisterWith(op string, o Options, fn func(payload []byte) error) {
	RegisterOutput(op, o, func(payload []byte) ([]byte, error) { return nil, fn(payload) })
}

// RegisterOutput is RegisterWith for an op whose success has an output, which
// RunOutput returns to the parent (up to maxOutput bytes), so the parent need
// not repeat the work in-process to get it.
func RegisterOutput(op string, o Options, fn func(payload []byte) ([]byte, error)) {
	slot := o.Slot
	if slot == "" {
		slot = DefaultSlot
	}
	opsMu.Lock()
	defer opsMu.Unlock()
	if _, dup := ops[op]; dup {
		panic(fmt.Sprintf("subproc: op %q registered twice", op))
	}
	ops[op] = fn
	sem, ok := slots[slot]
	if !ok {
		sem = make(chan struct{}, MaxConcurrent)
		slots[slot] = sem
	}
	opSlots[op] = sem
	if o.Deterministic {
		deterministic[op] = true
	}
}

func isDeterministic(op string) bool {
	opsMu.RLock()
	defer opsMu.RUnlock()
	return deterministic[op]
}

// MaxChildren is how many children may run at once, over all slots.
func MaxChildren() int {
	opsMu.RLock()
	defer opsMu.RUnlock()
	return len(slots) * MaxConcurrent
}

// slotOf returns op's slot semaphore; an op this process did not register
// takes turns in DefaultSlot.
func slotOf(op string) chan struct{} {
	opsMu.RLock()
	defer opsMu.RUnlock()
	if sem, ok := opSlots[op]; ok {
		return sem
	}
	return slots[DefaultSlot]
}

// Kinds of budget.
const (
	KindMemory = "memory"
	KindTime   = "time"
)

// ErrBudgetExceeded is returned when a child was killed for exceeding its
// budget.
type ErrBudgetExceeded struct {
	// Kind is KindMemory or KindTime.
	Kind   string
	Limits Limits
	// PeakRSS is the child's peak resident memory in bytes as last read by
	// the parent, on Linux (0 otherwise). It is for logs and tests.
	PeakRSS int64
	// measured is set for a memory refusal that the child's budget itself
	// measured (the parent's resident memory check or the child's heap
	// watchdog), not the kernel: the same payload is then refused again.
	measured bool
}

func (e *ErrBudgetExceeded) Error() string { return "template evaluation " + e.Exceeded() }

// Exceeded says which budget was exceeded, naming both limits, for a caller
// that words what was being evaluated its own way.
func (e *ErrBudgetExceeded) Exceeded() string {
	if e.Kind == KindMemory {
		return fmt.Sprintf("exceeded the admission memory budget of %s (time budget %s)",
			formatBytes(e.Limits.Memory), e.Limits.Timeout)
	}
	return fmt.Sprintf("exceeded the admission time budget of %s (memory budget %s)",
		e.Limits.Timeout, formatBytes(e.Limits.Memory))
}

// troubleshooting is appended to the errors that come from the evaluator
// rather than from what was submitted, so an operator who meets one knows
// where to look.
const troubleshooting = "the vela-core log has the details; see --admission-eval-isolation"

// ErrBusy is returned when a request's turn at a child slot did not come in
// time for its evaluation to run within the request's deadline.
var ErrBusy = fmt.Errorf("template evaluation refused: admission evaluation is busy (at most %d evaluation of this kind runs at a time, and this request's turn did not come in time); retry the request (if this persists, %s)", MaxConcurrent, troubleshooting)

// ErrChildFailed is returned when a child exited without a result, for a
// reason other than its budget: it crashed, or could not be started.
type ErrChildFailed struct {
	// ExitCode is the child's exit code, or -1 if it did not exit normally.
	ExitCode int
	// Stderr is the start and end of the child's stderr. It may echo the
	// template, so it is never put in an admission response, and only its first
	// line is logged by default (all of it at -v=4).
	Stderr string
	Err    error
	// notStarted is set when the child could not be started at all.
	notStarted bool
}

func (e *ErrChildFailed) Error() string {
	if e.notStarted {
		// The cause is about the binary or the container (e.g. "fork/exec
		// /proc/self/exe: permission denied"), never about the template.
		return fmt.Sprintf("template evaluation refused: the isolated admission evaluator could not be started (%v); %s", e.Err, troubleshooting)
	}
	return fmt.Sprintf("template evaluation failed in the isolated admission evaluator (exit status %d); %s", e.ExitCode, troubleshooting)
}

func (e *ErrChildFailed) Unwrap() error { return e.Err }

// OpError is an error the op itself returned in the child.
type OpError struct{ Msg string }

func (e *OpError) Error() string { return e.Msg }

type request struct {
	Op      string `json:"op"`
	Payload []byte `json:"payload"`
	Memory  int64  `json:"memory"`
}

type result struct {
	OK  bool   `json:"ok"`
	Err string `json:"err,omitempty"`
	Out []byte `json:"out,omitempty"`
}

// Run runs op on payload in a child process within limits and returns nil if
// it succeeded, *OpError if the op returned an error, *ErrBudgetExceeded if
// the child was killed for its budget, ErrBusy if no slot freed up in time,
// ctx's error if ctx was cancelled, and *ErrChildFailed otherwise.
//
// Run waits for a child slot for at most one time budget and a little more
// (maxSlotWait), and never past ctx's deadline less a margin (or, for a ctx
// without a deadline, defaultRequestTimeout from now); it returns ErrBusy if
// none frees up by then. A request so waits behind about one child of its slot
// at most: behind more it is refused as busy at once, with a message that says
// so, instead of holding the API server's call until its webhook timeout. The
// child then runs for at most limits.Timeout, counted from when it got the
// slot and capped by that same deadline. A child stopped by that cap only
// because the request waited is refused as busy too, not as over its time
// budget, which it never had in full.
//
// Under a context from WithRequester, a requester's evaluations of one slot
// take turns among themselves first (one waiting for the slot at a time), so
// one requester's many requests hold a single place in the slot's queue.
//
// For a deterministic op Run remembers successes and, for a while, budget
// refusals (refusalTTL), and answers a repeat of either without a child.
//
// Run does nothing and returns nil until Enable is called.
func Run(ctx context.Context, op string, payload []byte, limits Limits) error {
	_, err := RunOutput(ctx, op, payload, limits)
	return err
}

// RunOutput is Run that also returns the output of an op registered with
// RegisterOutput when it succeeded in a child. It returns no output when Run
// spawns nothing (Enable not called, a remembered success of a Deterministic
// op, or a remembered refusal) or the output was over maxOutput; the caller
// then does the work in-process, as it would after Run.
func RunOutput(ctx context.Context, op string, payload []byte, limits Limits) ([]byte, error) {
	if !Enabled() {
		return nil, nil
	}
	deadline, ok := ctx.Deadline()
	if !ok {
		deadline = time.Now().Add(defaultRequestTimeout)
	}
	// The child must be done, and the caller told, by then.
	deadline = deadline.Add(-deadlineMargin)
	if time.Until(deadline) <= 0 {
		return nil, &ErrBudgetExceeded{Kind: KindTime, Limits: limits}
	}

	// A deterministic op that succeeded on this input before succeeds again,
	// and one refused for its budget lately is refused again.
	var key resultKey
	remember := isDeterministic(op)
	known := func() (bool, error) {
		if !remember {
			return false, nil
		}
		if results.has(key) {
			return true, nil
		}
		if err := refusals.get(key, limits, time.Now()); err != nil {
			klog.V(4).Infof("admission evaluation %s refused from a recent identical refusal: %v", op, err)
			return true, err
		}
		return false, nil
	}
	if remember {
		key = resultKeyOf(op, payload, limits)
	}
	if ok, err := known(); ok {
		return nil, err
	}

	// Wait for a slot for about one child's time budget, never past the
	// request's deadline.
	waitStart := time.Now()
	waitUntil := deadline
	if w := waitStart.Add(maxSlotWait(limits)); w.Before(waitUntil) {
		waitUntil = w
	}
	if hook, ok := ctx.Value(slotWaitHookKey{}).(func(time.Duration)); ok {
		hook(waitUntil.Sub(waitStart))
	}
	waitCtx, cancelWait := context.WithDeadline(ctx, waitUntil)
	sem := slotOf(op)
	release, err := acquireTurn(waitCtx, sem, requesterOf(ctx))
	cancelWait()
	if err != nil {
		if errors.Is(ctx.Err(), context.Canceled) {
			return nil, ctx.Err()
		}
		return nil, ErrBusy
	}
	defer release()

	// Requests with the same input queue together in a burst (a GitOps sync
	// applying the same definitions again, or a tenant repeating a refused
	// request); the first one's outcome serves the rest.
	if ok, err := known(); ok {
		return nil, err
	}

	// The time budget starts once the slot is held, so time spent queueing
	// does not count against the evaluation; the request's deadline still
	// caps it.
	timeout := limits.Timeout
	if rem := time.Until(deadline); rem < timeout {
		timeout = rem
	}
	if timeout <= 0 {
		return nil, ErrBusy
	}
	// Whether the deadline cuts the budget only because the request waited:
	// had it found the slot free, it would have had the whole budget.
	cutByWait := timeout < limits.Timeout && deadline.Sub(waitStart) >= limits.Timeout

	out, err := runInChild(ctx, op, payload, limits, timeout)
	var budget *ErrBudgetExceeded
	switch {
	case err == nil:
		if remember {
			results.add(key)
		}
	case errors.As(err, &budget):
		if budget.Kind == KindTime && timeout < limits.Timeout {
			// It never had its whole time budget, so its refusal says nothing
			// about the payload and is not remembered.
			if cutByWait {
				return nil, ErrBusy
			}
			return nil, err
		}
		if remember {
			refusals.add(key, budget, time.Now())
		}
	}
	return out, err
}

// runInChild starts op's child, waits for it for at most timeout and returns
// its outcome, as Run does.
func runInChild(ctx context.Context, op string, payload []byte, limits Limits, timeout time.Duration) ([]byte, error) {
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	in, err := json.Marshal(request{Op: op, Payload: payload, Memory: limits.Memory})
	if err != nil {
		return nil, &ErrChildFailed{ExitCode: -1, Err: err}
	}
	// #nosec G204 -- re-execs this binary, with no arguments.
	cmd := exec.CommandContext(runCtx, childExecutable())
	cmd.Env = childEnv()
	cmd.Stdin = bytes.NewReader(in)
	// Room for the result, with an output base64-encoded.
	stdout := &limitWriter{max: maxResult + base64.StdEncoding.EncodedLen(maxOutput)}
	stderr := newStderrLog()
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	cmd.WaitDelay = time.Second

	start := time.Now()
	if err := cmd.Start(); err != nil {
		klog.ErrorS(err, "Cannot start the admission evaluation child; guarded admissions are refused until it can start", "op", op)
		return nil, &ErrChildFailed{ExitCode: -1, Err: err, notStarted: true}
	}
	spawns.Add(1)
	stopWatch := make(chan struct{})
	watch := watchResident(cmd.Process, limits.Memory, stopWatch)
	runErr := cmd.Wait()
	close(stopWatch)
	<-watch.done
	elapsed := time.Since(start)
	peak := watch.peak.Load()

	if errors.Is(ctx.Err(), context.Canceled) {
		return nil, ctx.Err()
	}
	// Over its budget is over its budget, even for a child that exited 0
	// between the read that saw it and the kill.
	if watch.over.Load() {
		klog.Warningf("admission evaluation %s killed after %s: resident memory passed the %s budget (peak %s)",
			op, elapsed, formatBytes(limits.Memory), formatBytes(peak))
		return nil, &ErrBudgetExceeded{Kind: KindMemory, Limits: limits, PeakRSS: peak, measured: true}
	}
	if runCtx.Err() != nil {
		klog.Warningf("admission evaluation %s killed after %s: time budget exceeded", op, elapsed)
		return nil, &ErrBudgetExceeded{Kind: KindTime, Limits: limits, PeakRSS: peak}
	}
	if runErr != nil {
		code := -1
		var exitErr *exec.ExitError
		if errors.As(runErr, &exitErr) {
			code = exitErr.ExitCode()
		}
		tail := stderr.String()
		if code == exitMemory || killedBySignal(runErr) || outOfMemory(tail) {
			klog.Warningf("admission evaluation %s killed after %s: memory budget exceeded (exit %d, peak %s)",
				op, elapsed, code, formatBytes(peak))
			// Only the child's own watchdog measured its budget; the kernel's
			// OOM kill or a refused allocation can come from the pod's load.
			return nil, &ErrBudgetExceeded{Kind: KindMemory, Limits: limits, PeakRSS: peak, measured: code == exitMemory}
		}
		klog.Warningf("admission evaluation %s failed after %s (exit %d, peak %s): %s", op, elapsed, code, formatBytes(peak), firstLine(tail))
		logStderr(op, tail)
		return nil, &ErrChildFailed{ExitCode: code, Stderr: tail, Err: runErr}
	}
	var res result
	if err := json.Unmarshal(stdout.Bytes(), &res); err != nil {
		tail := stderr.String()
		klog.Warningf("admission evaluation %s returned no result: %v: %s", op, err, firstLine(tail))
		logStderr(op, tail)
		return nil, &ErrChildFailed{ExitCode: 0, Stderr: tail, Err: err}
	}
	if !res.OK {
		return nil, &OpError{Msg: res.Err}
	}
	return res.Out, nil
}

// slotWaitSlack is what a request waits for a slot beyond one time budget:
// enough for a child killed at its budget to exit (cmd.WaitDelay is 1s at
// most, and a kill is usually seen in milliseconds) and the next to start.
const slotWaitSlack = time.Second

// slotWaitHookKey is the context key of a func(time.Duration) that Run calls, if the request's
// context carries one (tests set it), with how long it will wait for a slot. On the context, not
// in a package variable, so a test setting it does not race with a Run of another request.
type slotWaitHookKey struct{}

// maxSlotWait is the longest Run waits for a slot under limits: one child's
// time budget and slotWaitSlack, so a request finds its turn if at most one
// child of its slot is ahead of it and is refused as busy behind more.
func maxSlotWait(limits Limits) time.Duration { return limits.Timeout + slotWaitSlack }

type requesterKey struct{}

// WithRequester returns a context under which Run's evaluations are on behalf
// of requester, such as the user an admission request came from. A
// requester's evaluations of one slot take turns among themselves before they
// queue for the slot, so a requester sending many at once holds one place in
// the queue, not one per request, and others wait behind at most one of its
// evaluations. An empty requester changes nothing.
func WithRequester(ctx context.Context, requester string) context.Context {
	if requester == "" {
		return ctx
	}
	return context.WithValue(ctx, requesterKey{}, requester)
}

func requesterOf(ctx context.Context) string {
	r, _ := ctx.Value(requesterKey{}).(string)
	return r
}

// turnKey is a requester's queue for one slot.
type turnKey struct {
	slot      chan struct{}
	requester string
}

// requesterTurn is one requester's queue for a slot: a semaphore of one, and
// how many requests hold or wait for it, so it is dropped when none does. Only
// requests in flight keep one, so there are never more than the requests the
// webhook server is handling.
type requesterTurn struct {
	sem  chan struct{}
	refs int
}

var (
	turnsMu sync.Mutex
	turns   = map[turnKey]*requesterTurn{}
)

// acquireTurn takes requester's turn for slot, if requester is set, and then
// slot, waiting until ctx is done. It returns the function releasing both.
func acquireTurn(ctx context.Context, slot chan struct{}, requester string) (func(), error) {
	releaseTurn := func() {}
	if requester != "" {
		k := turnKey{slot: slot, requester: requester}
		turnsMu.Lock()
		t := turns[k]
		if t == nil {
			t = &requesterTurn{sem: make(chan struct{}, 1)}
			turns[k] = t
		}
		t.refs++
		turnsMu.Unlock()
		drop := func() {
			turnsMu.Lock()
			if t.refs--; t.refs == 0 {
				delete(turns, k)
			}
			turnsMu.Unlock()
		}
		select {
		case t.sem <- struct{}{}:
		case <-ctx.Done():
			drop()
			return nil, ctx.Err()
		}
		releaseTurn = func() {
			<-t.sem
			drop()
		}
	}
	if err := waitSlot(ctx, slot); err != nil {
		releaseTurn()
		return nil, err
	}
	return func() {
		<-slot
		releaseTurn()
	}, nil
}

// waitSlot takes slot, waiting until ctx is done. It is a function of its own so that a test can
// tell, from the goroutine's stack, that a request is waiting on the slot itself.
//
//go:noinline
func waitSlot(ctx context.Context, slot chan struct{}) error {
	select {
	case slot <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// firstLine is the first line of a child's stderr: the Go runtime's reason
// for a fatal error ("fatal error: ...", "panic: ..."), or a subproc message.
// It is what is logged by default; the rest may echo the template.
func firstLine(stderr string) string {
	line, _, _ := strings.Cut(stderr, "\n")
	return line
}

// logStderr logs the whole of a failed child's stderr (its head and tail) at
// -v=4 only: a panic's printed value may carry template or parameter text,
// which can hold secrets.
func logStderr(op, stderr string) {
	if v := klog.V(4); v.Enabled() {
		v.Infof("admission evaluation %s stderr:\n%s", op, stderr)
	}
}

// resultCacheEntries bounds how many successes are remembered. An entry is a
// fixed-size hash, so this bounds the cache's memory too, to well under 1MiB
// whatever the payloads: enough for every shipped definition (about a hundred)
// and the custom ones of a large platform several times over.
const resultCacheEntries = 1024

// resultKey identifies a run: a SHA-256 of the op, payload, limits and child
// environment.
type resultKey [sha256.Size]byte

func resultKeyOf(op string, payload []byte, limits Limits) resultKey {
	h := sha256.New()
	// Each field is length-prefixed, so no two inputs hash the same bytes.
	field := func(b []byte) {
		var n [8]byte
		binary.BigEndian.PutUint64(n[:], uint64(len(b)))
		h.Write(n[:])
		h.Write(b)
	}
	field([]byte(op))
	field(payload)
	field([]byte(fmt.Sprintf("%d/%d", limits.Memory, limits.Timeout)))
	// CUE_EXPERIMENT selects the evaluator, which changes what an evaluation
	// costs; os.Environ's order is stable within a process.
	for _, kv := range childEnv() {
		field([]byte(kv))
	}
	var k resultKey
	h.Sum(k[:0])
	return k
}

// resultCache is a bounded, least recently used set of resultKeys, safe for
// concurrent use.
type resultCache struct{ lru *lru.Cache }

func newResultCache(entries int) *resultCache { return &resultCache{lru: lru.New(entries)} }

func (c *resultCache) has(k resultKey) bool {
	_, ok := c.lru.Get(k)
	return ok
}

func (c *resultCache) add(k resultKey) { c.lru.Add(k, struct{}{}) }

func (c *resultCache) len() int { return c.lru.Len() }

// ForgetResultsForTest drops every remembered success and refusal, so a test
// can tell an evaluation that was skipped from one that was remembered.
func ForgetResultsForTest() {
	results.lru.Clear()
	refusals.lru.Clear()
}

// How long a budget refusal of a deterministic op is remembered.
//
// A memory refusal the budget measured is as deterministic as a success: the
// op allocates the same for the same payload, so it would be refused again.
// It is remembered for measuredRefusalTTL, not for ever, only because GC
// timing can move an evaluation just at the budget across it; five minutes
// bounds how long such a borderline refusal sticks, while a tenant repeating
// an over-budget payload costs a child once per five minutes, not once per
// request.
//
// A time refusal depends on load as well (a child on a busy node gets less
// CPU), and so does a kernel OOM kill (the pod may have been short of memory
// for other reasons). They are remembered for loadRefusalTTL: a request
// repeated within 30s is answered at once, which bounds a loop of one
// over-budget payload to one child per 30s (a sixth of a slot at the default
// 5s budget), while a payload refused during a load spike is evaluated afresh
// 30s later. A time refusal of a child the request's deadline cut short is
// never remembered: it did not have its whole budget.
const (
	measuredRefusalTTL = 5 * time.Minute
	loadRefusalTTL     = 30 * time.Second
)

func refusalTTL(e *ErrBudgetExceeded) time.Duration {
	if e.Kind == KindMemory && e.measured {
		return measuredRefusalTTL
	}
	return loadRefusalTTL
}

// refusalCache is a bounded, least recently used map of resultKeys to the
// budget refusal last seen for them and when it expires, safe for concurrent
// use. Entries are fixed size, so its memory is bounded as resultCache's.
//
// mu serializes a lookup with its removal of an expired entry and with adds: a
// fresh refusal added between an expired lookup and its removal would
// otherwise be removed with it, and the repeats it should answer would each
// start a child again.
type refusalCache struct {
	mu  sync.Mutex
	lru *lru.Cache
}

// refusalExpiredHook is called, with the cache's lock held, when a lookup
// finds an expired entry and before it removes it; nil outside tests.
var refusalExpiredHook func()

type refusal struct {
	kind     string
	measured bool
	expires  time.Time
}

func newRefusalCache(entries int) *refusalCache { return &refusalCache{lru: lru.New(entries)} }

func (c *refusalCache) add(k resultKey, e *ErrBudgetExceeded, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.lru.Add(k, refusal{kind: e.Kind, measured: e.measured, expires: now.Add(refusalTTL(e))})
}

// get returns the refusal remembered for k under limits, or nil if there is
// none or it has expired.
func (c *refusalCache) get(k resultKey, limits Limits, now time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	v, ok := c.lru.Get(k)
	if !ok {
		return nil
	}
	r := v.(refusal)
	if !now.Before(r.expires) {
		if refusalExpiredHook != nil {
			refusalExpiredHook()
		}
		c.lru.Remove(k)
		return nil
	}
	return &ErrBudgetExceeded{Kind: r.kind, Limits: limits, measured: r.measured}
}

// residentWatch is what watchResident learnt about a child.
type residentWatch struct {
	// over is set before the child is killed for its resident memory.
	over atomic.Bool
	// peak is the highest peak RSS read, in bytes.
	peak atomic.Int64
	// done is closed when the watch has stopped.
	done chan struct{}
}

// watchResident kills the child once its peak resident memory passes budget.
// It reads it every rssPollInterval until stop is closed. Off Linux, where it
// cannot be read, it does nothing.
//
// It reads the high-water mark, not the current RSS, so a spike between two
// reads still counts, as long as the child lives to the next read. A child
// that passes its budget and dies of something else within one interval is
// not seen; it is refused all the same, as a failed evaluation.
//
// Kill goes through the os.Process handle, which never signals a process
// other than the child: after Wait it is a no-op (on Linux it uses a pidfd).
func watchResident(p *os.Process, budget int64, stop <-chan struct{}) *residentWatch {
	w := &residentWatch{done: make(chan struct{})}
	go func() {
		defer close(w.done)
		t := time.NewTicker(rssPollInterval)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-t.C:
			}
			peak, ok := residentPeak(p.Pid)
			if !ok {
				return
			}
			w.peak.Store(peak)
			if peak > budget {
				w.over.Store(true)
				_ = killChild(p)
				return
			}
		}
	}()
	return w
}

// killChild kills a child over its budget. A variable so that a test can
// hold the kill back and let the child exit first.
var killChild = func(p *os.Process) error { return p.Kill() }

// killedBySignal reports a child the kernel killed: the cgroup OOM killer
// sends SIGKILL. A child killed for its deadline is handled before this.
func killedBySignal(err error) bool {
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		return false
	}
	ws, ok := exitErr.Sys().(syscall.WaitStatus)
	return ok && ws.Signaled() && ws.Signal() == syscall.SIGKILL
}

// outOfMemory reports the Go runtime's fatal error for an allocation the
// kernel refused.
func outOfMemory(stderr string) bool {
	return strings.Contains(stderr, "out of memory") || strings.Contains(stderr, "cannot allocate memory")
}

// childGoEnv are the Go runtime variables a child inherits. They are named one
// by one: a prefix match on "GO" would also pass GOOGLE_APPLICATION_CREDENTIALS
// and the like. GOMAXPROCS and GOMEMLIMIT are overridden by the child itself
// (runChild, guardMemory) and passed only so the runtime starts as the parent's.
var childGoEnv = map[string]bool{
	"GODEBUG":     true,
	"GOGC":        true,
	"GOMAXPROCS":  true,
	"GOMEMLIMIT":  true,
	"GOTRACEBACK": true,
}

// childEnv is the child's environment: only what can change how Go or CUE
// behaves, so evaluation matches the parent's, and the child marker. Nothing
// else (credentials, service addresses) is passed.
func childEnv() []string {
	env := []string{EnvChild + "=1"}
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if name == EnvChild {
			continue
		}
		if strings.HasPrefix(name, "CUE_") || childGoEnv[name] {
			env = append(env, kv)
		}
	}
	return env
}

// MaybeRunChild runs the request on stdin and exits if this process is a
// child started by Run; otherwise it returns at once. Call it first in main(),
// and in TestMain for a test binary that exercises Run.
func MaybeRunChild() {
	if os.Getenv(EnvChild) != "1" {
		return
	}
	// The result goes to the real stdout; anything the op prints (code it
	// calls may fmt.Printf) goes to stderr, so it cannot garble the result.
	result := os.Stdout
	os.Stdout = os.Stderr
	os.Exit(runChild(os.Stdin, result, os.Stderr))
}

func runChild(stdin io.Reader, stdout, stderr io.Writer) int {
	raw, err := io.ReadAll(io.LimitReader(stdin, maxRequest+1))
	if err != nil || len(raw) > maxRequest {
		fmt.Fprintf(stderr, "subproc: cannot read request: %v (%d bytes)\n", err, len(raw))
		return exitBadRequest
	}
	var req request
	if err := json.Unmarshal(raw, &req); err != nil {
		fmt.Fprintf(stderr, "subproc: malformed request: %v\n", err)
		return exitBadRequest
	}
	opsMu.RLock()
	fn, ok := ops[req.Op]
	opsMu.RUnlock()
	if !ok {
		fmt.Fprintf(stderr, "subproc: unknown op %q\n", req.Op)
		return exitBadRequest
	}
	// One CPU: the wall-clock deadline then bounds the CPU time a child takes
	// from the pod, too.
	runtime.GOMAXPROCS(1)
	guardMemory(req.Memory)

	res := result{OK: true}
	out, err := callOp(fn, req.Payload)
	if len(out) <= maxOutput {
		res.Out = out
	}
	if err != nil {
		msg := err.Error()
		if len(msg) > maxOpError {
			msg = msg[:maxOpError]
		}
		res = result{Err: msg}
	}
	encoded, _ := json.Marshal(res)
	if _, err := stdout.Write(encoded); err != nil {
		return exitBadRequest
	}
	return 0
}

// callOp runs fn, turning a panic into an error: the parent then repeats the
// call in-process, where the handler's own handling applies.
func callOp(fn func([]byte) ([]byte, error), payload []byte) (out []byte, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic: %v", r)
		}
	}()
	return fn(payload)
}

// guardMemory bounds the child's heap at budget bytes. SetMemoryLimit makes
// the GC work to stay under it, and the watchdog exits once live objects pass
// it anyway. The parent's check of the child's resident memory covers what
// the watchdog cannot see, and preferOOMKill makes the kernel take the child,
// not vela-core, if the pod runs out of memory first.
//
// There is deliberately no address-space limit (RLIMIT_AS). The Go runtime
// does not survive one: once the kernel refuses it a mapping it may crash
// anywhere, for instance with SIGSEGV in the GC's mark queue (greenteagc's
// newSpanSPMC uses sysAlloc's result unchecked), an exit that looks like a
// crash, not like memory. Address space a child reserves but does not touch
// costs the pod nothing; memory it touches is resident and the parent sees it.
func guardMemory(budget int64) {
	if budget <= 0 {
		budget = DefaultMemoryBudget
	}
	debug.SetMemoryLimit(budget)
	preferOOMKill()
	go watchHeap(budget)
}

func watchHeap(budget int64) {
	sample := []metrics.Sample{{Name: "/memory/classes/heap/objects:bytes"}}
	// The ticker runs for the life of the child, which ends in os.Exit.
	t := time.NewTicker(watchdogInterval)
	for range t.C {
		metrics.Read(sample)
		if sample[0].Value.Kind() == metrics.KindUint64 && sample[0].Value.Uint64() > uint64(budget) {
			fmt.Fprintf(os.Stderr, "subproc: heap passed the %s budget\n", formatBytes(budget))
			os.Exit(exitMemory)
		}
	}
}

func formatBytes(n int64) string {
	switch {
	case n >= 1<<30 && n%(1<<30) == 0:
		return fmt.Sprintf("%dGiB", n>>30)
	case n >= 1<<20 && n%(1<<20) == 0:
		return fmt.Sprintf("%dMiB", n>>20)
	case n >= 1<<10 && n%(1<<10) == 0:
		return fmt.Sprintf("%dKiB", n>>10)
	}
	return fmt.Sprintf("%dB", n)
}

// limitWriter keeps the first max bytes written to it.
type limitWriter struct {
	buf bytes.Buffer
	max int
}

func (w *limitWriter) Write(p []byte) (int, error) {
	if room := w.max - w.buf.Len(); room > 0 {
		if len(p) > room {
			w.buf.Write(p[:room])
		} else {
			w.buf.Write(p)
		}
	}
	return len(p), nil
}

func (w *limitWriter) Bytes() []byte { return w.buf.Bytes() }

// tailWriter keeps the last max bytes written to it.
type tailWriter struct {
	buf []byte
	max int
}

func (w *tailWriter) Write(p []byte) (int, error) {
	w.buf = append(w.buf, p...)
	if over := len(w.buf) - w.max; over > 0 {
		w.buf = append(w.buf[:0], w.buf[over:]...)
	}
	return len(p), nil
}

func (w *tailWriter) Bytes() []byte { return w.buf }

// stderrLog keeps the start of a child's stderr, where the Go runtime prints
// the reason for a fatal error, and its tail, where the op's own last words are.
// A goroutine dump after the reason easily runs past a tail of any size.
type stderrLog struct {
	head limitWriter
	tail tailWriter
	// total is how many bytes were written.
	total int
}

func newStderrLog() *stderrLog {
	return &stderrLog{head: limitWriter{max: stderrHead}, tail: tailWriter{max: stderrTail}}
}

func (w *stderrLog) Write(p []byte) (int, error) {
	w.total += len(p)
	_, _ = w.head.Write(p)
	return w.tail.Write(p)
}

// String returns the head, then what of the tail came after it: every byte
// written once, with "..." where bytes between the two were dropped.
func (w *stderrLog) String() string {
	head := string(w.head.Bytes())
	after := w.total - w.head.buf.Len()
	if after <= 0 {
		return head
	}
	tail := w.tail.Bytes()
	if after <= len(tail) {
		return head + string(tail[len(tail)-after:])
	}
	return head + "\n...\n" + string(tail)
}
