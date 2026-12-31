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

package reader

import (
	"context"
	"testing"

	"cuelang.org/go/cue"
	"github.com/kubevela/pkg/cue/cuex"
	"github.com/kubevela/pkg/util/singleton"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	"k8s.io/client-go/kubernetes/scheme"
	featuregatetesting "k8s.io/component-base/featuregate/testing"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	oamcommon "github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/crate"
	"github.com/oam-dev/kubevela/pkg/crate/naming"
	"github.com/oam-dev/kubevela/pkg/cue/cuex/providers/platform"
	"github.com/oam-dev/kubevela/pkg/cue/cuex/providers/readbudget"
	"github.com/oam-dev/kubevela/pkg/features"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/oam/renderscope"
	"github.com/oam-dev/kubevela/pkg/registry"
	"github.com/oam-dev/kubevela/version"
)

func TestMain(m *testing.M) {
	singleton.KubeClient.Set(fake.NewClientBuilder().Build())
	registry.RegisterAs[platform.Catalogue](Catalogue{})
	m.Run()
}

func component(ns, name, template string, change ...func(*v1beta1.ComponentDefinition)) *v1beta1.ComponentDefinition {
	d := &v1beta1.ComponentDefinition{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns, Labels: map[string]string{"tier": "data"},
			Annotations: map[string]string{types.AnnoDefinitionDescription: "a " + name}},
		Spec:   v1beta1.ComponentDefinitionSpec{Version: "1.2.0", Schematic: &oamcommon.Schematic{CUE: &oamcommon.CUE{Template: template}}},
		Status: v1beta1.ComponentDefinitionStatus{LatestRevision: &oamcommon.Revision{Name: name + "-v3"}},
	}
	for _, c := range change {
		c(d)
	}
	return d
}

func ofCrate(ns, name string) *v1beta1.ComponentDefinition {
	return component(ns, naming.DefinitionName("s3", "v1", name), "parameter: size: int", func(d *v1beta1.ComponentDefinition) {
		d.Labels = naming.IdentityLabels("s3", "v1", name)
		d.Annotations[naming.AnnoFullNameKey] = naming.FullName("s3", "v1", name)
		d.Spec.Crate, d.Spec.APIVersion = "s3", "v1"
	})
}

func addon(name, ver string, phase oamcommon.ApplicationPhase) *v1beta1.Application {
	return &v1beta1.Application{
		ObjectMeta: metav1.ObjectMeta{Name: "addon-" + name, Namespace: "vela-system",
			Labels: map[string]string{oam.LabelAddonName: name, oam.LabelAddonVersion: ver, oam.LabelAddonRegistry: "KubeVela"}},
		Status: oamcommon.AppStatus{Phase: phase},
	}
}

func serve(t *testing.T, objs ...client.Object) {
	t.Helper()
	old := singleton.KubeClient.Get()
	cli := fake.NewClientBuilder().WithScheme(scheme.Scheme).WithObjects(objs...).Build()
	singleton.KubeClient.Set(cli)
	grants := renderscope.DefaultGrants
	renderscope.DefaultGrants = renderscope.NewGrants(func() client.Reader { return cli }, 0)
	t.Cleanup(func() { singleton.KubeClient.Set(old); renderscope.DefaultGrants = grants })
}

func as(namespace string) context.Context {
	return renderscope.WithDefinition(renderscope.WithAppNamespace(context.Background(), "team-a"),
		renderscope.DefinitionRef{Kind: "SourceDefinition", Name: "offer", Namespace: namespace})
}

func run[T any](t *testing.T, ctx context.Context, call string) (T, error) {
	t.Helper()
	var out T
	v, err := cuex.NewCompilerWithInternalPackages(platform.Package).CompileString(ctx, "import \"vela/platform\"\nr: platform."+call)
	if err == nil {
		err = v.Validate(cue.Concrete(true))
	}
	if err != nil {
		return out, err
	}
	return out, v.LookupPath(cue.ParsePath("r.$returns")).Decode(&out)
}

func TestInfo(t *testing.T) {
	featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultFeatureGate, features.AuthenticateApplication, true)
	got, err := run[platform.Info](t, as("vela-system"), `#Info & {$params: {}}`)
	require.NoError(t, err)
	require.Equal(t, version.VelaVersion, got.Version)
	require.Equal(t, "vela-system", got.Namespace)
	require.True(t, got.FeatureGates["AuthenticateApplication"])
	require.Len(t, got.FeatureGates, len(features.KubeVelaFeatures()))
}

func TestDefinitions(t *testing.T) {
	serve(t, component("vela-system", "web", "parameter: {}"), component("vela-system", "db", "parameter: {}", func(d *v1beta1.ComponentDefinition) {
		d.Labels = map[string]string{oam.LabelDefinitionDeprecated: "true"}
	}), ofCrate("vela-system", "bucket"), component("team-a", "mine", "parameter: {}"), component("team-b", "theirs", "parameter: {}"),
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "team-b"}},
		&v1beta1.TraitDefinition{ObjectMeta: metav1.ObjectMeta{Name: "scaler", Namespace: "vela-system"}})

	names := func(call string) []string {
		got, err := run[platform.DefinitionsResult](t, as("vela-system"), call)
		require.NoError(t, err, call)
		out := []string{}
		for _, d := range got.Definitions {
			out = append(out, d.Name)
		}
		return out
	}
	require.Equal(t, []string{"db", "s3/v1/bucket", "web"}, names(`#Definitions & {$params: type: "component"}`))
	require.Equal(t, []string{"scaler"}, names(`#Definitions & {$params: type: "trait"}`))
	require.Equal(t, []string{}, names(`#Definitions & {$params: type: "source"}`))
	require.Equal(t, []string{"web"}, names(`#Definitions & {$params: {type: "component", labels: tier: "data"}}`))
	require.Equal(t, []string{"mine"}, names(`#Definitions & {$params: {type: "component", namespace: "team-a"}}`))

	got, err := run[platform.DefinitionsResult](t, as("vela-system"), `#Definitions & {$params: type: "component"}`)
	require.NoError(t, err)
	require.True(t, got.Definitions[0].Deprecated)
	require.Equal(t, naming.DefinitionName("s3", "v1", "bucket"), got.Definitions[1].ObjectName)
	require.Equal(t, platform.Definition{Name: "web", ObjectName: "web", Type: "component", Namespace: "vela-system", Labels: map[string]string{"tier": "data"},
		Description: "a web", Version: "1.2.0", Revision: "web-v3"}, got.Definitions[2])

	_, err = run[platform.DefinitionsResult](t, as("vela-system"), `#Definitions & {$params: {type: "component", namespace: "team-b"}}`)
	require.ErrorContains(t, err, "team-b", "another team's namespace that grants nothing")
	_, err = run[platform.DefinitionResult](t, as("vela-system"), `#Definition & {$params: {type: "component", name: "theirs", namespace: "team-b"}}`)
	require.ErrorContains(t, err, "team-b")
}

func TestDefinition(t *testing.T) {
	serve(t, component("vela-system", "web", "parameter: {image: string, replicas: *1 | int}"), ofCrate("vela-system", "bucket"),
		component("vela-system", "child", "parameter: $super.parameter", func(d *v1beta1.ComponentDefinition) { d.Spec.Extends = "web" }),
		component("vela-system", "broken", "parameter: {"),
		component("vela-system", "tf", "", func(d *v1beta1.ComponentDefinition) {
			d.Spec.Schematic = &oamcommon.Schematic{Terraform: &oamcommon.Terraform{Configuration: "x"}}
		}))
	get := func(name string) platform.DefinitionResult {
		got, err := run[platform.DefinitionResult](t, as("vela-system"), `#Definition & {$params: {type: "component", name: "`+name+`"}}`)
		require.NoError(t, err, name)
		return got
	}
	web := get("web")
	require.True(t, web.Found)
	require.Equal(t, []string{"image"}, web.Required)
	require.Contains(t, web.Parameters["properties"], "replicas")
	require.Empty(t, web.Message)

	require.Equal(t, []string{"size"}, get("s3/v1/bucket").Required, "a crate's definition by the name an Application writes")

	gone := get("gone")
	require.False(t, gone.Found)
	require.Equal(t, "gone", gone.Name)

	for name, why := range map[string]string{"child": "extends web", "tf": "not written in CUE", "broken": "cannot be read"} {
		got := get(name)
		require.True(t, got.Found, name)
		require.Nil(t, got.Parameters, name)
		require.Contains(t, got.Message, why)
	}

	_, err := run[platform.DefinitionResult](t, as("vela-system"), `#Definition & {$params: {type: "component", name: "web@v1"}}`)
	require.ErrorContains(t, err, "leave out the version")
	_, err = run[platform.DefinitionResult](t, as("vela-system"), `#Definition & {$params: {type: "component", name: ""}}`)
	require.ErrorContains(t, err, "name is required")
}

func TestAddons(t *testing.T) {
	outside := addon("fake", "9.9.9", oamcommon.ApplicationRunning)
	outside.Namespace = "team-a"
	serve(t, addon("velaux", "2.0.0", oamcommon.ApplicationRunning), addon("cert-manager", "1.0.0", oamcommon.ApplicationRunningWorkflow), outside)

	all, err := run[platform.AddonsResult](t, as("vela-system"), `#Addons & {$params: {}}`)
	require.NoError(t, err)
	require.Len(t, all.Addons, 2, "an Application in a team's namespace is no addon, whatever its labels")
	require.Equal(t, "cert-manager", all.Addons[0].Name)

	one, err := run[platform.AddonResult](t, as("vela-system"), `#Addon & {$params: name: "velaux"}`)
	require.NoError(t, err)
	require.True(t, one.Found)
	require.Equal(t, "2.0.0", one.Version)
	require.Equal(t, "KubeVela", one.Registry)
	require.Equal(t, "running", one.Phase)

	none, err := run[platform.AddonResult](t, as("vela-system"), `#Addon & {$params: name: "fake"}`)
	require.NoError(t, err)
	require.False(t, none.Found)
}

func TestCrates(t *testing.T) {
	stray := ofCrate("team-a", "forged")
	stray.Name = naming.DefinitionName("rogue", "v1", "forged")
	stray.Labels = naming.IdentityLabels("rogue", "v1", "forged")
	stray.Annotations[naming.AnnoFullNameKey] = naming.FullName("rogue", "v1", "forged")
	stray.Spec.Crate = "rogue"
	owned := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: crate.OwnedApplicationName("rds"), Namespace: "vela-system",
		Labels:      map[string]string{types.LabelDefinitionCrate: "rds", oam.LabelAppName: "addon-aws", oam.LabelAppNamespace: "vela-system"},
		Annotations: map[string]string{types.AnnoCrateVersion: "1.2.0", types.AnnoCrateLines: `{"v1": true}`, types.AnnoCrateOrigin: `{"registry": "catalog"}`}}}
	serve(t, ofCrate("vela-system", "bucket"), ofCrate("team-a", "forged"), stray, owned)

	got, err := run[platform.CratesResult](t, as("vela-system"), `#Crates & {$params: {}}`)
	require.NoError(t, err)
	require.Equal(t, []platform.Crate{
		{Name: "rds", Version: "1.2.0", Registry: "catalog", Addon: "aws", Lines: []platform.CrateLine{{APIVersion: "v1", State: "pending", Definitions: []string{}}}},
		{Name: "s3", Lines: []platform.CrateLine{{APIVersion: "v1", State: "installed", Definitions: []string{"s3/v1/bucket"}}}},
	}, got.Crates, "definitions outside vela-system are left out")
}

var calls = map[string]string{
	"#Info":        `#Info & {$params: {}}`,
	"#Definitions": `#Definitions & {$params: type: "component"}`,
	"#Definition":  `#Definition & {$params: {type: "component", name: "web"}}`,
	"#Addons":      `#Addons & {$params: {}}`,
	"#Addon":       `#Addon & {$params: name: "velaux"}`,
	"#Crates":      `#Crates & {$params: {}}`,
}

func TestEveryFunctionIsForPlatformDefinitionsAndCharged(t *testing.T) {
	require.Len(t, calls, len(platform.GetProviders()))
	serve(t, component("vela-system", "web", "parameter: {}"), addon("velaux", "2.0.0", oamcommon.ApplicationRunning))
	charged := readbudget.WithReserver(as("vela-system"), func(_ context.Context, n int64) error {
		require.Positive(t, n)
		return context.DeadlineExceeded
	})
	for fn, call := range calls {
		_, err := run[map[string]any](t, as("team-a"), call)
		require.ErrorContains(t, err, "SourceDefinition offer (namespace team-a) may not call vela/platform "+fn+":", fn)
		_, err = run[map[string]any](t, charged, call)
		require.ErrorContains(t, err, context.DeadlineExceeded.Error(), fn)
	}
}

func TestListsRefuseMoreThanTheMost(t *testing.T) {
	old := platform.MaxListItems
	platform.MaxListItems = 1
	t.Cleanup(func() { platform.MaxListItems = old })
	serve(t)
	// The fake client never pages, so the continue token stands in for the rest.
	singleton.KubeClient.Set(interceptor.NewClient(fake.NewClientBuilder().WithScheme(scheme.Scheme).Build(), interceptor.Funcs{
		List: func(_ context.Context, _ client.WithWatch, l client.ObjectList, opts ...client.ListOption) error {
			require.EqualValues(t, 1, (&client.ListOptions{}).ApplyOptions(opts).Limit)
			l.SetContinue("more")
			return nil
		},
	}))
	for _, fn := range []string{"#Definitions", "#Addons"} {
		_, err := run[map[string]any](t, as("vela-system"), calls[fn])
		require.ErrorContains(t, err, "more than 1", fn)
	}
}

func TestCratesRefusesMoreThanTheMost(t *testing.T) {
	old := platform.MaxListItems
	platform.MaxListItems = 0
	t.Cleanup(func() { platform.MaxListItems = old })
	serve(t, ofCrate("vela-system", "bucket"))
	_, err := run[platform.CratesResult](t, as("vela-system"), calls["#Crates"])
	require.ErrorContains(t, err, "more than 0 crates are installed")
}
