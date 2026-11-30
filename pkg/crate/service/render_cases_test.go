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
	"net/http"
	"testing"
	"testing/fstest"

	"github.com/kubevela/pkg/util/singleton"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/version"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/oam-dev/kubevela/pkg/crate"
	"github.com/oam-dev/kubevela/pkg/crate/service/api"
	"github.com/oam-dev/kubevela/pkg/oam"
)

func cdFetch(c *crate.Crate) func(context.Context, string, string, string) (*crate.Crate, error) {
	return func(context.Context, string, string, string) (*crate.Crate, error) { return c, nil }
}

// cdRequirementsCrate is a one-line crate whose _crate.cue carries system.
func cdRequirementsCrate(t *testing.T, system string) *crate.Crate {
	t.Helper()
	c, err := crate.ParseCrate(fstest.MapFS{
		"_crate.cue":                 {Data: []byte("crate: \"kit\"\nversion: \"1.0.0\"\n" + system)},
		"v1/_version.cue":            {Data: []byte("apiVersion: \"v1\"\n")},
		"v1/definitions/widget.yaml": {Data: []byte("apiVersion: core.oam.dev/v1beta1\nkind: ComponentDefinition\nmetadata:\n  name: widget\n")},
	})
	require.NoError(t, err)
	return c
}

func TestRenderCrateReportsAClusterReadFailure(t *testing.T) {
	boom := errors.New("hub unreachable")
	r := &rendererImpl{fetchFn: cdFetch(fixtureCrate()), clusterFn: func() (crate.Cluster, error) { return crate.Cluster{}, boom }}
	_, err := r.RenderCrate(context.Background(), api.CrateRequest{Crate: "s3"})
	assert.ErrorIs(t, err, boom)
}

// A deprecated line installs although the selection leaves it out, its
// definitions marked deprecated.
func TestRenderCrateKeepsADeprecatedLine(t *testing.T) {
	r := &rendererImpl{fetchFn: cdFetch(fixtureCrate()), clusterFn: hubCluster}
	res, err := r.RenderCrate(context.Background(), api.CrateRequest{Crate: "s3",
		Lines: map[string]bool{"v1": false}, Deprecated: map[string]string{"v1": "storage@2.0.0"}})
	require.NoError(t, err)
	var defs map[string]interface{}
	for _, c := range components(t, res.Application) {
		if c["name"] == "s3-v1-defs" {
			defs = c
		}
	}
	require.NotNil(t, defs, "the deprecated line installs")
	def := defs["properties"].(map[string]interface{})["objects"].([]interface{})[0].(map[string]interface{})
	meta := def["metadata"].(map[string]interface{})
	assert.Equal(t, "true", meta["labels"].(map[string]interface{})[oam.LabelDefinitionDeprecated])
	assert.Equal(t, "storage@2.0.0", meta["annotations"].(map[string]interface{})[oam.AnnotationAddonDeprecatedBy])
}

func TestRenderCrateReportsADecideFailure(t *testing.T) {
	r := &rendererImpl{fetchFn: cdFetch(fixtureCrate()), clusterFn: hubCluster}
	_, err := r.RenderCrate(context.Background(), api.CrateRequest{Crate: "s3", Parameters: map[string]any{"size": 1}})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "the crate declares none")
}

// Without seams the renderer reads the hub's version from the kubeconfig
// singleton and checks requirements against the client singleton's kinds.
func TestRenderCrateWithoutSeamsReadsTheHub(t *testing.T) {
	singleton.KubeConfig.Set(cdVersionServer(t, version.Info{Major: "1", Minor: "31", GitVersion: "v1.31.0"}, http.StatusOK))
	scheme := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(scheme))
	mapper := meta.NewDefaultRESTMapper([]schema.GroupVersion{corev1.SchemeGroupVersion})
	mapper.Add(corev1.SchemeGroupVersion.WithKind("ConfigMap"), meta.RESTScopeNamespace)
	singleton.KubeClient.Set(fake.NewClientBuilder().WithScheme(scheme).WithRESTMapper(mapper).Build())

	served := &rendererImpl{fetchFn: cdFetch(cdRequirementsCrate(t, "system: {kubernetes: \">=1.30.0\", apis: [{group: \"\", kind: \"ConfigMap\"}]}\n"))}
	res, err := served.RenderCrate(context.Background(), api.CrateRequest{Crate: "kit"})
	require.NoError(t, err)
	assert.Equal(t, "crate-kit", res.Application["metadata"].(map[string]interface{})["name"])

	unmet := &rendererImpl{fetchFn: cdFetch(cdRequirementsCrate(t, "system: {kubernetes: \">=1.32.0\", apis: [{group: \"x.io\", kind: \"Thing\"}]}\n"))}
	_, err = unmet.RenderCrate(context.Background(), api.CrateRequest{Crate: "kit"})
	require.ErrorIs(t, err, crate.ErrRequirementNotMet)
	assert.Contains(t, err.Error(), "needs Kubernetes >=1.32.0; the cluster is v1.31.0")
	assert.Contains(t, err.Error(), "needs the API Thing.x.io, which the cluster does not serve")
}

func TestRenderApplicationRefusesAnUndecidedCrate(t *testing.T) {
	parsed, err := crate.ParseCrate(fstest.MapFS{
		"_crate.cue":                 {Data: []byte("crate: \"kit\"\nversion: \"1.0.0\"\nenabled: context.namespace != \"\"\n")},
		"v1/_version.cue":            {Data: []byte("apiVersion: \"v1\"\n")},
		"v1/definitions/widget.yaml": {Data: []byte("apiVersion: core.oam.dev/v1beta1\nkind: ComponentDefinition\nmetadata:\n  name: widget\n")},
	})
	require.NoError(t, err)
	_, err = RenderApplication(parsed, "", nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "render crate kit: it has enabled conditions; run crate.Decide before rendering it")
}
