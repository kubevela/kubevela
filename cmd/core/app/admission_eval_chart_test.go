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
		`"--admission-eval-timeout=8s"`,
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
	require.Contains(t, got, `"--admission-eval-timeout=8s"`)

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
		"            - \"--admission-eval-timeout=8s\"\n"+
		"            - \"--admission-eval-application-threshold=64Ki\"\n"+
		"            - \"--admission-render-budget=0\"\n")
}
