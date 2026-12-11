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

	"github.com/spf13/pflag"
	"github.com/stretchr/testify/require"
	"helm.sh/helm/v3/pkg/chart/loader"
	"helm.sh/helm/v3/pkg/chartutil"
	"helm.sh/helm/v3/pkg/engine"

	"github.com/oam-dev/kubevela/cmd/core/app/config"
	"github.com/oam-dev/kubevela/pkg/sources"
)

// The shared source cache's byte budget is a chart value, passed to
// the controller as --source-cache-max-bytes.
func TestChartPassesTheSourceCacheByteBudget(t *testing.T) {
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
	require.Contains(t, render(nil), `"--source-cache-max-bytes=67108864"`)
	require.Contains(t, render(map[string]interface{}{"sourceCache": map[string]interface{}{"maxBytes": 1048576}}),
		`"--source-cache-max-bytes=1048576"`)
}

func TestSourceCacheMaxBytesFlag(t *testing.T) {
	c := config.NewApplicationConfig()
	require.Equal(t, sources.DefaultSourceCacheMaxBytes, c.SourceCacheMaxBytes)
	fs := pflag.NewFlagSet("test", pflag.ContinueOnError)
	c.AddFlags(fs)
	require.NoError(t, fs.Parse([]string{"--source-cache-max-bytes=2048"}))
	require.Equal(t, int64(2048), c.SourceCacheMaxBytes)
	require.True(t, strings.Contains(fs.Lookup("source-cache-max-bytes").Usage, "in-memory cache"))
}

// A release whose values predate sourceCache upgrades with --reuse-values and passes 0, which
// the controller reads as the built-in default.
func TestChartSourceCacheDefaultsWhenValuesPredateIt(t *testing.T) {
	out, err := renderControllerWithout(t, nil, "sourceCache")
	require.NoError(t, err)
	require.Contains(t, out["vela-core/templates/kubevela-controller.yaml"], `"--source-cache-max-bytes=0"`)
}
