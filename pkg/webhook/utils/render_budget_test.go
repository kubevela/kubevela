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
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/oam-dev/kubevela/pkg/utils/subproc"
)

// The render budget grows with the memory and CPU the container is given, never below the
// default, and takes the smaller of what each allows.
func TestRenderBudgetForLimits(t *testing.T) {
	const Mi, Gi = int64(1 << 20), int64(1 << 30)
	for name, c := range map[string]struct {
		memory, child, cpuMillis, want int64
	}{
		"the chart default (1Gi, 500m) keeps the default":                             {1 * Gi, 256 * Mi, 500, DefaultApplicationRenderBudget},
		"no limits keep the default":                                                  {0, 256 * Mi, 0, DefaultApplicationRenderBudget},
		"4Gi with no CPU limit: a quarter of what the child leaves, at 1KiB per byte": {4 * Gi, 256 * Mi, 0, (4*Gi - 256*Mi) / 4 / renderHeapPerParameterByte},
		"4Gi on 2 cores: CPU allows less":                                             {4 * Gi, 256 * Mi, 2000, 2 * rendersPerCore * DefaultApplicationEvalThreshold},
		"8 cores with no memory limit: CPU alone":                                     {0, 256 * Mi, 8000, 8 * rendersPerCore * DefaultApplicationEvalThreshold},
		"a limit below the child's budget keeps the default":                          {128 * Mi, 256 * Mi, 4000, DefaultApplicationRenderBudget},
		// Two child slots (Application and definition), each 256Mi.
		"the chart default with two child slots keeps the default": {1 * Gi, 512 * Mi, 500, DefaultApplicationRenderBudget},
		"4Gi with two child slots: a quarter of what both leave":   {4 * Gi, 512 * Mi, 0, (4*Gi - 512*Mi) / 4 / renderHeapPerParameterByte},
	} {
		t.Run(name, func(t *testing.T) {
			require.Equal(t, c.want, renderBudgetForLimits(c.memory, c.child, c.cpuMillis))
		})
	}
}

// The container's limits are read from cgroup v2, or v1, and an absent or unlimited one reads as
// zero, meaning no limit.
func TestContainerLimits(t *testing.T) {
	write := func(t *testing.T, root string, files map[string]string) {
		t.Helper()
		for name, content := range files {
			p := filepath.Join(root, name)
			require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
			require.NoError(t, os.WriteFile(p, []byte(content), 0o600))
		}
	}
	for name, c := range map[string]struct {
		files             map[string]string
		memory, cpuMillis int64
	}{
		"v2 with limits": {map[string]string{"memory.max": "1073741824\n", "cpu.max": "50000 100000\n"}, 1 << 30, 500},
		"v2 unlimited":   {map[string]string{"memory.max": "max\n", "cpu.max": "max 100000\n"}, 0, 0},
		"v1 with limits": {map[string]string{"memory/memory.limit_in_bytes": "2147483648\n", "cpu/cpu.cfs_quota_us": "200000\n", "cpu/cpu.cfs_period_us": "100000\n"}, 2 << 30, 2000},
		// Without the cpu -> cpu,cpuacct symlink runc and systemd usually add.
		"v1 with only the co-mounted cpu,cpuacct": {map[string]string{"memory/memory.limit_in_bytes": "2147483648\n", "cpu,cpuacct/cpu.cfs_quota_us": "150000\n", "cpu,cpuacct/cpu.cfs_period_us": "100000\n"}, 2 << 30, 1500},
		"v1 unlimited":         {map[string]string{"memory/memory.limit_in_bytes": "9223372036854771712\n", "cpu/cpu.cfs_quota_us": "-1\n", "cpu/cpu.cfs_period_us": "100000\n"}, 0, 0},
		"nothing to read":      {map[string]string{}, 0, 0},
		"malformed is ignored": {map[string]string{"memory.max": "lots\n", "cpu.max": "a b\n"}, 0, 0},
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			write(t, root, c.files)
			memory, cpuMillis := containerLimits(root)
			require.Equal(t, c.memory, memory)
			require.Equal(t, c.cpuMillis, cpuMillis)
		})
	}
}

// An explicit budget replaces the one derived from the limits; zero or less goes back to
// deriving it.
func TestSetApplicationRenderBudget(t *testing.T) {
	t.Cleanup(func() { SetApplicationRenderBudget(DefaultApplicationRenderBudget) })
	SetApplicationRenderBudget(1 << 20)
	require.Equal(t, int64(1<<20), ApplicationRenderBudget())
	SetApplicationRenderBudget(0)
	require.GreaterOrEqual(t, ApplicationRenderBudget(), int64(DefaultApplicationRenderBudget), "a derived budget is never below the default")
}

// The derived budget leaves room for every child slot, not one: the Application
// and definition guards each run a child of their own at once.
func TestRenderBudgetLeavesRoomForEveryChild(t *testing.T) {
	prev := subproc.SetEnabled(true)
	t.Cleanup(func() { subproc.SetEnabled(prev) })
	require.Equal(t, 2, subproc.MaxChildren(), "an Application slot and a definition slot")
	require.Equal(t, int64(subproc.MaxChildren())*subproc.DefaultLimits().Memory, childrenMemory())
	// With isolation off no child runs, so none is reserved for.
	subproc.SetEnabled(false)
	require.Zero(t, childrenMemory())
}
