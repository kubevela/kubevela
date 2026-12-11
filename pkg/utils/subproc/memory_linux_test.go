//go:build linux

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
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"runtime/debug"
	"strconv"
	"syscall"
	"testing"
	"time"
)

type gcNode struct {
	next *gcNode
	_    [2]uintptr
}

var (
	nodeSink   []*gcNode
	stringSink string
)

// touchAnon maps n bytes outside the Go heap, where the heap watchdog cannot
// see them, and writes to every page so they are resident.
func touchAnon(payload []byte) error {
	n, err := strconv.Atoi(string(payload))
	if err != nil {
		return err
	}
	b, err := syscall.Mmap(-1, 0, n, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_PRIVATE|syscall.MAP_ANON)
	if err != nil {
		return err
	}
	for i := 0; i < len(b); i += os.Getpagesize() {
		b[i] = 1
	}
	return nil
}

func init() {
	Register("test/reserve-then-grow", func([]byte) error {
		// Reserve address space the way the Go runtime does for its arenas,
		// up to 2GiB, stopping early if the kernel refuses (as it does once an
		// RLIMIT_AS is reached). Then grow a heap of small pointer-holding
		// objects, which the GC has to mark.
		reserve := func(chunk, upTo int) int {
			total := 0
			for total < upTo {
				if _, err := syscall.Mmap(-1, 0, chunk, syscall.PROT_NONE, syscall.MAP_PRIVATE|syscall.MAP_ANON); err != nil {
					break
				}
				total += chunk
			}
			return total
		}
		got := 0
		for _, chunk := range []int{64 << 20, 1 << 20, 4 << 10} {
			got += reserve(chunk, 2<<30-got)
		}
		var last *gcNode
		for {
			for i := 0; i < 1<<16; i++ {
				last = &gcNode{next: last}
				nodeSink = append(nodeSink, last)
			}
		}
	})
	Register("test/double", func([]byte) error {
		// The shape of a doubling template: each step allocates and copies
		// twice what the step before did.
		s := "x"
		for i := 0; i < 40; i++ {
			s += s
			stringSink = s
		}
		return nil
	})
	Register("test/touch-then-crash", func(payload []byte) error {
		if err := touchAnon(payload); err != nil {
			return err
		}
		// Live a few of the parent's RSS reads, then die the way a Go runtime
		// crash does: no result, exit status 2 and no mention of memory.
		time.Sleep(100 * time.Millisecond)
		fmt.Fprintln(os.Stderr, "SIGSEGV: segmentation violation")
		os.Exit(2)
		return nil
	})
	Register("test/nap-then-ok", func([]byte) error {
		// Outlive several of the parent's RSS reads, then succeed.
		time.Sleep(200 * time.Millisecond)
		return nil
	})
	Register("test/touch-then-sleep", func(payload []byte) error {
		if err := touchAnon(payload); err != nil {
			return err
		}
		time.Sleep(time.Hour)
		return nil
	})
}

// memLimits is what the memory tests run with: the memory budget the other
// tests use, and a time budget long enough that on a loaded machine only
// memory can stop the child.
var memLimits = Limits{Memory: testLimits.Memory, Timeout: 30 * time.Second}

func wantMemory(t *testing.T, err error) *ErrBudgetExceeded {
	t.Helper()
	var budget *ErrBudgetExceeded
	if !errors.As(err, &budget) || budget.Kind != KindMemory {
		var failed *ErrChildFailed
		if errors.As(err, &failed) {
			t.Fatalf("want memory ErrBudgetExceeded, got %v: %.600s", err, failed.Stderr)
		}
		t.Fatalf("want memory ErrBudgetExceeded, got %v", err)
	}
	return budget
}

// A child whose address space is mostly reserved (vela-core's runtime
// reserves over 1GiB of it at start on arm64) must still be stopped for its
// memory, with the memory budget error, every time. With an RLIMIT_AS
// backstop, the kernel then refuses the GC's own small mappings and the Go
// runtime crashes with SIGSEGV in its mark queue (greenteagc's newSpanSPMC
// does not check sysAlloc), an exit the parent took for a crash.
func TestRunAddressSpaceReservedIsMemory(t *testing.T) {
	enable(t)
	for i := 0; i < 20; i++ {
		wantMemory(t, Run(context.Background(), "test/reserve-then-grow", nil, memLimits))
	}
}

var parentBallast []byte

// A child over its budget is stopped for its memory, whatever it then dies
// of; a child under it that crashes is a crash. The child's own memory is what
// counts, not the parent's: the rusage of a child (ru_maxrss) carries the
// parent's peak RSS on Linux, and would make every crash under a vela-core
// larger than the budget read as memory.
func TestRunAbnormalExitOverBudgetIsMemory(t *testing.T) {
	enable(t)
	t.Run("over budget", func(t *testing.T) {
		wantMemory(t, Run(context.Background(), "test/touch-then-crash", []byte(strconv.Itoa(96<<20)), memLimits))
	})
	t.Run("under budget, parent over it", func(t *testing.T) {
		parentBallast = make([]byte, 2*testLimits.Memory)
		for i := range parentBallast {
			parentBallast[i] = 1
		}
		// Return the ballast to the OS, not only to the heap, so the tests after
		// this one do not run beside 2x the budget of resident parent memory.
		t.Cleanup(func() {
			parentBallast = nil
			runtime.GC()
			debug.FreeOSMemory()
		})
		err := Run(context.Background(), "test/touch-then-crash", []byte(strconv.Itoa(4<<20)), memLimits)
		var failed *ErrChildFailed
		if !errors.As(err, &failed) || failed.ExitCode != 2 {
			t.Fatalf("want ErrChildFailed(2), got %v", err)
		}
	})
}

// Resident memory the heap watchdog cannot see (outside the Go heap, or
// while the child's one P is busy) is stopped by the parent, promptly, and
// reported as memory, not time.
func TestRunResidentMemoryOverBudgetIsKilled(t *testing.T) {
	enable(t)
	start := time.Now()
	wantMemory(t, Run(context.Background(), "test/touch-then-sleep", []byte(strconv.Itoa(96<<20)), memLimits))
	// Far under the 30s time budget, which would otherwise stop it; generous
	// for a loaded machine, where starting the child alone can take a second.
	if d := time.Since(start); d > 10*time.Second {
		t.Fatalf("over-budget child stopped after %s", d)
	}
}

// Without an address-space limit, how far past its budget a doubling child
// gets is bounded by the parent's RSS check: one doubling step past the budget
// (the copy that crossed it) plus what it copies before the next read. The
// bound allows for a loaded machine delaying a read; the doubling would
// otherwise run on to GiBs.
func TestRunMemoryOvershootIsBounded(t *testing.T) {
	enable(t)
	for i := 0; i < 10; i++ {
		budget := wantMemory(t, Run(context.Background(), "test/double", nil, memLimits))
		if budget.PeakRSS > 4*memLimits.Memory {
			t.Fatalf("child peaked at %s for a %s budget", formatBytes(budget.PeakRSS), formatBytes(memLimits.Memory))
		}
	}
}

// A child the RSS check found over its budget is refused for its memory even
// if it exits 0 before the kill lands. The kill is held back here, so the
// child always wins that race.
func TestRunOverBudgetThenExitZeroIsMemory(t *testing.T) {
	enable(t)
	prev := killChild
	killChild = func(*os.Process) error { return nil }
	t.Cleanup(func() { killChild = prev })
	// A budget below any child's resident memory, so the first read is over it.
	limits := Limits{Memory: 1 << 20, Timeout: 30 * time.Second}
	wantMemory(t, Run(context.Background(), "test/nap-then-ok", nil, limits))
}
