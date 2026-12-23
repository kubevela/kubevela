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
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"helm.sh/helm/v3/pkg/chart/loader"
	"helm.sh/helm/v3/pkg/chartutil"
	"helm.sh/helm/v3/pkg/engine"
	appsv1 "k8s.io/api/apps/v1"
	"sigs.k8s.io/yaml"
)

// renderSharding renders the chart's controller manifests with values, as an install named kubevela in vela-system.
func renderSharding(t *testing.T, values map[string]interface{}) (string, error) {
	t.Helper()
	chart, err := loader.Load("../../../charts/vela-core")
	require.NoError(t, err)
	vals, err := chartutil.ToRenderValues(chart, values,
		chartutil.ReleaseOptions{Name: "kubevela", Namespace: "vela-system", IsInstall: true}, chartutil.DefaultCapabilities)
	require.NoError(t, err)
	out, err := engine.Render(chart, vals)
	if err != nil {
		return "", err
	}
	return out["vela-core/templates/kubevela-controller.yaml"], nil
}

// controllerDeployments are the Deployments in a render, by name.
func controllerDeployments(t *testing.T, manifest string) map[string]*appsv1.Deployment {
	t.Helper()
	got := map[string]*appsv1.Deployment{}
	for _, doc := range strings.Split(manifest, "\n---") {
		if !strings.Contains(doc, "kind: Deployment") {
			continue
		}
		d := &appsv1.Deployment{}
		require.NoError(t, yaml.Unmarshal([]byte(doc), d))
		if d.Kind == "Deployment" {
			got[d.Name] = d
		}
	}
	return got
}

func shardingValues(extra map[string]interface{}) map[string]interface{} {
	s := map[string]interface{}{"enabled": true}
	for k, v := range extra {
		s[k] = v
	}
	return map[string]interface{}{"sharding": s}
}

var threeShards = []interface{}{"shard-0", "shard-1", "shard-2"}

// The Deployments a render makes are compared with testdata/sharding/<name>.yaml; UPDATE_GOLDEN=1 writes them.
func TestChartShardingGolden(t *testing.T) {
	for name, values := range map[string]map[string]interface{}{
		"none":         nil,
		"master-only":  shardingValues(nil),
		"three-shards": shardingValues(map[string]interface{}{"shards": threeShards}),
	} {
		t.Run(name, func(t *testing.T) {
			out, err := renderSharding(t, values)
			require.NoError(t, err)
			var docs []string
			for _, doc := range strings.Split(out, "\n---") {
				if strings.Contains(doc, "\nkind: Deployment\n") {
					docs = append(docs, strings.TrimSpace(doc))
				}
			}
			got := strings.Join(docs, "\n---\n") + "\n"
			path := filepath.Join("testdata", "sharding", name+".yaml")
			if os.Getenv("UPDATE_GOLDEN") == "1" {
				require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
				require.NoError(t, os.WriteFile(path, []byte(got), 0o600))
			}
			want, err := os.ReadFile(path)
			require.NoError(t, err)
			require.Equal(t, string(want), got)
		})
	}
}

// Each shard runs the master's template under the vela-core-shard-manager addon's names, so a move from the addon
// keeps every Application's scheduled shard.
func TestChartRendersAShardDeploymentPerName(t *testing.T) {
	out, err := renderSharding(t, shardingValues(map[string]interface{}{"shards": threeShards}))
	require.NoError(t, err)
	ds := controllerDeployments(t, out)
	require.Len(t, ds, 4)
	master := ds["kubevela-vela-core"]
	require.NotNil(t, master)
	require.Contains(t, master.Spec.Template.Spec.Containers[0].Args, "--schedulable-shards=shard-0,shard-1,shard-2")
	for _, s := range threeShards {
		d := ds["kubevela-vela-core-"+s.(string)]
		require.NotNil(t, d, s)
		labels := map[string]string{
			"app.kubernetes.io/name":           "vela-core",
			"app.kubernetes.io/instance":       "kubevela-slave",
			"controller.core.oam.dev/shard-id": s.(string),
		}
		require.Equal(t, labels, d.Spec.Selector.MatchLabels)
		require.Equal(t, labels, d.Spec.Template.Labels)
		c := d.Spec.Template.Spec.Containers[0]
		require.Equal(t, "kubevela", c.Name)
		require.Contains(t, c.Args, "--enable-sharding")
		require.Contains(t, c.Args, "--shard-id="+s.(string))
		require.Equal(t, master.Spec.Template.Spec.Containers[0].Image, c.Image)
		require.Equal(t, master.Spec.Template.Spec.ServiceAccountName, d.Spec.Template.Spec.ServiceAccountName)
		require.Equal(t, int32(1), *d.Spec.Replicas)
		require.Equal(t, master.Spec.Template.Spec.Containers[0].Resources, c.Resources)
	}
}

// The webhook Service selects the master alone: a shard serves no webhook, and mounts no certificate to serve it with.
// It keeps the cluster gateway's, as it dispatches to clusters as the master does.
func TestChartShardsServeNoWebhook(t *testing.T) {
	out, err := renderSharding(t, shardingValues(map[string]interface{}{"shards": []interface{}{"shard-0"}}))
	require.NoError(t, err)
	d := controllerDeployments(t, out)["kubevela-vela-core-shard-0"]
	require.NotNil(t, d)
	c := d.Spec.Template.Spec.Containers[0]
	for _, a := range c.Args {
		require.False(t, strings.HasPrefix(a, "--use-webhook") || strings.HasPrefix(a, "--webhook-"), a)
	}
	for _, p := range c.Ports {
		require.NotEqual(t, "webhook-server", p.Name)
	}
	for _, v := range d.Spec.Template.Spec.Volumes {
		require.NotEqual(t, "tls-cert-vol", v.Name)
	}
	require.NotNil(t, c.ReadinessProbe)
	require.NotEqual(t, "kubevela", d.Spec.Template.Labels["app.kubernetes.io/instance"])
}

func TestChartShardReplicasAndResources(t *testing.T) {
	res := map[string]interface{}{"limits": map[string]interface{}{"cpu": "2", "memory": "2Gi"}, "requests": map[string]interface{}{"cpu": "1", "memory": "1Gi"}}
	out, err := renderSharding(t, shardingValues(map[string]interface{}{"shards": []interface{}{"a"}, "shardReplicas": 2, "shardResources": res}))
	require.NoError(t, err)
	ds := controllerDeployments(t, out)
	d := ds["kubevela-vela-core-a"]
	require.Equal(t, int32(2), *d.Spec.Replicas)
	require.Equal(t, "2Gi", d.Spec.Template.Spec.Containers[0].Resources.Limits.Memory().String())
	require.NotEqual(t, "2Gi", ds["kubevela-vela-core"].Spec.Template.Spec.Containers[0].Resources.Limits.Memory().String())
}

func TestChartSchedulableShardsSetWins(t *testing.T) {
	out, err := renderSharding(t, shardingValues(map[string]interface{}{"shards": threeShards, "schedulableShards": "shard-0"}))
	require.NoError(t, err)
	require.Contains(t, controllerDeployments(t, out)["kubevela-vela-core"].Spec.Template.Spec.Containers[0].Args, "--schedulable-shards=shard-0")
}

func TestChartRefusesShardsItCantRun(t *testing.T) {
	for name, c := range map[string]struct {
		values map[string]interface{}
		err    string
	}{
		"without sharding": {map[string]interface{}{"sharding": map[string]interface{}{"shards": []interface{}{"shard-0"}}},
			"sharding.shards needs sharding.enabled: the shards take only the Applications the master schedules to them"},
		"named master": {shardingValues(map[string]interface{}{"shards": []interface{}{"master"}}),
			"sharding.shards: master is the scheduling controller's own shard id; name the shards otherwise"},
		"twice": {shardingValues(map[string]interface{}{"shards": []interface{}{"a", "a"}}),
			"sharding.shards lists a twice"},
		"not a name": {shardingValues(map[string]interface{}{"shards": []interface{}{"Shard_0"}}),
			"sharding.shards: Shard_0 is not a lower-case DNS label"},
		"twice, as a number and a string": {shardingValues(map[string]interface{}{"shards": []interface{}{int64(1), "1"}}),
			"sharding.shards lists 1 twice"},
		"too long": {shardingValues(map[string]interface{}{"shards": []interface{}{strings.Repeat("a", 45)}}),
			"sharding.shards: kubevela-vela-core-" + strings.Repeat("a", 45) + " is longer than a Deployment name may be (63)"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := renderSharding(t, c.values)
			require.ErrorContains(t, err, c.err)
		})
	}
}

// A name YAML reads as a number or a boolean stays a string in the labels, whether --set or --set-string gave it, and
// one that fills a Deployment name is accepted.
func TestChartShardNamesStayStrings(t *testing.T) {
	longest := strings.Repeat("a", 44)
	out, err := renderSharding(t, shardingValues(map[string]interface{}{"shards": []interface{}{"123", int64(0), "true", false, longest}}))
	require.NoError(t, err)
	ds := controllerDeployments(t, out)
	require.Len(t, ds, 6)
	for _, s := range []string{"123", "0", "true", "false", longest} {
		d := ds["kubevela-vela-core-"+s]
		require.NotNil(t, d, s)
		for _, labels := range []map[string]string{d.Labels, d.Spec.Selector.MatchLabels, d.Spec.Template.Labels} {
			require.Equal(t, s, labels["controller.core.oam.dev/shard-id"])
		}
		require.Contains(t, d.Spec.Template.Spec.Containers[0].Args, "--shard-id="+s)
	}
	require.Contains(t, ds["kubevela-vela-core"].Spec.Template.Spec.Containers[0].Args, "--schedulable-shards=123,0,true,false,"+longest)
	// Reading a Deployment turns a number into a string, which the API server doesn't, so the raw values are checked.
	var ids int
	for _, line := range strings.Split(out, "\n") {
		if id, ok := strings.CutPrefix(strings.TrimSpace(line), "controller.core.oam.dev/shard-id: "); ok && id != "master" {
			var v interface{}
			require.NoError(t, yaml.Unmarshal([]byte(id), &v))
			require.IsType(t, "", v, line)
			ids++
		}
	}
	require.Equal(t, 5*4, ids)
}

// hack/e2e/modify_charts.sh adds the e2e binary's arguments under the controller's args.
func TestE2EScriptPatchesTheController(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.CopyFS(filepath.Join(dir, "charts", "vela-core"), os.DirFS("../../../charts/vela-core")))
	script, err := filepath.Abs("../../../hack/e2e/modify_charts.sh")
	require.NoError(t, err)
	cmd := exec.Command("sh", script)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	chart, err := loader.Load(filepath.Join(dir, "charts", "vela-core"))
	require.NoError(t, err)
	vals, err := chartutil.ToRenderValues(chart, nil,
		chartutil.ReleaseOptions{Name: "kubevela", Namespace: "vela-system", IsInstall: true}, chartutil.DefaultCapabilities)
	require.NoError(t, err)
	rendered, err := engine.Render(chart, vals)
	require.NoError(t, err)
	args := controllerDeployments(t, rendered["vela-core/templates/kubevela-controller.yaml"])["kubevela-vela-core"].Spec.Template.Spec.Containers[0].Args
	require.Contains(t, args, "__DEVEL__E2E")
	require.Contains(t, args, "-test.run=E2EMain")
}

// A release whose values predate sharding.shards upgrades with --reuse-values and runs the master alone.
func TestChartShardingWhenValuesPredateShards(t *testing.T) {
	out, err := renderControllerWithout(t, map[string]interface{}{"sharding": map[string]interface{}{"enabled": true}}, "sharding.shards", "sharding.shardReplicas", "sharding.shardResources")
	require.NoError(t, err)
	ds := controllerDeployments(t, out["vela-core/templates/kubevela-controller.yaml"])
	require.Len(t, ds, 1)
	require.Contains(t, ds["kubevela-vela-core"].Spec.Template.Spec.Containers[0].Args, "--schedulable-shards=")
}
