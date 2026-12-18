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
	rbacv1 "k8s.io/api/rbac/v1"
	"sigs.k8s.io/yaml"
)

// VelaUX's cloud shell sends the group template-reader, and the CLI reads templates as that user.
// Templates are ConfigTemplates now, not ConfigMaps, so the Role the chart binds to the group must
// let it read them in the release namespace, or `vela config-template list` is forbidden there.
func TestChartTemplateReaderMayReadConfigTemplates(t *testing.T) {
	chart, err := loader.Load("../../../charts/vela-core")
	require.NoError(t, err)
	vals, err := chartutil.ToRenderValues(chart, map[string]interface{}{},
		chartutil.ReleaseOptions{Name: "kubevela", Namespace: "vela-system", IsInstall: true}, chartutil.DefaultCapabilities)
	require.NoError(t, err)
	out, err := engine.Render(chart, vals)
	require.NoError(t, err)

	var role *rbacv1.Role
	for _, doc := range strings.Split(out["vela-core/templates/kubevela-controller.yaml"], "\n---") {
		r := &rbacv1.Role{}
		require.NoError(t, yaml.Unmarshal([]byte(doc), r))
		if r.Kind == "Role" && strings.HasSuffix(r.Name, ":template-reader-role") {
			role = r
		}
	}
	require.NotNil(t, role, "the chart no longer renders the template-reader Role")
	require.Equal(t, "vela-system", role.Namespace)

	// configmaps stay readable for the legacy config-template-* ConfigMaps that
	// ListTemplates and LoadTemplate still fall back to.
	for _, want := range []struct{ group, resource string }{
		{"config.oam.dev", "configtemplates"},
		{"", "configmaps"},
	} {
		granted := map[string]bool{}
		for _, rule := range role.Rules {
			for _, group := range rule.APIGroups {
				for _, res := range rule.Resources {
					if group == want.group && res == want.resource {
						for _, verb := range rule.Verbs {
							granted[verb] = true
						}
					}
				}
			}
		}
		for _, verb := range []string{"get", "list", "watch"} {
			require.True(t, granted[verb], "template-reader-role does not grant %s on %s", verb, want.resource)
		}
	}
}
