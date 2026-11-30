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
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	"k8s.io/client-go/discovery"
	fakediscovery "k8s.io/client-go/discovery/fake"
	clienttesting "k8s.io/client-go/testing"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	velatypes "github.com/oam-dev/kubevela/apis/types"
	pkgaddon "github.com/oam-dev/kubevela/pkg/addon"
	"github.com/oam-dev/kubevela/pkg/addon/service/api"
	"github.com/oam-dev/kubevela/pkg/crate"
	crateservice "github.com/oam-dev/kubevela/pkg/crate/service"
	"github.com/oam-dev/kubevela/pkg/features"
	"github.com/oam-dev/kubevela/pkg/oam"
)

// versionedTemplate runs a migration step only when upgrading from 1.x.
const versionedTemplate = `output: {
	apiVersion: "core.oam.dev/v1beta1"
	kind:       "Application"
	spec: {
		components: [{name: "app", type: "webservice", properties: image: "kit:" + context.addon.targetVersion.semver}]
		if context.addon.previousVersion != _|_ {
			if context.addon.previousVersion.major < 2 {
				workflow: steps: [
					{name: "migrate-from-1", type: "apply-object", properties: value: {apiVersion: "v1", kind: "ConfigMap", metadata: name: "kit-migrated"}},
					{name: "deploy", type: "deploy", properties: policies: []},
				]
			}
		}
	}
}
`

func versionedPackage(version string) *pkgaddon.InstallPackage {
	return &pkgaddon.InstallPackage{
		Meta:           pkgaddon.Meta{Name: "kit", Version: version},
		AppCueTemplate: pkgaddon.ElementFile{Name: "template.cue", Data: versionedTemplate},
	}
}

func installedKit(version, previous string) *v1beta1.Application {
	app := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{
		Name: "addon-kit", Namespace: velatypes.DefaultKubeVelaNS,
		Labels: map[string]string{oam.LabelAddonName: "kit", oam.LabelAddonVersion: version},
	}}
	if previous != "" {
		app.Annotations = map[string]string{oam.AnnotationAddonPreviousVersion: previous}
	}
	return app
}

func previousOf(res *api.AddonResult) string {
	return (&unstructured.Unstructured{Object: res.Application}).GetAnnotations()[oam.AnnotationAddonPreviousVersion]
}

func workflowStepNames(res *api.AddonResult) []string {
	steps, _, _ := unstructured.NestedSlice(res.Application, "spec", "workflow", "steps")
	var names []string
	for _, s := range steps {
		names = append(names, s.(map[string]interface{})["name"].(string))
	}
	return names
}

var versionedRequest = api.AddonRequest{Name: "kit", Version: "2.0.8", SkipVersionValidate: true}

// The addon component reads the addon Application it writes, addon-<name>,
// for the version an upgrade came from.
func TestRenderAddonSeesTheVersionsAcrossAnUpgrade(t *testing.T) {
	ctx := context.Background()

	t.Run("fresh install", func(t *testing.T) {
		res, err := icFixed(icClient(interceptor.Funcs{}), versionedPackage("2.0.8")).RenderAddon(ctx, versionedRequest)
		require.NoError(t, err)
		assert.Empty(t, previousOf(res))
		assert.NotContains(t, workflowStepNames(res), "migrate-from-1")
	})
	t.Run("upgrade from 1.x", func(t *testing.T) {
		res, err := icFixed(icClient(interceptor.Funcs{}, installedKit("1.20.15", "")), versionedPackage("2.0.8")).RenderAddon(ctx, versionedRequest)
		require.NoError(t, err)
		assert.Equal(t, "1.20.15", previousOf(res))
		assert.Contains(t, workflowStepNames(res), "migrate-from-1")
	})
	t.Run("a re-render once the upgrade has landed is the same Application", func(t *testing.T) {
		first, err := icFixed(icClient(interceptor.Funcs{}, installedKit("1.20.15", "")), versionedPackage("2.0.8")).RenderAddon(ctx, versionedRequest)
		require.NoError(t, err)
		again, err := icFixed(icClient(interceptor.Funcs{}, installedKit("2.0.8", "1.20.15")), versionedPackage("2.0.8")).RenderAddon(ctx, versionedRequest)
		require.NoError(t, err)
		assert.Equal(t, first.Application, again.Application)
	})
}

// A cached render is redone when the installed version it read has moved.
func TestRenderAddonCacheFollowsThePreviousVersion(t *testing.T) {
	ctx := context.Background()
	cli := icClient(interceptor.Funcs{}, installedKit("1.20.15", ""))
	r := icFixed(cli, versionedPackage("2.0.8"))

	res, err := r.RenderAddon(ctx, versionedRequest)
	require.NoError(t, err)
	assert.Equal(t, "1.20.15", previousOf(res))

	landed := &v1beta1.Application{}
	require.NoError(t, cli.Get(ctx, client.ObjectKey{Namespace: velatypes.DefaultKubeVelaNS, Name: "addon-kit"}, landed))
	landed.Labels[oam.LabelAddonVersion] = "2.0.8"
	landed.Annotations = map[string]string{oam.AnnotationAddonPreviousVersion: "1.20.15"}
	require.NoError(t, cli.Update(ctx, landed))
	res, err = r.RenderAddon(ctx, versionedRequest)
	require.NoError(t, err)
	assert.Equal(t, "1.20.15", previousOf(res), "carried forward once the upgrade lands")

	landed.Labels[oam.LabelAddonVersion] = "3.0.0"
	landed.Annotations = map[string]string{oam.AnnotationAddonPreviousVersion: "2.0.8"}
	require.NoError(t, cli.Update(ctx, landed))
	res, err = r.RenderAddon(ctx, versionedRequest)
	require.NoError(t, err)
	assert.Equal(t, "3.0.0", previousOf(res), "a downgrade back to the cached version renders again")

	require.NoError(t, cli.Delete(ctx, landed))
	res, err = r.RenderAddon(ctx, versionedRequest)
	require.NoError(t, err)
	assert.Empty(t, previousOf(res), "a fresh install after a disable has none")
	assert.NotContains(t, workflowStepNames(res), "migrate-from-1")
}

func TestClusterFactsDigestThePreviousVersion(t *testing.T) {
	ctx := context.Background()
	facts := func(objs ...client.Object) string {
		f, err := (&rendererImpl{clusterFn: icHub, cli: icClient(interceptor.Funcs{}, objs...)}).clusterFacts(ctx, versionedRequest, versionedPackage("2.0.8"))
		require.NoError(t, err)
		return f
	}
	fresh := facts()
	assert.NotEmpty(t, fresh, "a fresh install can become an upgrade")
	assert.NotEqual(t, fresh, facts(installedKit("1.20.15", "")))
	assert.Equal(t, facts(installedKit("1.20.15", "")), facts(installedKit("2.0.8", "1.20.15")))

	_, err := (&rendererImpl{clusterFn: icHub, cli: icClient(interceptor.Funcs{Get: func(context.Context, client.WithWatch, client.ObjectKey, client.Object, ...client.GetOption) error {
		return errICBoom
	}})}).clusterFacts(ctx, versionedRequest, versionedPackage("2.0.8"))
	assert.ErrorIs(t, err, errICBoom)
}

// icHub is the hub tests render against.
func icHub() (crate.Cluster, error) {
	return crate.Cluster{KubernetesVersion: crate.Version{Major: 1, Minor: 31, GitVersion: "v1.31.0"}, VelaVersion: "v1.12.0"}, nil
}

// hubTemplate adds a component only on Kubernetes 1.31 or later.
const hubTemplate = `output: {
	apiVersion: "core.oam.dev/v1beta1"
	kind:       "Application"
	spec: components: [
		if context.cluster.kubernetesVersion != _|_ if context.cluster.kubernetesVersion.minor >= 31 {
			{name: "modern", type: "webservice"}
		},
	]
	metadata: annotations: {
		vela: context.cluster.velaVersion.semver
		gate: "\(context.system.featureGates.EnableAddonComponent)"
	}
}
`

func componentNamesOf(res *api.AddonResult) []string {
	comps, _, _ := unstructured.NestedSlice(res.Application, "spec", "components")
	var names []string
	for _, c := range comps {
		names = append(names, c.(map[string]interface{})["name"].(string))
	}
	return names
}

// The addon component renders with the hub vela-core runs on, and a cached
// render is redone when the cluster's version moves.
func TestRenderAddonSeesTheHub(t *testing.T) {
	ctx := context.Background()
	minor := 31
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	r := &rendererImpl{cli: icClient(interceptor.Funcs{}), now: func() time.Time { return now },
		clusterFn: func() (crate.Cluster, error) {
			return crate.Cluster{KubernetesVersion: crate.Version{Major: 1, Minor: minor, GitVersion: fmt.Sprintf("v1.%d.0", minor)}, VelaVersion: "v1.12.0"}, nil
		},
		fetchFn: func(context.Context, api.AddonRequest) (*pkgaddon.InstallPackage, string, error) {
			return &pkgaddon.InstallPackage{Meta: pkgaddon.Meta{Name: "kit", Version: "1.0.0"},
				AppCueTemplate: pkgaddon.ElementFile{Name: "template.cue", Data: hubTemplate}}, "fixture", nil
		}}
	req := api.AddonRequest{Name: "kit", Version: "1.0.0", SkipVersionValidate: true}

	res, err := r.RenderAddon(ctx, req)
	require.NoError(t, err)
	assert.Contains(t, componentNamesOf(res), "modern")
	annotations := (&unstructured.Unstructured{Object: res.Application}).GetAnnotations()
	assert.Equal(t, "1.12.0", annotations["vela"])
	assert.Equal(t, fmt.Sprint(utilfeature.DefaultMutableFeatureGate.Enabled(features.EnableAddonComponent)), annotations["gate"], "vela-core's own feature gates")
	assert.Contains(t, annotations[oam.AnnotationAddonRenderedWith], `"kubernetesVersion":"v1.31.0","velaVersion":"v1.12.0"`, "the facts are recorded")

	minor = 30
	now = now.Add(hubFactsTTL)
	res, err = r.RenderAddon(ctx, req)
	require.NoError(t, err)
	assert.NotContains(t, componentNamesOf(res), "modern", "the cached render is redone on the new version")
}

const parameterisedTemplate = `output: {
	apiVersion: "core.oam.dev/v1beta1"
	kind:       "Application"
	metadata: annotations: {
		if context.addon.previousParameters != _|_ {
			if context.addon.previousParameters.mode != _|_ {
				"previous-mode": context.addon.previousParameters.mode
			}
		}
	}
	spec: components: [{name: "app", type: "webservice", properties: image: parameter.mode}]
}
`

func argsSecretOf(t *testing.T, res *api.AddonResult) map[string]interface{} {
	t.Helper()
	comps, _, _ := unstructured.NestedSlice(res.Application, "spec", "components")
	for _, c := range comps {
		comp := c.(map[string]interface{})
		if comp["name"] != "addon-secret" {
			continue
		}
		objs, _, _ := unstructured.NestedSlice(comp, "properties", "objects")
		return objs[0].(map[string]interface{})
	}
	return nil
}

// The addon component reads the parameters a change came from from the args
// Secret it writes, records them there, and re-renders a cached render when
// they move.
func TestRenderAddonSeesThePreviousParameters(t *testing.T) {
	ctx := context.Background()
	installed := installedKit("1.0.0", "")
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "addon-secret-kit", Namespace: velatypes.DefaultKubeVelaNS},
		Data: map[string][]byte{pkgaddon.AddonParameterDataKey: []byte(`{"mode":"a"}`)}}
	cli := icClient(interceptor.Funcs{}, installed, secret)
	r := icFixed(cli, &pkgaddon.InstallPackage{Meta: pkgaddon.Meta{Name: "kit", Version: "1.0.0"}, Parameters: "parameter: {mode: *\"a\" | string}\n",
		AppCueTemplate: pkgaddon.ElementFile{Name: "template.cue", Data: parameterisedTemplate}})
	req := api.AddonRequest{Name: "kit", Version: "1.0.0", SkipVersionValidate: true, Properties: map[string]interface{}{"mode": "b"}}

	res, err := r.RenderAddon(ctx, req)
	require.NoError(t, err)
	assert.Equal(t, "a", (&unstructured.Unstructured{Object: res.Application}).GetAnnotations()["previous-mode"])
	sec := argsSecretOf(t, res)
	require.NotNil(t, sec)
	assert.Contains(t, sec["data"], pkgaddon.AddonPreviousParameterDataKey, "recorded in the Secret")
	assert.NotContains(t, (&unstructured.Unstructured{Object: res.Application}).GetAnnotations()[oam.AnnotationAddonPlan], `"mode"`, "and never on the Application")

	secret.Data = map[string][]byte{pkgaddon.AddonParameterDataKey: []byte(`{"mode":"b"}`), pkgaddon.AddonPreviousParameterDataKey: []byte(`{"mode":"a"}`)}
	require.NoError(t, cli.Update(ctx, secret))
	again, err := r.RenderAddon(ctx, req)
	require.NoError(t, err)
	assert.Equal(t, res.Application, again.Application, "carried forward once the change lands")

	secret.Data = map[string][]byte{pkgaddon.AddonParameterDataKey: []byte(`{"mode":"c"}`), pkgaddon.AddonPreviousParameterDataKey: []byte(`{"mode":"b"}`)}
	require.NoError(t, cli.Update(ctx, secret))
	res, err = r.RenderAddon(ctx, req)
	require.NoError(t, err)
	assert.Equal(t, "c", (&unstructured.Unstructured{Object: res.Application}).GetAnnotations()["previous-mode"], "the cached render follows the Secret")
}

// The hub's versions are read at most once a minute, so repeated renders,
// cache hits included, do not each call discovery.
func TestHubClusterIsReadOnceAMinute(t *testing.T) {
	ctx := context.Background()
	reads := 0
	minor := 31
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	r := icFixed(icClient(interceptor.Funcs{}), versionedPackage("2.0.8"))
	r.clusterFn = func() (crate.Cluster, error) {
		reads++
		return crate.Cluster{KubernetesVersion: crate.Version{Major: 1, Minor: minor, GitVersion: fmt.Sprintf("v1.%d.0", minor)}, VelaVersion: "v1.12.0"}, nil
	}
	r.now = func() time.Time { return now }

	for range 3 {
		_, err := r.RenderAddon(ctx, versionedRequest)
		require.NoError(t, err)
	}
	assert.Equal(t, 1, reads, "one read for a render and its cache hits")

	minor = 32
	now = now.Add(59 * time.Second)
	cluster, _, err := r.hubReader()()
	require.NoError(t, err)
	assert.Equal(t, "v1.31.0", cluster.KubernetesVersion.GitVersion, "within the minute")
	assert.Equal(t, 1, reads)

	now = now.Add(time.Second)
	cluster, _, err = r.hubReader()()
	require.NoError(t, err)
	assert.Equal(t, "v1.32.0", cluster.KubernetesVersion.GitVersion, "a minute on")
	assert.Equal(t, 2, reads)
}

// A failed read is not kept: the next render reads again.
func TestHubClusterDoesNotKeepAFailedRead(t *testing.T) {
	reads := 0
	r := &rendererImpl{cli: icClient(interceptor.Funcs{}), clusterFn: func() (crate.Cluster, error) {
		reads++
		if reads == 1 {
			return crate.Cluster{}, errICBoom
		}
		return icHub()
	}}
	_, _, err := r.hubReader()()
	assert.ErrorIs(t, err, errICBoom)
	cluster, _, err := r.hubReader()()
	require.NoError(t, err)
	assert.Equal(t, "v1.31.0", cluster.KubernetesVersion.GitVersion)
	assert.Equal(t, 2, reads)
}

// A long-running vela-core sees an API go when its CRD is deleted.
func TestHubReaderSeesAnAPIGoAway(t *testing.T) {
	dc := &fakediscovery.FakeDiscovery{Fake: &clienttesting.Fake{Resources: []*metav1.APIResourceList{{
		GroupVersion: "gateway.networking.k8s.io/v1",
		APIResources: []metav1.APIResource{{Name: "gateways", Kind: "Gateway", Namespaced: true}},
	}}}}
	r := &rendererImpl{clusterFn: icHub, cli: icClient(interceptor.Funcs{}), mapperFn: func() meta.RESTMapper {
		return crateservice.DiscoveryMapper(func() (discovery.DiscoveryInterface, error) { return dc, nil })
	}}
	serves := func() bool {
		_, facts, err := r.hubReader()()
		require.NoError(t, err)
		on, err := facts.Serves("gateway.networking.k8s.io", "Gateway")
		require.NoError(t, err)
		return on
	}
	assert.True(t, serves())
	dc.Resources = nil
	assert.False(t, serves())
}
