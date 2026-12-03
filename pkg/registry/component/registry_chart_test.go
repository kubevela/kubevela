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

package component

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"helm.sh/helm/v3/pkg/chart/loader"
	"helm.sh/helm/v3/pkg/chartutil"
	"helm.sh/helm/v3/pkg/engine"
	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/yaml"

	velatypes "github.com/oam-dev/kubevela/apis/types"
)

// fakeClusterProvider serves the chart's lookup calls from an in-memory cluster.
type fakeClusterProvider struct {
	client dynamic.Interface
}

func (p fakeClusterProvider) GetClientFor(apiVersion, kind string) (dynamic.NamespaceableResourceInterface, bool, error) {
	gv, err := schema.ParseGroupVersion(apiVersion)
	if err != nil {
		return nil, false, err
	}
	return p.client.Resource(gv.WithResource(strings.ToLower(kind) + "s")), kind == "ConfigMap", nil
}

// renderAddonRegistry renders the chart's addon registry ConfigMap against a cluster holding objs.
func renderAddonRegistry(t *testing.T, objs ...runtime.Object) *v1.ConfigMap {
	t.Helper()
	chart, err := loader.Load("../../../charts/vela-core")
	require.NoError(t, err)
	vals, err := chartutil.ToRenderValues(chart, map[string]interface{}{},
		chartutil.ReleaseOptions{Name: "kubevela", Namespace: velatypes.DefaultKubeVelaNS, IsUpgrade: true}, chartutil.DefaultCapabilities)
	require.NoError(t, err)
	scheme := runtime.NewScheme()
	require.NoError(t, v1.AddToScheme(scheme))
	out, err := engine.RenderWithClientProvider(chart, vals, fakeClusterProvider{client: dynamicfake.NewSimpleDynamicClient(scheme, objs...)})
	require.NoError(t, err)
	cm := &v1.ConfigMap{}
	require.NoError(t, yaml.Unmarshal([]byte(out["vela-core/templates/addon_registry.yaml"]), cm))
	require.Equal(t, registryConfigMapName, cm.Name)
	return cm
}

func liveAddonRegistry(data map[string]string) *v1.ConfigMap {
	return &v1.ConfigMap{
		TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "ConfigMap"},
		ObjectMeta: metav1.ObjectMeta{Name: registryConfigMapName, Namespace: velatypes.DefaultKubeVelaNS},
		Data:       data,
	}
}

// A fresh install gets the KubeVela registry, in the format the store reads.
func TestChartSeedsDefaultAddonRegistry(t *testing.T) {
	cm := renderAddonRegistry(t)
	cm.Namespace = velatypes.DefaultKubeVelaNS
	store := NewRegistryDataStore(fake.NewClientBuilder().WithObjects(cm).Build())
	registries, err := store.ListRegistries(context.Background())
	require.NoError(t, err)
	require.Len(t, registries, 1)
	require.Equal(t, "KubeVela", registries[0].Name)
	require.NotNil(t, registries[0].Helm)
	require.Equal(t, "https://kubevela.github.io/catalog/official", registries[0].Helm.URL)
}

// An upgrade renders the registries already in the cluster, so Helm neither resets the ones
// `vela addon registry` wrote nor conflicts with that field manager under server-side apply.
func TestChartKeepsLiveAddonRegistries(t *testing.T) {
	cases := map[string]string{
		"user registry added":     `{"KubeVela":{"name":"KubeVela","helm":{"url":"https://kubevela.github.io/catalog/official"}},"x":{"name":"x","helm":{"url":"https://example.com/charts"}}}`,
		"default registry gone":   `{"x":{"name":"x","helm":{"url":"https://example.com/charts"}}}`,
		"every registry deleted":  `{}`,
		"default registry edited": `{"KubeVela":{"name":"KubeVela","helm":{"url":"https://mirror.example.com/official"}}}`,
	}
	for name, live := range cases {
		t.Run(name, func(t *testing.T) {
			cm := renderAddonRegistry(t, liveAddonRegistry(map[string]string{registriesKey: live}))
			require.Equal(t, live, cm.Data[registriesKey])
		})
	}
}

// A live ConfigMap without registries gets the default, as a fresh install does.
func TestChartSeedsDefaultWhenLiveRegistriesMissing(t *testing.T) {
	cm := renderAddonRegistry(t, liveAddonRegistry(map[string]string{"other": "value"}))
	require.Contains(t, cm.Data[registriesKey], "https://kubevela.github.io/catalog/official")
}
