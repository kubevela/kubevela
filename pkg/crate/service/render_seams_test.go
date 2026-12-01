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

package service

import (
	"context"
	"errors"
	"testing"

	"github.com/kubevela/pkg/util/singleton"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/crate"
	"github.com/oam-dev/kubevela/pkg/crate/service/api"
	"github.com/oam-dev/kubevela/pkg/oam"
)

func TestRegisterInstallsTheDefaultRenderer(t *testing.T) {
	previous := api.DefaultRenderer()
	t.Cleanup(func() { api.SetDefaultRenderer(previous) })

	Register(nil)
	r, ok := api.DefaultRenderer().(*rendererImpl)
	require.True(t, ok, "the vela/crate provider must find this package's renderer")
	assert.Nil(t, r.fetchFn, "production builds the fetcher per call; nothing is captured at registration")
	assert.Nil(t, r.installedFn)

	Register(func(context.Context, string) ([]crate.Installed, error) { return nil, nil })
	assert.NotNil(t, api.DefaultRenderer().(*rendererImpl).installedFn)
}

// A rendered crate keeps the definitions Applications use that its version
// no longer installs, as the cluster holds them, and fails when the cluster
// cannot be read.
func TestRenderCrateKeepsWhatApplicationsUse(t *testing.T) {
	held := map[string]interface{}{"apiVersion": "core.oam.dev/v1beta1", "kind": "ComponentDefinition",
		"metadata": map[string]interface{}{"name": "s3-v0-bucket", "namespace": "vela-system"}, "spec": map[string]interface{}{}}
	var asked string
	r := &rendererImpl{clusterFn: hubCluster, fetchFn: func(context.Context, string, string, string) (*crate.Crate, error) { return fixtureCrate(), nil },
		installedFn: func(_ context.Context, crateName string) ([]crate.Installed, error) {
			asked = crateName
			return []crate.Installed{{Line: "v0", Member: "bucket", Object: held, Used: true}}, nil
		}}
	res, err := r.RenderCrate(context.Background(), api.CrateRequest{Crate: "s3", Version: "1.0.0"})
	require.NoError(t, err)
	assert.Equal(t, "s3", asked)
	var kept map[string]interface{}
	for _, c := range components(t, res.Application) {
		if c["name"] == "s3-v0-defs" {
			kept = c["properties"].(map[string]interface{})["objects"].([]interface{})[0].(map[string]interface{})
		}
	}
	require.NotNil(t, kept, "the line the crate dropped stays while it is used")
	meta := kept["metadata"].(map[string]interface{})
	assert.Equal(t, "s3-v0-bucket", meta["name"])
	assert.Equal(t, "true", meta["labels"].(map[string]interface{})[oam.LabelDefinitionDeprecated])
	assert.Equal(t, "crate:s3@1.0.0", meta["annotations"].(map[string]interface{})[oam.AnnotationDefinitionDeprecatedBy])

	boom := errors.New("apiserver down")
	r.installedFn = func(context.Context, string) ([]crate.Installed, error) { return nil, boom }
	_, err = r.RenderCrate(context.Background(), api.CrateRequest{Crate: "s3", Version: "1.0.0"})
	assert.ErrorIs(t, err, boom)
}

func TestRenderCrateThroughTheFetchSeam(t *testing.T) {
	var asked []string
	r := &rendererImpl{clusterFn: hubCluster, fetchFn: func(_ context.Context, registry, crateName, version string) (*crate.Crate, error) {
		asked = []string{registry, crateName, version}
		return fixtureCrate(), nil
	}}

	res, err := r.RenderCrate(context.Background(), api.CrateRequest{Registry: "ecr", Crate: "s3", Version: "1.0.0", Namespace: "tenant-a"})
	require.NoError(t, err)
	assert.Equal(t, []string{"ecr", "s3", "1.0.0"}, asked, "the request is passed to the fetcher as given")
	meta := res.Application["metadata"].(map[string]interface{})
	assert.Equal(t, "crate-s3", meta["name"])
	assert.Equal(t, types.DefaultKubeVelaNS, meta["namespace"], "the owned Application stays in the system namespace")

	// The definitions install where the request said.
	comps := components(t, res.Application)
	defs := comps[len(comps)-1]["properties"].(map[string]interface{})["objects"].([]interface{})
	defMeta := defs[0].(map[string]interface{})["metadata"].(map[string]interface{})
	assert.Equal(t, "tenant-a", defMeta["namespace"])
}

func TestRenderCrateReportsFetchAndRenderFailures(t *testing.T) {
	boom := errors.New("registry unreachable")
	failing := &rendererImpl{clusterFn: hubCluster, fetchFn: func(context.Context, string, string, string) (*crate.Crate, error) { return nil, boom }}
	_, err := failing.RenderCrate(context.Background(), api.CrateRequest{Crate: "s3"})
	assert.ErrorIs(t, err, boom)

	unrenderable := &rendererImpl{clusterFn: hubCluster, fetchFn: func(context.Context, string, string, string) (*crate.Crate, error) {
		return &crate.Crate{Name: "Not_A_DNS_Label"}, nil
	}}
	_, err = unrenderable.RenderCrate(context.Background(), api.CrateRequest{Crate: "s3"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), `invalid crate name "Not_A_DNS_Label"`)
}

// TestRenderCrateWithoutSeamReadsTheClusterRegistry runs the production fetch
// path against a fake API server with no crate registry ConfigMap: the
// Kubernetes client comes from the process-wide singleton at call time.
func TestRenderCrateWithoutSeamReadsTheClusterRegistry(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(scheme))
	singleton.KubeClient.Set(fake.NewClientBuilder().WithScheme(scheme).Build())

	_, err := NewRenderer().RenderCrate(context.Background(), api.CrateRequest{Registry: "ecr-crates", Crate: "s3"})
	require.Error(t, err, "no registry is configured in this cluster")
	assert.Contains(t, err.Error(), "ecr-crates")
}

func TestRenderApplicationRejectsAnUnnamedOrMisnamedCrate(t *testing.T) {
	_, err := RenderApplication(nil, "", nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "crate has no name")

	_, err = RenderApplication(&crate.Crate{}, "", nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "crate has no name")

	_, err = RenderApplication(&crate.Crate{Name: "S3.Crate"}, "", nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), `invalid crate name "S3.Crate"`)
}

func TestRenderApplicationSkipsALineWithOnlyAuxiliaryObjects(t *testing.T) {
	parsed := &crate.Crate{Name: "s3", Lines: map[string]crate.Line{
		"v1": {APIVersion: "v1", Enabled: true, Auxiliary: []map[string]interface{}{auxObject("Composition", "xbuckets-v1")}},
	}}
	app, err := RenderApplication(parsed, "", nil)
	require.NoError(t, err)
	assert.Equal(t, []string{"s3-v1-aux"}, names(components(t, app)), "no definitions means no definitions tier")
}

func TestToObjectsAddsMetadataWhenMissing(t *testing.T) {
	out := toObjects([]map[string]interface{}{
		{"apiVersion": "v1", "kind": "ConfigMap"},
		{"apiVersion": "v1", "kind": "ConfigMap", "metadata": map[string]interface{}{"name": "own", "namespace": "elsewhere"}},
	}, "tenant-a")
	require.Len(t, out, 2)
	first := out[0].(map[string]interface{})["metadata"].(map[string]interface{})
	assert.Equal(t, "tenant-a", first["namespace"], "an object without metadata gets the definition namespace")
	second := out[1].(map[string]interface{})["metadata"].(map[string]interface{})
	assert.Equal(t, "elsewhere", second["namespace"], "an object naming its own namespace keeps it")
}

func TestStampIdentityBuildsTheMetadataItNeeds(t *testing.T) {
	// A definition as bare as the parser could ever hand over: no metadata,
	// no labels, no annotations, no spec.
	out, err := stampIdentity(map[string]interface{}{"kind": "TraitDefinition"}, "s3", "v1", "tenant-a")
	require.NoError(t, err)

	meta := out["metadata"].(map[string]interface{})
	assert.Equal(t, "s3-v1-", meta["name"], "an empty short name still derives deterministically")
	assert.Equal(t, "tenant-a", meta["namespace"])
	labels := meta["labels"].(map[string]interface{})
	assert.Equal(t, "s3", labels[types.LabelDefinitionCrate])
	assert.Equal(t, "v1", labels[types.LabelDefinitionCrateAPIVersion])
	assert.Equal(t, "s3", labels[oam.LabelAddonName])
	annos := meta["annotations"].(map[string]interface{})
	assert.Equal(t, "s3-v1-", annos[types.AnnoDefinitionCrateFullName])
	spec := out["spec"].(map[string]interface{})
	assert.Equal(t, "s3", spec["crate"])
	assert.Equal(t, "v1", spec["apiVersion"])
}

func TestDeepCopyCoversNestedSlices(t *testing.T) {
	in := map[string]interface{}{
		"list":   []interface{}{map[string]interface{}{"k": "v"}, "plain"},
		"maps":   []map[string]interface{}{{"a": "b"}},
		"scalar": 1,
	}
	out := deepCopyMap(in)

	// Mutate the original through every nesting; the copy must not notice.
	in["list"].([]interface{})[0].(map[string]interface{})["k"] = "changed"
	in["list"].([]interface{})[1] = "changed"
	in["maps"].([]map[string]interface{})[0]["a"] = "changed"

	list := out["list"].([]interface{})
	assert.Equal(t, "v", list[0].(map[string]interface{})["k"])
	assert.Equal(t, "plain", list[1])
	maps := out["maps"].([]interface{})
	assert.Equal(t, "b", maps[0].(map[string]interface{})["a"], "a slice of maps is widened to []interface{} as it is copied")
	assert.Equal(t, 1, out["scalar"])
}

// hubCluster stands in for the hub, so a test reads no real cluster.
func hubCluster() (crate.Cluster, error) {
	return crate.Cluster{VelaVersion: "v1.12.0", KubernetesVersion: crate.Version{Major: 1, Minor: 31, GitVersion: "v1.31.0"}}, nil
}

// A request that skips auxiliary renders only the definition tiers.
func TestRenderCrateSkipsAuxiliary(t *testing.T) {
	r := &rendererImpl{clusterFn: hubCluster, fetchFn: func(context.Context, string, string, string) (*crate.Crate, error) { return fixtureCrate(), nil }}
	res, err := r.RenderCrate(context.Background(), api.CrateRequest{Crate: "s3", Version: "1.0.0", SkipAuxiliary: true})
	require.NoError(t, err)
	var names []string
	for _, c := range components(t, res.Application) {
		names = append(names, c["name"].(string))
	}
	assert.Equal(t, []string{"s3-v1-defs"}, names)
}
