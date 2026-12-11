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
	"bytes"
	"os"
	"strconv"
)

// preferOOMKill makes the child the first process the kernel's OOM killer
// takes, so that if the pod's cgroup runs out of memory before the parent's
// RSS check has stopped the child, the child dies and vela-core does not. Any
// process may raise its own oom_score_adj. A failure (no procfs) is ignored:
// the RSS check and the heap watchdog still apply.
func preferOOMKill() {
	_ = os.WriteFile("/proc/self/oom_score_adj", []byte("1000"), 0)
}

// residentPeak returns the peak resident set size of process pid in bytes,
// from VmHWM in /proc/<pid>/status. That is the high-water mark of the
// process's own memory since its exec, so it also counts a spike between two
// reads.
//
// The rusage of an exited child (ru_maxrss) is no substitute: Go starts a
// child with CLONE_VM, and at exec Linux folds the high-water mark of the
// memory it shared, the parent's, into the child's ru_maxrss, so a child of a
// large vela-core reports vela-core's peak.
func residentPeak(pid int) (int64, bool) {
	raw, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/status")
	if err != nil {
		return 0, false
	}
	for _, line := range bytes.Split(raw, []byte("\n")) {
		rest, ok := bytes.CutPrefix(line, []byte("VmHWM:"))
		if !ok {
			continue
		}
		fields := bytes.Fields(rest)
		if len(fields) < 1 {
			return 0, false
		}
		kib, err := strconv.ParseInt(string(fields[0]), 10, 64)
		if err != nil {
			return 0, false
		}
		return kib << 10, true
	}
	// A zombie has no memory left and no VmHWM line.
	return 0, false
}
