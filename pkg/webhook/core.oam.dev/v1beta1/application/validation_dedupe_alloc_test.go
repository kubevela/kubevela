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

package application

import (
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"testing"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/cuecontext"
	"github.com/stretchr/testify/require"

	"github.com/oam-dev/kubevela/pkg/utils/subproc"
)

// copyingVolumeDedup is how the built-in workloads removed duplicate volumes before they
// stopped copying them: it keyed a copy of every volume by name and then by position. Each
// volume is computed from the parameters, so CUE built every copy as a value of its own.
const copyingVolumeDedup = `_volumesByName: {for i, v in volumesList {(v.name): "\(i)": v}}
deDupVolumesArray: [for _, byPosition in _volumesByName {[for _, v in byPosition {v}][0]}]`

// shippedVolumeDedup is the shipped form: positions only, keyed by name, and each kept volume
// read back from volumesList.
const shippedVolumeDedup = `_volumesAtByName: {for i, v in volumesList {(v.name): "\(i)": i}}
deDupVolumesArray: [for _, at in _volumesAtByName {volumesList[[for _, i in at {i}][0]]}]`

// Validating a webservice whose volumes fill the in-process threshold allocates less with the
// shipped dedupe than with the copying one: about 11% less in all under the evaluator the chart
// selects (85 MiB against 76 MiB). Under the newer evaluator the two cost the same. Both keep the
// same volumes.
func TestVolumeDedupKeepsValidationSmall(t *testing.T) {
	dedupe := func(form string) string {
		v := cuecontext.New().CompileString(`volumesList: [{name: "a", x: 1}, {name: "b", x: 2}, {name: "a", x: 3}, {name: "c", x: 4}, {name: "b", x: 5}]` + "\n" + form)
		require.NoError(t, v.Err())
		out, err := v.LookupPath(cue.ParsePath("deDupVolumesArray")).MarshalJSON()
		require.NoError(t, err)
		return string(out)
	}
	require.JSONEq(t, `[{"name":"a","x":1},{"name":"b","x":2},{"name":"c","x":4}]`, dedupe(shippedVolumeDedup))
	require.Equal(t, dedupe(copyingVolumeDedup), dedupe(shippedVolumeDedup), "both dedupes keep the same volumes")

	underChartCUEExperiment(t)

	def := shippedDefinition(t, "webservice")
	var lines []string
	for _, l := range strings.Split(def.Spec.Schematic.CUE.Template, "\n") {
		lines = append(lines, strings.TrimSpace(l))
	}
	shipped := strings.Join(lines, "\n")
	require.Contains(t, shipped, shippedVolumeDedup, "the shipped webservice removes duplicate volumes without copying them")
	copying := def.DeepCopy()
	copying.Spec.Schematic.CUE.Template = strings.Replace(shipped, shippedVolumeDedup, copyingVolumeDedup, 1)

	prev := subproc.SetEnabled(false)
	defer subproc.SetEnabled(prev)
	app := webserviceApp(volumesProps(1736))
	allocated := func(h *ValidatingHandler) uint64 {
		var runs []uint64
		for i := 0; i < 3; i++ {
			var before, after runtime.MemStats
			runtime.GC()
			runtime.ReadMemStats(&before)
			require.Empty(t, componentErrors(h, app))
			runtime.ReadMemStats(&after)
			runs = append(runs, after.TotalAlloc-before.TotalAlloc)
		}
		sort.Slice(runs, func(i, j int) bool { return runs[i] < runs[j] })
		return runs[1]
	}
	withCopies, withoutCopies := allocated(ctxHandler(copying)), allocated(ctxHandler(def))
	t.Logf("validating 1736 volumes allocates %d MiB with the copying dedupe, %d MiB shipped", withCopies>>20, withoutCopies>>20)
	require.Less(t, float64(withoutCopies), 0.95*float64(withCopies))
}

// chartCUEExperiment is the CUE_EXPERIMENT the chart sets on the controller by default
// (featureGates.enableCueExpVariable). CUE reads it once per process, so the tests that measure
// what that evaluator costs run again in a process of their own with it set.
const chartCUEExperiment = "evalv3=0,keepvalidators=0"

// chartEvaluatorTests run only under chartCUEExperiment, and only from
// TestCostsUnderChartCUEExperiment.
var chartEvaluatorTests = []string{
	"TestVolumeDedupKeepsValidationSmall",
	"TestManyComponentsAreBoundedUnderChartEvaluator",
}

func TestCostsUnderChartCUEExperiment(t *testing.T) {
	if os.Getenv("CUE_EXPERIMENT") != "" {
		t.Skip("already running under CUE_EXPERIMENT=" + os.Getenv("CUE_EXPERIMENT"))
	}
	cmd := exec.Command(os.Args[0], "-test.run", "^("+strings.Join(chartEvaluatorTests, "|")+")$", "-test.count=1", "-test.v") //nolint:gosec // re-runs this test binary
	cmd.Env = append(os.Environ(), "CUE_EXPERIMENT="+chartCUEExperiment)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("tests fail under CUE_EXPERIMENT=%s: %v\n%s", chartCUEExperiment, err, out)
	}
	for _, name := range chartEvaluatorTests {
		if !regexp.MustCompile(`(?m)^--- PASS: ` + regexp.QuoteMeta(name) + ` `).Match(out) {
			t.Fatalf("%s did not run under CUE_EXPERIMENT=%s:\n%s", name, chartCUEExperiment, out)
		}
	}
}

// underChartCUEExperiment skips a test unless this process runs chartCUEExperiment.
func underChartCUEExperiment(t *testing.T) {
	t.Helper()
	if os.Getenv("CUE_EXPERIMENT") != chartCUEExperiment {
		t.Skip("measures the evaluator the chart selects; run by TestCostsUnderChartCUEExperiment")
	}
}
