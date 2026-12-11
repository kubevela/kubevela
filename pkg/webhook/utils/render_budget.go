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

package utils

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// The render budget grows with what the container is given. A render holds
// memory in proportion to its parameters and takes CPU in proportion to them
// too, so the budget is the smaller of what the memory limit and the CPU limit
// allow, and never less than DefaultApplicationRenderBudget, which fits the
// vela-core chart's default 1Gi and 500m.
const (
	// renderMemoryShare is the share of the memory the bounded children leave
	// (the container's limit less every child slot's budget) that in-process renders
	// may hold together; the controllers keep the rest.
	renderMemoryShare = 4
	// renderHeapPerParameterByte is the heap a render holds per byte of
	// parameters: a little above the 55MiB to 70MiB measured for 64KiB, as the
	// cost varies with the template and the CUE version.
	renderHeapPerParameterByte = 1 << 10
	// rendersPerCore is how many renders at the threshold each core of the
	// CPU limit carries at once: each takes about 0.3s of CPU, so four take
	// about 1.2s, far inside the API server's 10s webhook timeout.
	rendersPerCore = 4
	// cgroupRoot is where the container's cgroup files are mounted.
	cgroupRoot = "/sys/fs/cgroup"
)

// renderBudgetForLimits is the render budget, in bytes of parameters, for a
// container with memory bytes and cpuMillis of CPU, zero meaning no limit,
// whose bounded children may hold child bytes together.
func renderBudgetForLimits(memory, child, cpuMillis int64) int64 {
	budget := int64(-1)
	if memory > 0 {
		left := memory - child
		if left <= 0 {
			return DefaultApplicationRenderBudget
		}
		budget = left / renderMemoryShare / renderHeapPerParameterByte
	}
	if cpuMillis > 0 {
		byCPU := cpuMillis * rendersPerCore * DefaultApplicationEvalThreshold / 1000
		if budget < 0 || byCPU < budget {
			budget = byCPU
		}
	}
	if budget < DefaultApplicationRenderBudget {
		return DefaultApplicationRenderBudget
	}
	return budget
}

// containerLimits reads the container's memory limit in bytes and CPU limit
// in millicores from the cgroup files under root, v2 first, then v1 (cpu, or
// the co-mounted cpu,cpuacct). A limit
// that is absent, unlimited or unreadable is zero.
func containerLimits(root string) (memory, cpuMillis int64) {
	if s, ok := readCgroup(root, "memory.max"); ok {
		memory = positive(s)
	} else if s, ok := readCgroup(root, "memory/memory.limit_in_bytes"); ok {
		memory = positive(s)
		// v1 writes a page-rounded maximum for no limit.
		if memory >= 1<<62 {
			memory = 0
		}
	}
	if s, ok := readCgroup(root, "cpu.max"); ok {
		if f := strings.Fields(s); len(f) == 2 {
			cpuMillis = millicores(positive(f[0]), positive(f[1]))
		}
	} else {
		// v1 mounts cpu together with cpuacct; most runtimes add a cpu
		// symlink to it, but not all.
		for _, dir := range []string{"cpu", "cpu,cpuacct"} {
			q, ok := readCgroup(root, dir+"/cpu.cfs_quota_us")
			if !ok {
				continue
			}
			if p, ok := readCgroup(root, dir+"/cpu.cfs_period_us"); ok {
				cpuMillis = millicores(positive(q), positive(p))
			}
			break
		}
	}
	return memory, cpuMillis
}

func readCgroup(root, name string) (string, bool) {
	b, err := os.ReadFile(filepath.Join(root, name)) //nolint:gosec // a fixed cgroup file
	if err != nil {
		return "", false
	}
	return strings.TrimSpace(string(b)), true
}

// positive parses a positive integer, or returns zero for anything else
// ("max", -1, garbage).
func positive(s string) int64 {
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n <= 0 {
		return 0
	}
	return n
}

func millicores(quota, period int64) int64 {
	if quota <= 0 || period <= 0 {
		return 0
	}
	return quota * 1000 / period
}
