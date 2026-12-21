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

package core_oam_dev

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"helm.sh/helm/v3/pkg/chart/loader"
	"helm.sh/helm/v3/pkg/chartutil"
	"helm.sh/helm/v3/pkg/engine"
)

func renderBuiltinDefinitionsTemplates(t *testing.T, values map[string]interface{}) map[string]string {
	t.Helper()
	chart, err := loader.Load("../../../charts/vela-core")
	require.NoError(t, err)
	vals, err := chartutil.ToRenderValues(chart, values, chartutil.ReleaseOptions{Name: "kubevela", Namespace: "vela-system", IsInstall: true}, chartutil.DefaultCapabilities)
	require.NoError(t, err)
	out, err := engine.Render(chart, vals)
	require.NoError(t, err)
	rendered := make(map[string]string)
	for name, doc := range out {
		if strings.Contains(name, "templates/builtin-definitions/") && strings.TrimSpace(doc) != "" {
			rendered[name] = doc
		}
	}
	return rendered
}

func TestBuiltinDefinitionsChartToggle(t *testing.T) {
	t.Run("enabled by default", func(t *testing.T) {
		rendered := renderBuiltinDefinitionsTemplates(t, map[string]interface{}{})
		require.NotEmpty(t, rendered["vela-core/templates/builtin-definitions/configmaps.yaml"])
		require.NotEmpty(t, rendered["vela-core/templates/builtin-definitions/jobs.yaml"])
	})

	t.Run("enabled when builtinDefinitions.enabled is unset on reuse-values", func(t *testing.T) {
		rendered := renderBuiltinDefinitionsTemplates(t, map[string]interface{}{
			"builtinDefinitions": map[string]interface{}{
				"job": map[string]interface{}{"applyRetries": 3},
			},
		})
		require.NotEmpty(t, rendered["vela-core/templates/builtin-definitions/configmaps.yaml"])
		require.NotEmpty(t, rendered["vela-core/templates/builtin-definitions/jobs.yaml"])
	})

	t.Run("omitted when builtinDefinitions.enabled is false", func(t *testing.T) {
		rendered := renderBuiltinDefinitionsTemplates(t, map[string]interface{}{
			"builtinDefinitions": map[string]interface{}{
				"enabled": false,
			},
		})
		require.Empty(t, rendered)
	})
}
