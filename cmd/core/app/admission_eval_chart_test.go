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

package app

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"helm.sh/helm/v3/pkg/chart/loader"
	"helm.sh/helm/v3/pkg/chartutil"
	"helm.sh/helm/v3/pkg/engine"
)

// The size above which an Application is rendered first in the bounded child is a chart value,
// passed to the controller as --admission-eval-application-threshold.
func TestChartPassesTheApplicationEvalThreshold(t *testing.T) {
	render := func(values map[string]interface{}) string {
		chart, err := loader.Load("../../../charts/vela-core")
		require.NoError(t, err)
		vals, err := chartutil.ToRenderValues(chart, values,
			chartutil.ReleaseOptions{Name: "kubevela", Namespace: "vela-system", IsInstall: true}, chartutil.DefaultCapabilities)
		require.NoError(t, err)
		out, err := engine.Render(chart, vals)
		require.NoError(t, err)
		return out["vela-core/templates/kubevela-controller.yaml"]
	}
	require.Contains(t, render(nil), `"--admission-eval-application-threshold=64Ki"`)
	require.Contains(t, render(map[string]interface{}{"admissionWebhooks": map[string]interface{}{
		"evalIsolation": map[string]interface{}{"applicationThreshold": "16Ki"}}}),
		`"--admission-eval-application-threshold=16Ki"`)
}

// The render budget is a chart value, passed as --admission-render-budget; 0, the default, derives
// it from the container's limits.
func TestChartPassesTheRenderBudget(t *testing.T) {
	render := func(values map[string]interface{}) string {
		chart, err := loader.Load("../../../charts/vela-core")
		require.NoError(t, err)
		vals, err := chartutil.ToRenderValues(chart, values,
			chartutil.ReleaseOptions{Name: "kubevela", Namespace: "vela-system", IsInstall: true}, chartutil.DefaultCapabilities)
		require.NoError(t, err)
		out, err := engine.Render(chart, vals)
		require.NoError(t, err)
		return out["vela-core/templates/kubevela-controller.yaml"]
	}
	require.Contains(t, render(nil), `"--admission-render-budget=0"`)
	require.Contains(t, render(map[string]interface{}{"admissionWebhooks": map[string]interface{}{
		"evalIsolation": map[string]interface{}{"renderBudget": "1Mi"}}}),
		`"--admission-render-budget=1Mi"`)
}

// renderControllerWithout renders the controller template as helm upgrade --reuse-values does
// for a release installed from an older chart: the chart's defaults are the old release's, so
// the keys listed (dotted paths) are absent unless overrides set them.
func renderControllerWithout(t *testing.T, overrides map[string]interface{}, removed ...string) (map[string]string, error) {
	t.Helper()
	chart, err := loader.Load("../../../charts/vela-core")
	require.NoError(t, err)
	for _, path := range removed {
		parts := strings.Split(path, ".")
		m := chart.Values
		for _, p := range parts[:len(parts)-1] {
			m = m[p].(map[string]interface{})
		}
		delete(m, parts[len(parts)-1])
	}
	vals, err := chartutil.ToRenderValues(chart, overrides,
		chartutil.ReleaseOptions{Name: "kubevela", Namespace: "vela-system", IsInstall: false, IsUpgrade: true}, chartutil.DefaultCapabilities)
	require.NoError(t, err)
	return engine.Render(chart, vals)
}

// A release whose values predate evalIsolation upgrades with --reuse-values and gets the
// defaults values.yaml documents, instead of failing to render on a nil map.
func TestChartEvalIsolationDefaultsWhenValuesPredateIt(t *testing.T) {
	out, err := renderControllerWithout(t, nil, "admissionWebhooks.evalIsolation")
	require.NoError(t, err)
	got := out["vela-core/templates/kubevela-controller.yaml"]
	for _, flag := range []string{
		`"--admission-eval-isolation=true"`,
		`"--admission-eval-memory=256Mi"`,
		`"--admission-eval-timeout=5s"`,
		`"--admission-eval-application-threshold=64Ki"`,
		`"--admission-render-budget=0"`,
	} {
		require.Contains(t, got, flag)
	}

	// Only some keys set: the rest default, and an explicit false stays false.
	out, err = renderControllerWithout(t, map[string]interface{}{"admissionWebhooks": map[string]interface{}{
		"evalIsolation": map[string]interface{}{"enabled": false, "memory": "128Mi"}}}, "admissionWebhooks.evalIsolation")
	require.NoError(t, err)
	got = out["vela-core/templates/kubevela-controller.yaml"]
	require.Contains(t, got, `"--admission-eval-isolation=false"`)
	require.Contains(t, got, `"--admission-eval-memory=128Mi"`)
	require.Contains(t, got, `"--admission-eval-timeout=5s"`)

	// 0 is a meaningful threshold (every Application with parameters goes to the child).
	out, err = renderControllerWithout(t, map[string]interface{}{"admissionWebhooks": map[string]interface{}{
		"evalIsolation": map[string]interface{}{"applicationThreshold": 0}}}, "admissionWebhooks.evalIsolation")
	require.NoError(t, err)
	require.Contains(t, out["vela-core/templates/kubevela-controller.yaml"], `"--admission-eval-application-threshold=0"`)
}

// The default render is unchanged by the defaulting.
func TestChartEvalIsolationDefaultRenderUnchanged(t *testing.T) {
	out, err := renderControllerWithout(t, nil)
	require.NoError(t, err)
	got := out["vela-core/templates/kubevela-controller.yaml"]
	require.Contains(t, got, "            - \"--admission-eval-isolation=true\"\n"+
		"            - \"--admission-eval-memory=256Mi\"\n"+
		"            - \"--admission-eval-timeout=5s\"\n"+
		"            - \"--admission-eval-application-threshold=64Ki\"\n"+
		"            - \"--admission-render-budget=0\"\n")
}

// The controller's Helm post-render follows the isolation setting, so it is passed with the
// webhooks off too, and turning isolation off then reaches the controller.
func TestChartPassesEvalIsolationWithTheWebhooksOff(t *testing.T) {
	out, err := renderControllerWithout(t, map[string]interface{}{"admissionWebhooks": map[string]interface{}{
		"enabled": false, "evalIsolation": map[string]interface{}{"enabled": false, "memory": "128Mi", "timeout": "3s"}}})
	require.NoError(t, err)
	got := out["vela-core/templates/kubevela-controller.yaml"]
	require.NotContains(t, got, `"--use-webhook=true"`)
	require.Contains(t, got, `"--admission-eval-isolation=false"`)
	require.Contains(t, got, `"--admission-eval-memory=128Mi"`)
	require.Contains(t, got, `"--admission-eval-timeout=3s"`)

	out, err = renderControllerWithout(t, map[string]interface{}{"admissionWebhooks": map[string]interface{}{"enabled": false}})
	require.NoError(t, err)
	require.Contains(t, out["vela-core/templates/kubevela-controller.yaml"], `"--admission-eval-isolation=true"`)
}

// evalIsolation renders the controller with the given admissionWebhooks.evalIsolation values.
func evalIsolation(t *testing.T, values map[string]interface{}) (string, error) {
	t.Helper()
	out, err := renderControllerWithout(t, map[string]interface{}{"admissionWebhooks": map[string]interface{}{"evalIsolation": values}})
	return out[controllerTemplate], err
}

// The chart refuses evalIsolation values the controller's flags would refuse at start, so a bad
// value fails the install or upgrade instead of leaving vela-core crash-looping: a duration
// time.ParseDuration refuses or that is not positive (0.1ns parses to 0), and a quantity
// resource.ParseQuantity refuses, that is not positive, or that overflows the int64 the flag
// holds. It is stricter than the flags in one way: a quantity that is not a whole number of bytes
// (256m is a quarter of a byte, which the flag rounds up to 1) is refused as a typo for 256M or
// 256Mi.
func TestChartRefusesEvalIsolationValuesTheFlagsRefuse(t *testing.T) {
	for key, bad := range map[string][]interface{}{
		"timeout": {float64(10), "10", "0s", "-5s", "5 s", "five", "", ".", "0.1ns", "1.5", "2562048h",
			"2562047h47m17s", "9223372036854775808ns"},
		"memory": {float64(0), float64(-1), 1.5, "0", "0Mi", "-256Mi", "256MB", "256m", "", "0.5", "1.1Ki", "1e-3", "5n",
			"8Ei", "9223372036854775808", "99999999999999999999999", "1e19", "1e400", float64(1e20)},
		"applicationThreshold": {float64(-1), 1.5, "-64Ki", "64KB", ""},
		"renderBudget":         {float64(-1), 0.5, "-1Mi", "1MB", ""},
	} {
		for _, value := range bad {
			_, err := evalIsolation(t, map[string]interface{}{key: value})
			require.ErrorContains(t, err, "admissionWebhooks.evalIsolation."+key+" must be", "%s: %v", key, value)
		}
	}
}

// enabled must be a boolean: a string such as "no" or "off" rendered into
// --admission-eval-isolation, which the flag refuses, and the controller did not start.
func TestChartRefusesAnEvalIsolationEnabledThatIsNotABool(t *testing.T) {
	for _, bad := range []interface{}{"no", "off", "true", "yes", float64(1), ""} {
		_, err := evalIsolation(t, map[string]interface{}{"enabled": bad})
		require.ErrorContains(t, err, "admissionWebhooks.evalIsolation.enabled must be true or false", "%v", bad)
	}
	for value, want := range map[bool]string{true: "true", false: "false"} {
		got, err := evalIsolation(t, map[string]interface{}{"enabled": value})
		require.NoError(t, err)
		require.Contains(t, got, `"--admission-eval-isolation=`+want+`"`)
	}
}

// Values the flags accept render as they are given, a number of bytes as a whole number.
func TestChartPassesValidEvalIsolationValues(t *testing.T) {
	for key, good := range map[string]map[interface{}]string{
		"timeout": {"10s": "10s", "1m30s": "1m30s", "1.5s": "1.5s", "500ms": "500ms", ".5s": ".5s", "1.s": "1.s",
			"+5s": "+5s", "10us": "10us", "10µs": "10µs", "10μs": "10μs", "1.5ns": "1.5ns", "2562047h": "2562047h"},
		"memory": {"512Mi": "512Mi", "1.5Gi": "1.5Gi", "1G": "1G", float64(1 << 28): "268435456", "268435456": "268435456",
			".5Ki": ".5Ki", "1e9": "1e9", "1e+9": "1e+9", "1E3": "1E3", "1.1k": "1.1k", "+5": "+5", "1Pi": "1Pi", "7Ei": "7Ei",
			"9223372036854775807": "9223372036854775807", "2000m": "2000m"},
		"applicationThreshold": {"0": "0", float64(0): "0", "16Ki": "16Ki", float64(65536): "65536"},
		"renderBudget":         {"0": "0", float64(0): "0", "1Mi": "1Mi", float64(1 << 20): "1048576"},
	} {
		flag := map[string]string{"timeout": "--admission-eval-timeout", "memory": "--admission-eval-memory",
			"applicationThreshold": "--admission-eval-application-threshold", "renderBudget": "--admission-render-budget"}[key]
		for value, want := range good {
			got, err := evalIsolation(t, map[string]interface{}{key: value})
			require.NoError(t, err, "%s: %v", key, value)
			require.Contains(t, got, `"`+flag+"="+want+`"`, "%s: %v", key, value)
		}
	}
}
