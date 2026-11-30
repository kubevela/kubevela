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

package addon

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	velatypes "github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/crate"
	"github.com/oam-dev/kubevela/pkg/features"
	"github.com/oam-dev/kubevela/pkg/oam"
)

// namespacedTemplate reads the namespace the addon installs into.
const namespacedTemplate = `output: {
	apiVersion: "core.oam.dev/v1beta1"
	kind:       "Application"
	spec: components: [{name: "ns", type: "k8s-objects", properties: objects: [{apiVersion: "v1", kind: "ConfigMap", metadata: {name: "where", namespace: context.addon.namespace}}]}]
}
`

func TestTemplatesSeeTheAddonNamespace(t *testing.T) {
	pkg := &InstallPackage{Meta: Meta{Name: "kit", Version: "1.0.0"}, AppCueTemplate: ElementFile{Name: "template.cue", Data: namespacedTemplate}}
	app, _, err := RenderApp(context.Background(), pkg, nil, nil)
	require.NoError(t, err)
	assert.Equal(t, velatypes.DefaultKubeVelaNS, app.Namespace)
	assert.Contains(t, string(app.Spec.Components[0].Properties.Raw), `"namespace":"`+velatypes.DefaultKubeVelaNS+`"`)

	pkg.Namespace = "kubevela"
	app, _, err = RenderApp(context.Background(), pkg, nil, nil)
	require.NoError(t, err)
	assert.Equal(t, "kubevela", app.Namespace)
	assert.Contains(t, string(app.Spec.Components[0].Properties.Raw), `"namespace":"kubevela"`)
}

// hubTemplate adds a component only on Kubernetes 1.31 or later with
// EnableCrateComponent on, and records the vela-core version.
const hubTemplate = `output: {
	apiVersion: "core.oam.dev/v1beta1"
	kind:       "Application"
	metadata: annotations: {
		if context.cluster.velaVersion != _|_ {
			vela: context.cluster.velaVersion.semver
		}
	}
	spec: components: [
		if context.cluster.kubernetesVersion != _|_ if context.system.featureGates != _|_
		if context.cluster.kubernetesVersion.minor >= 31 if context.system.featureGates.EnableCrateComponent {
			{name: "modern", type: "webservice"}
		},
	]
}
`

func hubPackage() *InstallPackage {
	return &InstallPackage{Meta: Meta{Name: "kit", Version: "1.0.0"}, AppCueTemplate: ElementFile{Name: "template.cue", Data: hubTemplate}}
}

func TestTemplatesSeeTheHub(t *testing.T) {
	src, err := addonCueTemplateRender{addon: &InstallPackage{Meta: Meta{Name: "kit"}, Plan: &Plan{APIs: map[string]bool{"gateway": true}},
		Hub: &HubContext{KubernetesVersion: "v1.31.2+k3s1", VelaVersion: "v1.12.0", FeatureGates: map[string]bool{"EnableCrateComponent": true}}}}.formatContext()
	require.NoError(t, err)
	assert.Contains(t, src, `"cluster":{"kubernetesVersion":{"major":1,"minor":31,"patch":2,"semver":"1.31.2+k3s1"},"velaVersion":{"major":1,"minor":12,"patch":0,"semver":"1.12.0"}}`)
	assert.Contains(t, src, `"system":{"apis":{"gateway":true},"featureGates":{"EnableCrateComponent":true}}`)

	src, err = addonCueTemplateRender{addon: &InstallPackage{Meta: Meta{Name: "kit"}}}.formatContext()
	require.NoError(t, err)
	assert.NotContains(t, src, `"cluster"`, "unknown without the hub")
	assert.NotContains(t, src, `"system"`)

	pkg := hubPackage()
	app, _, err := RenderApp(context.Background(), pkg, nil, nil)
	require.NoError(t, err)
	assert.Empty(t, app.Spec.Components, "the guards render without the hub")
	assert.NotContains(t, app.Annotations, "vela")

	pkg.Hub = &HubContext{KubernetesVersion: "v1.31.0", VelaVersion: "v1.12.0", FeatureGates: map[string]bool{"EnableCrateComponent": true}}
	app, _, err = RenderApp(context.Background(), pkg, nil, nil)
	require.NoError(t, err)
	require.Len(t, app.Spec.Components, 1)
	assert.Equal(t, "1.12.0", app.Annotations["vela"])

	pkg.Hub.KubernetesVersion = "v1.30.4"
	app, _, err = RenderApp(context.Background(), pkg, nil, nil)
	require.NoError(t, err)
	assert.Empty(t, app.Spec.Components)
}

func TestNewHubContext(t *testing.T) {
	hub, err := NewHubContext(func() (crate.Cluster, crate.Facts, error) {
		return crate.Cluster{KubernetesVersion: crate.Version{Major: 1, Minor: 31, GitVersion: "v1.31.2"}, VelaVersion: "v1.12.0"},
			crate.Facts{FeatureGates: map[string]bool{"EnableCrateComponent": true}}, nil
	})
	require.NoError(t, err)
	assert.Equal(t, &HubContext{KubernetesVersion: "v1.31.2", VelaVersion: "v1.12.0", FeatureGates: map[string]bool{"EnableCrateComponent": true}}, hub)

	_, err = NewHubContext(func() (crate.Cluster, crate.Facts, error) { return crate.Cluster{}, crate.Facts{}, errICBoom })
	assert.ErrorIs(t, err, errICBoom)
}

// The CLI reads the hub as its requirement checks do: the gates and version
// vela-core publishes, and the cluster's version.
func TestICEnableRendersWithTheHub(t *testing.T) {
	ctx := context.Background()
	gates := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: features.FeatureGatesConfigMapName, Namespace: oam.SystemDefinitionNamespace,
			Annotations: map[string]string{features.FeatureGatesVersionAnnotation: "v1.12.0"}},
		Data: map[string]string{"EnableCrateComponent": "true", "EnableGlobalPolicies": "false"},
	}
	cli := icClient(interceptor.Funcs{}, gates)
	h := icInstaller(cli, nil, SkipValidateVersion)
	h.config = &rest.Config{Host: icVersionServer(t).URL}
	_, err := h.enableAddon(ctx, hubPackage())
	require.NoError(t, err)
	assert.Equal(t, &HubContext{KubernetesVersion: "v1.31.2", VelaVersion: "v1.12.0",
		FeatureGates: map[string]bool{"EnableCrateComponent": true, "EnableGlobalPolicies": false}}, h.addon.Hub)
	app := &v1beta1.Application{}
	require.NoError(t, cli.Get(ctx, client.ObjectKey{Namespace: velatypes.DefaultKubeVelaNS, Name: "addon-kit"}, app))
	require.Len(t, app.Spec.Components, 1)
	assert.Equal(t, "1.12.0", app.Annotations["vela"])
	facts, err := ReadRenderedFacts(app)
	require.NoError(t, err)
	assert.Equal(t, &RenderedFacts{Namespace: velatypes.DefaultKubeVelaNS, KubernetesVersion: "v1.31.2", VelaVersion: "v1.12.0",
		FeatureGates: map[string]bool{"EnableCrateComponent": true, "EnableGlobalPolicies": false}}, facts, "recorded on the Application")
}

func TestICCLIHubListsThePublishedGates(t *testing.T) {
	gates := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: features.FeatureGatesConfigMapName, Namespace: oam.SystemDefinitionNamespace},
		Data:       map[string]string{"EnableCrateComponent": "true", "EnableGlobalPolicies": "false"},
	}
	h := icInstaller(icClient(interceptor.Funcs{}, gates), nil)
	_, facts, err := h.cliHub(context.Background())()
	require.NoError(t, err)
	assert.Equal(t, map[string]bool{"EnableCrateComponent": true, "EnableGlobalPolicies": false}, facts.FeatureGates)
	on, known := facts.Gate("EnableCrateComponent")
	assert.True(t, on && known)
}

// A hub that cannot be read leaves the facts only templates use unknown: the
// enable goes on with a warning, and the context entries are absent.
func TestICEnableRendersWithoutAHubItCannotRead(t *testing.T) {
	ctx := context.Background()
	cli := icClient(interceptor.Funcs{})
	h := icInstaller(cli, nil, SkipValidateVersion)
	h.hubReader = func() (crate.Cluster, crate.Facts, error) { return crate.Cluster{}, crate.Facts{}, errICBoom }
	out, err := h.enableAddon(ctx, hubPackage())
	require.NoError(t, err)
	assert.Contains(t, out, "Warning: rendering addon kit without the cluster's versions and feature gates: boom")
	assert.Nil(t, h.addon.Hub)
	app := &v1beta1.Application{}
	require.NoError(t, cli.Get(ctx, client.ObjectKey{Namespace: velatypes.DefaultKubeVelaNS, Name: "addon-kit"}, app))
	assert.Empty(t, app.Spec.Components, "the guards render without the hub")
	assert.NotContains(t, app.Annotations, "vela")
}

// A requirement that needs the hub still fails the enable when it cannot be
// read.
func TestICEnableFailsWhenARequirementNeedsAHubItCannotRead(t *testing.T) {
	pkg := hubPackage()
	pkg.InlineCrates = []*crate.Crate{icCrate(t, "crate: \"kit\"\nversion: \"0.1.0\"\nsystem: apis: [{group: \"x.io\", kind: \"Thing\"}]\n")}
	h := icInstaller(icClient(interceptor.Funcs{}), nil, SkipValidateVersion)
	h.hubReader = func() (crate.Cluster, crate.Facts, error) { return crate.Cluster{}, crate.Facts{}, errICBoom }
	_, err := h.enableAddon(context.Background(), pkg)
	require.Error(t, err)
	assert.ErrorIs(t, err, errICBoom)
}
