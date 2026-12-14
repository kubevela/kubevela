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
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"helm.sh/helm/v3/pkg/chart"
	"helm.sh/helm/v3/pkg/chart/loader"
	"helm.sh/helm/v3/pkg/chartutil"
	"helm.sh/helm/v3/pkg/engine"
	"sigs.k8s.io/yaml"
)

const clusterGatewayTemplate = "vela-core/templates/cluster-gateway/cluster-gateway.yaml"

var documentSeparator = regexp.MustCompile(`(?m)^---$`)

// The proxy config the chart rendered before clientGroupIdentityPenetration.
const clusterGatewayProxyConfigWithoutPenetration = `apiVersion: cluster.core.oam.dev/v1alpha1
kind: ClusterGatewayProxyConfiguration
spec:
  clientIdentityExchanger:
    rules:
      - name: super-user
        source:
          group: kubevela:ux
        type: PrivilegedIdentityExchanger
`

func renderClusterGatewayChart(t *testing.T, values map[string]interface{}, edit func(*chart.Chart)) map[string]string {
	t.Helper()
	c, err := loader.Load("../../../charts/vela-core")
	require.NoError(t, err)
	if edit != nil {
		edit(c)
	}
	vals, err := chartutil.ToRenderValues(c, values,
		chartutil.ReleaseOptions{Name: "kubevela", Namespace: "vela-system", IsInstall: true}, chartutil.DefaultCapabilities)
	require.NoError(t, err)
	out, err := engine.Render(c, vals)
	require.NoError(t, err)
	return out
}

func penetrationValues(value interface{}) map[string]interface{} {
	return map[string]interface{}{"multicluster": map[string]interface{}{
		"clusterGateway": map[string]interface{}{"clientGroupIdentityPenetration": value},
	}}
}

// clusterGatewayDocument returns the rendered cluster-gateway object of the given kind.
func clusterGatewayDocument(t *testing.T, out map[string]string, kind string) map[string]interface{} {
	t.Helper()
	for _, doc := range documentSeparator.Split(out[clusterGatewayTemplate], -1) {
		obj := map[string]interface{}{}
		require.NoError(t, yaml.Unmarshal([]byte(doc), &obj))
		if obj["kind"] == kind {
			return obj
		}
	}
	t.Fatalf("no %s in %s", kind, clusterGatewayTemplate)
	return nil
}

func clusterGatewayProxyConfig(t *testing.T, out map[string]string) string {
	t.Helper()
	data := clusterGatewayDocument(t, out, "ConfigMap")["data"].(map[string]interface{})
	return data["config.yaml"].(string)
}

func clusterGatewayConfigChecksum(t *testing.T, out map[string]string) string {
	t.Helper()
	deployment := clusterGatewayDocument(t, out, "Deployment")
	template := deployment["spec"].(map[string]interface{})["template"].(map[string]interface{})
	annotations := template["metadata"].(map[string]interface{})["annotations"].(map[string]interface{})
	checksum, ok := annotations["checksum/config"].(string)
	require.True(t, ok, "no checksum/config annotation on the cluster-gateway pod template")
	return checksum
}

type penetrationConfig struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Spec       struct {
		ClientIdentityExchanger struct {
			Rules []struct {
				Name   string `json:"name"`
				Type   string `json:"type"`
				Source struct {
					Group string `json:"group"`
				} `json:"source"`
			} `json:"rules"`
		} `json:"clientIdentityExchanger"`
		ClientIdentityPenetration *struct {
			Groups []string `json:"groups"`
		} `json:"clientIdentityPenetration"`
	} `json:"spec"`
}

func parsePenetrationConfig(t *testing.T, config string) penetrationConfig {
	t.Helper()
	var parsed penetrationConfig
	require.NoError(t, yaml.UnmarshalStrict([]byte(config), &parsed))
	return parsed
}

// By default cluster-gateway forwards the identity of kubevela:client users, and the
// kubevela:ux rule is kept.
func TestChartClusterGatewayPenetratesClientGroupByDefault(t *testing.T) {
	config := parsePenetrationConfig(t, clusterGatewayProxyConfig(t, renderClusterGatewayChart(t, nil, nil)))
	require.NotNil(t, config.Spec.ClientIdentityPenetration)
	require.Equal(t, []string{"kubevela:client"}, config.Spec.ClientIdentityPenetration.Groups)
	require.Len(t, config.Spec.ClientIdentityExchanger.Rules, 1)
	rule := config.Spec.ClientIdentityExchanger.Rules[0]
	require.Equal(t, "PrivilegedIdentityExchanger", rule.Type)
	require.Equal(t, "kubevela:ux", rule.Source.Group)
}

// Set to false, the proxy config is the one the chart rendered before.
func TestChartClusterGatewayPenetrationCanBeTurnedOff(t *testing.T) {
	for _, value := range []interface{}{false, "false"} {
		out := renderClusterGatewayChart(t, penetrationValues(value), nil)
		require.Equal(t, clusterGatewayProxyConfigWithoutPenetration, clusterGatewayProxyConfig(t, out), "value %v", value)
	}
}

// A release whose values predate the setting upgrades with --reuse-values and has no value:
// the identity is forwarded.
func TestChartClusterGatewayPenetratesWhenValuesPredateIt(t *testing.T) {
	out := renderClusterGatewayChart(t, nil, func(c *chart.Chart) {
		gateway := c.Values["multicluster"].(map[string]interface{})["clusterGateway"].(map[string]interface{})
		delete(gateway, "clientGroupIdentityPenetration")
	})
	config := parsePenetrationConfig(t, clusterGatewayProxyConfig(t, out))
	require.NotNil(t, config.Spec.ClientIdentityPenetration)
	require.Equal(t, []string{"kubevela:client"}, config.Spec.ClientIdentityPenetration.Groups)
}

// cluster-gateway reads the proxy config only at startup, so the Deployment changes with it.
func TestChartClusterGatewayRestartsWhenProxyConfigChanges(t *testing.T) {
	on := clusterGatewayConfigChecksum(t, renderClusterGatewayChart(t, nil, nil))
	off := clusterGatewayConfigChecksum(t, renderClusterGatewayChart(t, penetrationValues(false), nil))
	require.Len(t, on, 64)
	require.NotEqual(t, on, off)
}

// Only the proxy config and its checksum depend on the setting: the RBAC objects and the feature
// gate are the same either way.
func TestChartClusterGatewayPenetrationChangesOnlyTheProxyConfig(t *testing.T) {
	for _, auth := range []bool{false, true} {
		values := func(penetration interface{}) map[string]interface{} {
			v := penetrationValues(penetration)
			v["authentication"] = map[string]interface{}{"enabled": auth}
			return v
		}
		on := renderClusterGatewayChart(t, values(true), nil)
		off := renderClusterGatewayChart(t, values(false), nil)
		for name := range on {
			if name == clusterGatewayTemplate || strings.HasSuffix(name, "NOTES.txt") {
				continue
			}
			require.Equal(t, off[name], on[name], "%s with authentication.enabled=%v", name, auth)
		}
		gate := "--feature-gates=ClientIdentityPenetration=" + map[bool]string{false: "false", true: "true"}[auth]
		require.Contains(t, on[clusterGatewayTemplate], gate)
		require.Contains(t, off[clusterGatewayTemplate], gate)
		require.Equal(t, clusterGatewayDocument(t, off, "Service"), clusterGatewayDocument(t, on, "Service"))
	}
}

// The chart notes say when kubevela:client users keep the stored credential: only when the
// setting is off, authentication is off and multicluster is on.
func TestChartNotesWarnWhenClientGroupPenetrationIsOff(t *testing.T) {
	const note = "clientGroupIdentityPenetration is false"
	cases := []struct {
		penetration  interface{}
		auth         bool
		multicluster bool
		warn         bool
	}{
		{penetration: true, multicluster: true},
		{penetration: false, multicluster: true, warn: true},
		{penetration: "false", multicluster: true, warn: true},
		{penetration: false, auth: true, multicluster: true},
		{penetration: false},
	}
	for _, c := range cases {
		values := penetrationValues(c.penetration)
		values["multicluster"].(map[string]interface{})["enabled"] = c.multicluster
		values["authentication"] = map[string]interface{}{"enabled": c.auth}
		notes := renderClusterGatewayChart(t, values, nil)["vela-core/templates/NOTES.txt"]
		require.Equal(t, c.warn, strings.Contains(notes, note), "%+v", c)
	}
}

func renderClusterGatewayTag(t *testing.T, tag string, penetration interface{}) error {
	t.Helper()
	c, err := loader.Load("../../../charts/vela-core")
	require.NoError(t, err)
	gateway := map[string]interface{}{"image": map[string]interface{}{"tag": tag}}
	if penetration != nil {
		gateway["clientGroupIdentityPenetration"] = penetration
	}
	vals, err := chartutil.ToRenderValues(c, map[string]interface{}{"multicluster": map[string]interface{}{"clusterGateway": gateway}},
		chartutil.ReleaseOptions{Name: "kubevela", Namespace: "vela-system", IsUpgrade: true}, chartutil.DefaultCapabilities)
	require.NoError(t, err)
	_, err = engine.Render(c, vals)
	return err
}

// The chart needs cluster-gateway v1.10.0 or later for clientIdentityPenetration, so it refuses an older tag
// while the setting is on, for example after an upgrade with --reuse-values, which keeps the previous
// chart's tag.
func TestChartClusterGatewayRefusesAGatewayThatIgnoresPenetration(t *testing.T) {
	for _, tag := range []string{"v1.10.0-alpha.1@sha256:a5c092758b77aead90e05142e465796e4a65ec38d66b1a3cbc12f8593bb9063b",
		"v1.10.0-alpha.1", "v1.9.3", "1.9.0"} {
		err := renderClusterGatewayTag(t, tag, nil)
		require.ErrorContains(t, err, "clientGroupIdentityPenetration needs cluster-gateway v1.10.0 or later", "tag %s", tag)
		require.NoError(t, renderClusterGatewayTag(t, tag, false), "tag %s with the setting off", tag)
	}
	for _, tag := range []string{"v1.10.0@sha256:9431ea6028e5f3ff40e255fd88081c2bc19adba6be94593633c60f765e227ed2",
		"v1.10.0", "1.10.0", "v1.10.1", "v1.11.0-alpha.1", "latest", "my-mirror-build"} {
		require.NoError(t, renderClusterGatewayTag(t, tag, nil), "tag %s", tag)
	}
}
