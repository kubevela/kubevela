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
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	velatypes "github.com/oam-dev/kubevela/apis/types"
	pkgaddon "github.com/oam-dev/kubevela/pkg/addon"
	"github.com/oam-dev/kubevela/pkg/addon/service/api"
	"github.com/oam-dev/kubevela/pkg/crate"
	cratesvc "github.com/oam-dev/kubevela/pkg/crate/service"
	"github.com/oam-dev/kubevela/pkg/oam"
	velacommon "github.com/oam-dev/kubevela/pkg/utils/common"
)

const planParams = "parameter: {installWith: *\"vela\" | \"flux\", issuers: *false | bool}\n"

const planDoc = `scenarios: {
	flux: {label: "Installed with Flux", when: parameter.installWith == "flux", example: parameter: installWith: "flux"}
	issuers: {label: "Namespace issuers", when: parameter.issuers, example: parameter: issuers: true}
}
dependencies: [{name: "fluxcd", scenario: "flux"}]
definitions: [{name: "issuer", scenario: "issuers"}]
`

func plannedRenderer(t *testing.T, objs ...client.Object) *rendererImpl {
	t.Helper()
	c, err := pkgaddon.ParseConditions("example", planDoc, planParams)
	require.NoError(t, err)
	pkg := pkgaddon.InstallPackage{
		Meta:        pkgaddon.Meta{Name: "example", Version: "1.0.0", Conditions: c},
		Parameters:  planParams,
		AppTemplate: &v1beta1.Application{},
		Definitions: []pkgaddon.ElementFile{
			{Name: "issuer.yaml", Data: "apiVersion: core.oam.dev/v1beta1\nkind: ComponentDefinition\nmetadata:\n  name: issuer\n"},
			{Name: "always.yaml", Data: "apiVersion: core.oam.dev/v1beta1\nkind: TraitDefinition\nmetadata:\n  name: always\n"},
		},
	}
	return &rendererImpl{clusterFn: icHub,
		cli: fake.NewClientBuilder().WithScheme(velacommon.Scheme).WithObjects(objs...).Build(),
		findPackagesFn: func(context.Context, client.Client, []string, []string) ([]*pkgaddon.WholeAddonPackage, error) {
			return []*pkgaddon.WholeAddonPackage{{InstallPackage: pkg, RegistryName: "fixture"}}, nil
		},
	}
}

func definitionNames(t *testing.T, res *api.AddonResult) []string {
	t.Helper()
	comps, _ := res.Application["spec"].(map[string]interface{})["components"].([]interface{})
	var names []string
	for _, c := range comps {
		comp := c.(map[string]interface{})
		if comp["name"] != "addon-definitions" {
			continue
		}
		for _, o := range comp["properties"].(map[string]interface{})["objects"].([]interface{}) {
			names = append(names, o.(map[string]interface{})["metadata"].(map[string]interface{})["name"].(string))
		}
	}
	return names
}

// An addon installed by the addon component installs what its plan says,
// and records the plan, as an enable from the CLI does.
func TestTheAddonComponentInstallsWhatThePlanSays(t *testing.T) {
	res, err := plannedRenderer(t).resolveAndRender(context.Background(), api.AddonRequest{Name: "example", SkipVersionValidate: true})
	require.NoError(t, err)
	assert.Equal(t, []string{"always"}, definitionNames(t, res), "issuer is left out until its scenario holds")
	annotations := res.Application["metadata"].(map[string]interface{})["annotations"].(map[string]interface{})
	var plan pkgaddon.Plan
	require.NoError(t, json.Unmarshal([]byte(annotations[pkgaddon.AnnotationAddonPlan].(string)), &plan))
	assert.Equal(t, map[string]bool{"flux": false, "issuers": false}, plan.Scenarios)

	res, err = plannedRenderer(t).resolveAndRender(context.Background(), api.AddonRequest{
		Name: "example", SkipVersionValidate: true, Properties: map[string]interface{}{"issuers": true}})
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"always", "issuer"}, definitionNames(t, res))
}

// The addon component cannot install a dependency, so one the plan applies
// must already be enabled.
func TestTheAddonComponentRefusesAMissingDependency(t *testing.T) {
	flux := map[string]interface{}{"installWith": "flux"}
	_, err := plannedRenderer(t).resolveAndRender(context.Background(), api.AddonRequest{Name: "example", SkipVersionValidate: true, Properties: flux})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "addon example needs addon fluxcd for Installed with Flux, which is not enabled; enable it first, or install it with an addon component this one dependsOn")

	enabled := &v1beta1.Application{
		ObjectMeta: metav1.ObjectMeta{Name: "addon-fluxcd", Namespace: oam.SystemDefinitionNamespace},
		Status:     common.AppStatus{Phase: common.ApplicationRunning},
	}
	_, err = plannedRenderer(t, enabled).resolveAndRender(context.Background(), api.AddonRequest{Name: "example", SkipVersionValidate: true, Properties: flux})
	require.NoError(t, err)
}

// An inline crate's requirements are re-checked on a cache hit, so a
// cluster that stops meeting them stops the cached render.
func TestACachedRenderRechecksCrateRequirements(t *testing.T) {
	inline, err := crate.ParseCrate(cratesvc.MapFS{
		"_crate.cue":                 []byte("crate: \"kit\"\nversion: \"0.1.0\"\nsystem: kubernetes: \">=1.31.0\"\n"),
		"v1/_version.cue":            []byte(`apiVersion: "v1"`),
		"v1/definitions/bucket.yaml": []byte("apiVersion: core.oam.dev/v1beta1\nkind: ComponentDefinition\nmetadata:\n  name: bucket\n"),
	})
	require.NoError(t, err)
	pkg := &pkgaddon.InstallPackage{Meta: pkgaddon.Meta{Name: "kit", Version: "1.0.0"}, AppTemplate: &v1beta1.Application{}, InlineCrates: []*crate.Crate{inline}}
	kubernetes, clock := "v1.31.0", time.Now()
	r := &rendererImpl{
		cli: fake.NewClientBuilder().WithScheme(velacommon.Scheme).Build(),
		clusterFn: func() (crate.Cluster, error) {
			return crate.Cluster{VelaVersion: "v1.12.0", KubernetesVersion: crate.Version{GitVersion: kubernetes}}, nil
		},
		now: func() time.Time { return clock },
		fetchFn: func(context.Context, api.AddonRequest) (*pkgaddon.InstallPackage, string, error) {
			return pkg, "fixture", nil
		},
	}
	req := api.AddonRequest{Name: "kit", Version: "1.0.0", SkipVersionValidate: true}

	_, err = r.RenderAddon(context.Background(), req)
	require.NoError(t, err)
	kubernetes, clock = "v1.30.4", clock.Add(2*hubFactsTTL)
	_, err = r.RenderAddon(context.Background(), req)
	require.Error(t, err)
	assert.True(t, errors.Is(err, crate.ErrRequirementNotMet))
}

// The addon component's own workflow is the only writer of its
// definitions: one the plan leaves out stays in addon-definitions, marked
// deprecated, while Applications use it, and is collected once none does.
func TestTheAddonComponentKeepsADeselectedDefinitionInUse(t *testing.T) {
	installed := &v1beta1.ComponentDefinition{ObjectMeta: metav1.ObjectMeta{Name: "issuer", Namespace: oam.SystemDefinitionNamespace,
		Labels: map[string]string{oam.LabelAppName: "addon-example", oam.LabelAppNamespace: oam.SystemDefinitionNamespace}}}
	shop := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "shop", Namespace: "team-a"}, Spec: v1beta1.ApplicationSpec{
		Components: []common.ApplicationComponent{{Name: "c", Type: "issuer"}}}}

	res, err := plannedRenderer(t, installed, shop).resolveAndRender(context.Background(), api.AddonRequest{Name: "example", SkipVersionValidate: true})
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"always", "issuer"}, definitionNames(t, res))
	issuer := definitionObject(t, res, "issuer")
	assert.Equal(t, "true", issuer.GetLabels()[oam.LabelDefinitionDeprecated])
	assert.Equal(t, "addon:example@1.0.0", issuer.GetAnnotations()[oam.AnnotationDefinitionDeprecatedBy])

	res, err = plannedRenderer(t, installed).resolveAndRender(context.Background(), api.AddonRequest{Name: "example", SkipVersionValidate: true})
	require.NoError(t, err)
	assert.Equal(t, []string{"always"}, definitionNames(t, res), "unused: collected")
}

// A definition an earlier version installed that this one no longer ships
// stays in addon-definitions, from the cluster and marked deprecated, while
// Applications use it, and is collected once none does. One the addon's
// resources applied is not the addon's definition.
func TestTheAddonComponentKeepsADroppedDefinitionInUse(t *testing.T) {
	applied := func(name, component string) *v1beta1.TraitDefinition {
		return &v1beta1.TraitDefinition{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: oam.SystemDefinitionNamespace,
			Labels: map[string]string{oam.LabelAppName: "addon-example", oam.LabelAppNamespace: oam.SystemDefinitionNamespace,
				oam.LabelAppComponent: component}}}
	}
	gone, fromResources := applied("gone", addonDefinitionsComponentName), applied("from-resources", "resources")
	shop := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "shop", Namespace: "team-a"}, Spec: v1beta1.ApplicationSpec{
		Components: []common.ApplicationComponent{{Name: "c", Type: "webservice", Traits: []common.ApplicationTrait{{Type: "gone"}, {Type: "from-resources"}}}}}}

	res, err := plannedRenderer(t, gone, fromResources, shop).resolveAndRender(context.Background(), api.AddonRequest{Name: "example", SkipVersionValidate: true})
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"always", "gone"}, definitionNames(t, res))
	def := definitionObject(t, res, "gone")
	assert.Equal(t, "TraitDefinition", def.GetKind())
	assert.Equal(t, "true", def.GetLabels()[oam.LabelDefinitionDeprecated])
	assert.Equal(t, "addon:example@1.0.0", def.GetAnnotations()[oam.AnnotationDefinitionDeprecatedBy])
	assert.Empty(t, def.GetResourceVersion(), "applied as an object, not as the stored one")

	res, err = plannedRenderer(t, gone, fromResources).resolveAndRender(context.Background(), api.AddonRequest{Name: "example", SkipVersionValidate: true})
	require.NoError(t, err)
	assert.Equal(t, []string{"always"}, definitionNames(t, res), "unused: collected")
}

// A cached render of an addon without a plan drops a dropped definition it
// kept once no Application uses it.
func TestACachedRenderCollectsADroppedDefinitionOnceUnused(t *testing.T) {
	gone := &v1beta1.TraitDefinition{ObjectMeta: metav1.ObjectMeta{Name: "gone", Namespace: oam.SystemDefinitionNamespace,
		Labels: map[string]string{oam.LabelAppName: "addon-example", oam.LabelAppNamespace: oam.SystemDefinitionNamespace,
			oam.LabelAppComponent: addonDefinitionsComponentName}}}
	shop := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "shop", Namespace: "team-a"}, Spec: v1beta1.ApplicationSpec{
		Components: []common.ApplicationComponent{{Name: "c", Type: "webservice", Traits: []common.ApplicationTrait{{Type: "gone"}}}}}}
	pkg := &pkgaddon.InstallPackage{Meta: pkgaddon.Meta{Name: "example", Version: "2.0.0"}, AppTemplate: &v1beta1.Application{},
		Definitions: []pkgaddon.ElementFile{{Name: "always.yaml", Data: "apiVersion: core.oam.dev/v1beta1\nkind: TraitDefinition\nmetadata:\n  name: always\n"}}}
	cli := fake.NewClientBuilder().WithScheme(velacommon.Scheme).WithObjects(gone, shop).Build()
	r := &rendererImpl{clusterFn: icHub, cli: cli, fetchFn: func(context.Context, api.AddonRequest) (*pkgaddon.InstallPackage, string, error) {
		return pkg, "fixture", nil
	}}
	req := api.AddonRequest{Name: "example", Version: "2.0.0", SkipVersionValidate: true}

	res, err := r.RenderAddon(context.Background(), req)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"always", "gone"}, definitionNames(t, res))

	require.NoError(t, cli.Delete(context.Background(), shop))
	res, err = r.RenderAddon(context.Background(), req)
	require.NoError(t, err)
	assert.Equal(t, []string{"always"}, definitionNames(t, res), "unused: collected")
}

// A dropped definition kept while in use keeps the UI schema the addon
// Application applied for it, which the new version no longer ships, and
// lets it go with the definition.
func TestTheAddonComponentKeepsADroppedDefinitionsSchema(t *testing.T) {
	appliedBy := func(component string) map[string]string {
		return map[string]string{oam.LabelAppName: "addon-example", oam.LabelAppNamespace: oam.SystemDefinitionNamespace,
			oam.LabelAppComponent: component}
	}
	gone := &v1beta1.TraitDefinition{ObjectMeta: metav1.ObjectMeta{Name: "gone", Namespace: oam.SystemDefinitionNamespace,
		Labels: appliedBy(addonDefinitionsComponentName)}}
	schema := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "trait-uischema-gone", Namespace: oam.SystemDefinitionNamespace,
		Labels: appliedBy("addon-schemas"), ResourceVersion: "7"}, Data: map[string]string{velatypes.UISchema: `[{"jsonKey":"replicas"}]`}}
	someoneElses := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "component-uischema-gone", Namespace: oam.SystemDefinitionNamespace}}
	shop := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "shop", Namespace: "team-a"}, Spec: v1beta1.ApplicationSpec{
		Components: []common.ApplicationComponent{{Name: "c", Type: "webservice", Traits: []common.ApplicationTrait{{Type: "gone"}}}}}}
	pkg := &pkgaddon.InstallPackage{Meta: pkgaddon.Meta{Name: "example", Version: "2.0.0"}, AppTemplate: &v1beta1.Application{},
		Definitions: []pkgaddon.ElementFile{{Name: "always.yaml", Data: "apiVersion: core.oam.dev/v1beta1\nkind: TraitDefinition\nmetadata:\n  name: always\n"}},
		DefSchemas:  []pkgaddon.ElementFile{{Name: "trait-uischema-always.yaml", Data: "- jsonKey: image\n"}}}
	render := func(objs ...client.Object) *api.AddonResult {
		r := &rendererImpl{clusterFn: icHub, cli: fake.NewClientBuilder().WithScheme(velacommon.Scheme).WithObjects(objs...).Build(),
			fetchFn: func(context.Context, api.AddonRequest) (*pkgaddon.InstallPackage, string, error) {
				return pkg, "fixture", nil
			}}
		res, err := r.RenderAddon(context.Background(), api.AddonRequest{Name: "example", Version: "2.0.0", SkipVersionValidate: true})
		require.NoError(t, err)
		return res
	}

	res := render(gone, schema, someoneElses, shop)
	assert.ElementsMatch(t, []string{"trait-uischema-always", "trait-uischema-gone"}, icSchemaNames(res))
	kept := componentObject(t, res, "addon-schemas", "trait-uischema-gone")
	assert.Equal(t, "ConfigMap", kept.GetKind())
	data, _, _ := unstructured.NestedString(kept.Object, "data", velatypes.UISchema)
	assert.Equal(t, `[{"jsonKey":"replicas"}]`, data, "kept from the cluster")
	assert.Empty(t, kept.GetResourceVersion(), "applied as an object, not as the stored one")

	assert.Equal(t, []string{"trait-uischema-always"}, icSchemaNames(render(gone, schema, someoneElses)), "unused: collected with its definition")
}

// The addon component and pkg/addon name its definitions component alike.
func TestDefinitionsComponentName(t *testing.T) {
	assert.Equal(t, pkgaddon.DefinitionsComponent, addonDefinitionsComponentName)
}

func definitionObject(t *testing.T, res *api.AddonResult, name string) *unstructured.Unstructured {
	t.Helper()
	return componentObject(t, res, addonDefinitionsComponentName, name)
}

// componentObject is the object named name that component applies.
func componentObject(t *testing.T, res *api.AddonResult, component, name string) *unstructured.Unstructured {
	t.Helper()
	for _, c := range res.Application["spec"].(map[string]interface{})["components"].([]interface{}) {
		comp := c.(map[string]interface{})
		if comp["name"] != component {
			continue
		}
		for _, o := range comp["properties"].(map[string]interface{})["objects"].([]interface{}) {
			u := &unstructured.Unstructured{Object: o.(map[string]interface{})}
			if u.GetName() == name {
				return u
			}
		}
	}
	t.Fatalf("no %s object %s", component, name)
	return nil
}

// Whether a left-out definition is still used is read from the cluster, so
// a cached render follows it.
func TestACachedRenderFollowsDefinitionUse(t *testing.T) {
	installed := &v1beta1.ComponentDefinition{ObjectMeta: metav1.ObjectMeta{Name: "issuer", Namespace: oam.SystemDefinitionNamespace,
		Labels: map[string]string{oam.LabelAppName: "addon-example", oam.LabelAppNamespace: oam.SystemDefinitionNamespace}}}
	shop := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "shop", Namespace: "team-a"}, Spec: v1beta1.ApplicationSpec{
		Components: []common.ApplicationComponent{{Name: "c", Type: "issuer"}}}}
	r := plannedRenderer(t, installed, shop)
	pkgs, err := r.findPackagesFn(context.Background(), nil, nil, nil)
	require.NoError(t, err)
	r.fetchFn = func(context.Context, api.AddonRequest) (*pkgaddon.InstallPackage, string, error) {
		return &pkgs[0].InstallPackage, "fixture", nil
	}
	req := api.AddonRequest{Name: "example", Version: "1.0.0", SkipVersionValidate: true}
	res, err := r.RenderAddon(context.Background(), req)
	require.NoError(t, err)
	assert.Contains(t, definitionNames(t, res), "issuer")

	require.NoError(t, r.cli.Delete(context.Background(), shop))
	res, err = r.RenderAddon(context.Background(), req)
	require.NoError(t, err)
	assert.NotContains(t, definitionNames(t, res), "issuer")
}

// The addon component applies the addon's upgrade rules to the installed
// addon on every request, a cached render too, and records the compared
// version in the plan.
func TestTheAddonComponentChecksUpgradeRules(t *testing.T) {
	c, err := pkgaddon.ParseConditions("rules", `upgrades: {
	defaults: downgrade: "deny"
	breaking: [{name: "v2-api", from: "<2.0.0", to: ">=2.0.0", message: "2.0 renames the API group"}]
}`, "")
	require.NoError(t, err)
	pkg := &pkgaddon.InstallPackage{Meta: pkgaddon.Meta{Name: "rules", Version: "2.0.0", Conditions: c}, AppTemplate: &v1beta1.Application{}}
	cli := fake.NewClientBuilder().WithScheme(velacommon.Scheme).Build()
	r := &rendererImpl{clusterFn: icHub, cli: cli, fetchFn: func(context.Context, api.AddonRequest) (*pkgaddon.InstallPackage, string, error) {
		return pkg, "fixture", nil
	}}
	req := api.AddonRequest{Name: "rules", Version: "2.0.0", SkipVersionValidate: true}

	res, err := r.RenderAddon(context.Background(), req)
	require.NoError(t, err, "a fresh install")
	annotations := res.Application["metadata"].(map[string]interface{})["annotations"].(map[string]interface{})
	assert.Contains(t, annotations[pkgaddon.AnnotationAddonPlan], `"upgradeVersion":"2.0.0"`)

	require.NoError(t, cli.Create(context.Background(), &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{
		Name: "addon-rules", Namespace: oam.SystemDefinitionNamespace,
		Annotations: map[string]string{oam.AnnotationAddonInstalledVersion: "1.4.0"}}}))
	_, err = r.RenderAddon(context.Background(), req)
	var unacked *pkgaddon.UpgradeNeedsAcknowledgementError
	require.True(t, errors.As(err, &unacked), "%v", err)

	req.Acknowledge = []string{"v2-api"}
	_, err = r.RenderAddon(context.Background(), req)
	assert.NoError(t, err)
}

const lineParams = "parameter: {major: *2 | 1 | 2}\n"

const lineDoc = `scenarios: {
	one: {label: "Kit 1", when: parameter.major == 1, example: parameter: major: 1}
	two: {label: "Kit 2", when: parameter.major == 2, example: parameter: major: 2}
}
crates: kit: lines: {v1: {scenario: "one"}, v2: {scenario: "two"}}
`

// kitCrate is a crate with lines v1 and v2, each with a bucket definition.
func kitCrate(t *testing.T) *crate.Crate {
	t.Helper()
	def := []byte("apiVersion: core.oam.dev/v1beta1\nkind: ComponentDefinition\nmetadata:\n  name: bucket\n")
	c, err := crate.ParseCrate(cratesvc.MapFS{
		"_crate.cue":                 []byte("crate: \"kit\"\nversion: \"0.1.0\"\n"),
		"v1/_version.cue":            []byte(`apiVersion: "v1"`),
		"v1/definitions/bucket.yaml": def,
		"v2/_version.cue":            []byte(`apiVersion: "v2"`),
		"v2/definitions/bucket.yaml": def,
	})
	require.NoError(t, err)
	return c
}

// installedKitV1 is line v1's bucket as the crate Application installs it.
func installedKitV1(t *testing.T) client.Object {
	t.Helper()
	app, err := cratesvc.RenderApplication(kitCrate(t), "", nil)
	require.NoError(t, err)
	for _, c := range app["spec"].(map[string]interface{})["components"].([]interface{}) {
		c := c.(map[string]interface{})
		if c["name"] == "kit-v1-defs" {
			return &unstructured.Unstructured{Object: c["properties"].(map[string]interface{})["objects"].([]interface{})[0].(map[string]interface{})}
		}
	}
	t.Fatal("no kit-v1-defs")
	return nil
}

func lineRenderer(t *testing.T, imported bool, objs ...client.Object) *rendererImpl {
	t.Helper()
	c, err := pkgaddon.ParseConditions("kit", lineDoc, lineParams)
	require.NoError(t, err)
	pkg := pkgaddon.InstallPackage{
		Meta:        pkgaddon.Meta{Name: "kit", Version: "2.0.0", Conditions: c},
		Parameters:  lineParams,
		AppTemplate: &v1beta1.Application{},
	}
	if imported {
		pkg.Imports = []pkgaddon.CrateImport{{Crate: "kit", Enabled: true, Version: "0.1.0"}}
	} else {
		pkg.InlineCrates = []*crate.Crate{kitCrate(t)}
	}
	return &rendererImpl{
		cli:       fake.NewClientBuilder().WithScheme(velacommon.Scheme).WithObjects(objs...).Build(),
		clusterFn: func() (crate.Cluster, error) { return crate.Cluster{VelaVersion: "v1.12.0"}, nil },
		findPackagesFn: func(context.Context, client.Client, []string, []string) ([]*pkgaddon.WholeAddonPackage, error) {
			return []*pkgaddon.WholeAddonPackage{{InstallPackage: pkg, RegistryName: "fixture"}}, nil
		},
	}
}

func crateComponentOf(t *testing.T, res *api.AddonResult) map[string]interface{} {
	t.Helper()
	for _, c := range res.Application["spec"].(map[string]interface{})["components"].([]interface{}) {
		c := c.(map[string]interface{})
		if c["type"] == "crate" || c["type"] == "k8s-objects" && c["name"] != "addon-definitions" {
			return c
		}
	}
	t.Fatal("no crate component")
	return nil
}

func kitUser() *v1beta1.Application {
	return &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "shop", Namespace: "team-a"}, Spec: v1beta1.ApplicationSpec{
		Components: []common.ApplicationComponent{{Name: "c", Type: "kit/v1/bucket"}}}}
}

// The addon component keeps an inline crate line its plan leaves out, its
// definitions marked deprecated, while an Application uses it, and leaves
// it out, to be collected, once none does.
func TestTheAddonComponentKeepsADeselectedInlineCrateLineInUse(t *testing.T) {
	res, err := lineRenderer(t, false, installedKitV1(t), kitUser()).resolveAndRender(context.Background(), api.AddonRequest{Name: "kit", SkipVersionValidate: true})
	require.NoError(t, err)
	owned := crateComponentOf(t, res)["properties"].(map[string]interface{})["objects"].([]interface{})[0].(map[string]interface{})
	tiers := map[string]map[string]interface{}{}
	for _, c := range owned["spec"].(map[string]interface{})["components"].([]interface{}) {
		c := c.(map[string]interface{})
		tiers[c["name"].(string)] = c
	}
	require.Contains(t, tiers, "kit-v1-defs")
	require.Contains(t, tiers, "kit-v2-defs")
	def := &unstructured.Unstructured{Object: tiers["kit-v1-defs"]["properties"].(map[string]interface{})["objects"].([]interface{})[0].(map[string]interface{})}
	assert.Equal(t, "true", def.GetLabels()[oam.LabelDefinitionDeprecated])
	assert.Equal(t, "addon:kit@2.0.0", def.GetAnnotations()[oam.AnnotationDefinitionDeprecatedBy])

	res, err = lineRenderer(t, false, installedKitV1(t)).resolveAndRender(context.Background(), api.AddonRequest{Name: "kit", SkipVersionValidate: true})
	require.NoError(t, err)
	owned = crateComponentOf(t, res)["properties"].(map[string]interface{})["objects"].([]interface{})[0].(map[string]interface{})
	var names []string
	for _, c := range owned["spec"].(map[string]interface{})["components"].([]interface{}) {
		names = append(names, c.(map[string]interface{})["name"].(string))
	}
	assert.Equal(t, []string{"kit-v2-defs"}, names, "unused: collected")
}

// The addon component keeps an imported crate line the same way, through
// the crate component's skipLines and deprecatedLines.
func TestTheAddonComponentKeepsADeselectedImportedCrateLineInUse(t *testing.T) {
	res, err := lineRenderer(t, true, installedKitV1(t), kitUser()).resolveAndRender(context.Background(), api.AddonRequest{Name: "kit", SkipVersionValidate: true})
	require.NoError(t, err)
	props := crateComponentOf(t, res)["properties"].(map[string]interface{})
	assert.NotContains(t, props, "skipLines")
	assert.Equal(t, map[string]interface{}{"v1": "addon:kit@2.0.0"}, props["deprecatedLines"])

	res, err = lineRenderer(t, true, installedKitV1(t)).resolveAndRender(context.Background(), api.AddonRequest{Name: "kit", SkipVersionValidate: true})
	require.NoError(t, err)
	props = crateComponentOf(t, res)["properties"].(map[string]interface{})
	assert.Equal(t, []interface{}{"v1"}, props["skipLines"])
	assert.NotContains(t, props, "deprecatedLines")
}

// Whether a left-out crate line is still used is read from the cluster, so
// a cached render follows it.
func TestACachedRenderFollowsCrateLineUse(t *testing.T) {
	shop := kitUser()
	r := lineRenderer(t, false, installedKitV1(t), shop)
	pkgs, err := r.findPackagesFn(context.Background(), nil, nil, nil)
	require.NoError(t, err)
	r.fetchFn = func(context.Context, api.AddonRequest) (*pkgaddon.InstallPackage, string, error) {
		return &pkgs[0].InstallPackage, "fixture", nil
	}
	req := api.AddonRequest{Name: "kit", Version: "2.0.0", SkipVersionValidate: true}
	first, err := r.RenderAddon(context.Background(), req)
	require.NoError(t, err)

	require.NoError(t, r.cli.Delete(context.Background(), shop))
	second, err := r.RenderAddon(context.Background(), req)
	require.NoError(t, err)
	assert.NotSame(t, first, second, "the line is no longer used: rendered again")
}

// switchedOffKitRenderer renders an addon without a plan whose inline crate
// kit switches its own line v1 off, so only use keeps it.
func switchedOffKitRenderer(t *testing.T, objs ...client.Object) *rendererImpl {
	t.Helper()
	def := []byte("apiVersion: core.oam.dev/v1beta1\nkind: ComponentDefinition\nmetadata:\n  name: bucket\n")
	c, err := crate.ParseCrate(cratesvc.MapFS{
		"_crate.cue":                 []byte("crate: \"kit\"\nversion: \"0.2.0\"\n"),
		"v1/_version.cue":            []byte("apiVersion: \"v1\"\nenabled: false\n"),
		"v1/definitions/bucket.yaml": def,
		"v2/_version.cue":            []byte(`apiVersion: "v2"`),
		"v2/definitions/bucket.yaml": def,
	})
	require.NoError(t, err)
	pkg := &pkgaddon.InstallPackage{Meta: pkgaddon.Meta{Name: "kit", Version: "2.0.0"}, AppTemplate: &v1beta1.Application{},
		InlineCrates: []*crate.Crate{c}}
	return &rendererImpl{
		cli:       fake.NewClientBuilder().WithScheme(velacommon.Scheme).WithObjects(objs...).Build(),
		clusterFn: func() (crate.Cluster, error) { return crate.Cluster{VelaVersion: "v1.12.0"}, nil },
		fetchFn: func(context.Context, api.AddonRequest) (*pkgaddon.InstallPackage, string, error) {
			return pkg, "fixture", nil
		},
	}
}

// ownedTiers are the components of the crate Application res renders.
func ownedTiers(t *testing.T, res *api.AddonResult) []string {
	t.Helper()
	owned := crateComponentOf(t, res)["properties"].(map[string]interface{})["objects"].([]interface{})[0].(map[string]interface{})
	var names []string
	for _, c := range owned["spec"].(map[string]interface{})["components"].([]interface{}) {
		names = append(names, c.(map[string]interface{})["name"].(string))
	}
	return names
}

// A line an inline crate switches off itself is kept while an Application
// uses it, so a cached render of an addon without a plan follows its use.
func TestACachedRenderFollowsUseOfALineTheCrateSwitchesOff(t *testing.T) {
	shop := kitUser()
	r := switchedOffKitRenderer(t, installedKitV1(t), shop)
	req := api.AddonRequest{Name: "kit", Version: "2.0.0", SkipVersionValidate: true}
	first, err := r.RenderAddon(context.Background(), req)
	require.NoError(t, err)
	assert.Equal(t, []string{"kit-v1-defs", "kit-v2-defs"}, ownedTiers(t, first), "used: kept")
	again, err := r.RenderAddon(context.Background(), req)
	require.NoError(t, err)
	assert.Same(t, first, again, "nothing changed: served from the cache")

	require.NoError(t, r.cli.Delete(context.Background(), shop))
	second, err := r.RenderAddon(context.Background(), req)
	require.NoError(t, err)
	assert.Equal(t, []string{"kit-v2-defs"}, ownedTiers(t, second), "unused: collected")
}

// An addon component installed when its crate component took the crate's
// own name keeps that component, and so the crate Application it holds; a
// fresh install names it after the crate Application.
func TestTheAddonComponentKeepsTheInstalledCrateComponent(t *testing.T) {
	installed := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "addon-kit", Namespace: oam.SystemDefinitionNamespace}, Spec: v1beta1.ApplicationSpec{
		Components: []common.ApplicationComponent{{Name: "kit", Type: "k8s-objects", Properties: &runtime.RawExtension{Raw: []byte(
			`{"objects":[{"apiVersion":"core.oam.dev/v1beta1","kind":"Application","metadata":{"name":"crate-kit","labels":{"definition.oam.dev/crate":"kit"}}}]}`)}}}}}
	res, err := lineRenderer(t, false, installed).resolveAndRender(context.Background(), api.AddonRequest{Name: "kit", SkipVersionValidate: true})
	require.NoError(t, err)
	assert.Equal(t, "kit", crateComponentOf(t, res)["name"])

	res, err = lineRenderer(t, false).resolveAndRender(context.Background(), api.AddonRequest{Name: "kit", SkipVersionValidate: true})
	require.NoError(t, err)
	assert.Equal(t, "crate-kit", crateComponentOf(t, res)["name"])
}

const memberDoc = `scenarios: one: {label: "Kit 1", when: parameter.major == 1, example: parameter: major: 1}
definitions: [{name: "kit/v1/queue", scenario: "one"}]
`

// memberRenderer renders an addon whose inline crate kit has line v1 with a
// bucket and a queue, and whose plan leaves out the queue.
func memberRenderer(t *testing.T, objs ...client.Object) *rendererImpl {
	t.Helper()
	def := "apiVersion: core.oam.dev/v1beta1\nkind: ComponentDefinition\nmetadata:\n  name: %s\n"
	c, err := crate.ParseCrate(cratesvc.MapFS{
		"_crate.cue":                 []byte("crate: \"kit\"\nversion: \"0.1.0\"\n"),
		"v1/_version.cue":            []byte(`apiVersion: "v1"`),
		"v1/definitions/bucket.yaml": []byte(fmt.Sprintf(def, "bucket")),
		"v1/definitions/queue.yaml":  []byte(fmt.Sprintf(def, "queue")),
	})
	require.NoError(t, err)
	conds, err := pkgaddon.ParseConditions("kit", memberDoc, lineParams)
	require.NoError(t, err)
	pkg := pkgaddon.InstallPackage{
		Meta:         pkgaddon.Meta{Name: "kit", Version: "2.0.0", Conditions: conds},
		Parameters:   lineParams,
		AppTemplate:  &v1beta1.Application{},
		InlineCrates: []*crate.Crate{c},
	}
	return &rendererImpl{
		cli:       fake.NewClientBuilder().WithScheme(velacommon.Scheme).WithObjects(objs...).Build(),
		clusterFn: func() (crate.Cluster, error) { return crate.Cluster{VelaVersion: "v1.12.0"}, nil },
		findPackagesFn: func(context.Context, client.Client, []string, []string) ([]*pkgaddon.WholeAddonPackage, error) {
			return []*pkgaddon.WholeAddonPackage{{InstallPackage: pkg, RegistryName: "fixture"}}, nil
		},
	}
}

// installedKitQueue is line v1's queue as the crate Application installs it.
func installedKitQueue(t *testing.T) client.Object {
	t.Helper()
	r := memberRenderer(t)
	pkgs, err := r.findPackagesFn(context.Background(), nil, nil, nil)
	require.NoError(t, err)
	app, err := cratesvc.RenderApplication(pkgs[0].InlineCrates[0], "", nil)
	require.NoError(t, err)
	for _, c := range app["spec"].(map[string]interface{})["components"].([]interface{}) {
		for _, o := range c.(map[string]interface{})["properties"].(map[string]interface{})["objects"].([]interface{}) {
			if u := (&unstructured.Unstructured{Object: o.(map[string]interface{})}); u.GetName() == "kit-v1-queue" {
				return u
			}
		}
	}
	t.Fatal("no kit-v1-queue")
	return nil
}

func queueUser() *v1beta1.Application {
	return &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "shop", Namespace: "team-a"}, Spec: v1beta1.ApplicationSpec{
		Components: []common.ApplicationComponent{{Name: "c", Type: "kit/v1/queue"}}}}
}

// renderedKitV1 is what the rendered crate Application installs of line v1,
// by name, each with its deprecated label.
func renderedKitV1(t *testing.T, res *api.AddonResult) map[string]string {
	t.Helper()
	owned := crateComponentOf(t, res)["properties"].(map[string]interface{})["objects"].([]interface{})[0].(map[string]interface{})
	out := map[string]string{}
	for _, c := range owned["spec"].(map[string]interface{})["components"].([]interface{}) {
		c := c.(map[string]interface{})
		if c["name"] != "kit-v1-defs" {
			continue
		}
		for _, o := range c["properties"].(map[string]interface{})["objects"].([]interface{}) {
			u := &unstructured.Unstructured{Object: o.(map[string]interface{})}
			out[u.GetName()] = u.GetLabels()[oam.LabelDefinitionDeprecated]
		}
	}
	return out
}

// The addon component keeps an inline crate member its plan leaves out of a
// line it keeps, marked deprecated, while an Application uses it, and leaves
// it out, to be collected, once none does.
func TestTheAddonComponentKeepsADeselectedInlineCrateMemberInUse(t *testing.T) {
	res, err := memberRenderer(t, installedKitQueue(t), queueUser()).resolveAndRender(context.Background(), api.AddonRequest{Name: "kit", SkipVersionValidate: true})
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"kit-v1-bucket": "", "kit-v1-queue": "true"}, renderedKitV1(t, res))

	res, err = memberRenderer(t, installedKitQueue(t)).resolveAndRender(context.Background(), api.AddonRequest{Name: "kit", SkipVersionValidate: true})
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"kit-v1-bucket": ""}, renderedKitV1(t, res), "unused: collected")
}

// Whether a left-out crate member is still used is read from the cluster,
// so a cached render follows it.
func TestACachedRenderFollowsCrateMemberUse(t *testing.T) {
	shop := queueUser()
	r := memberRenderer(t, installedKitQueue(t), shop)
	pkgs, err := r.findPackagesFn(context.Background(), nil, nil, nil)
	require.NoError(t, err)
	r.fetchFn = func(context.Context, api.AddonRequest) (*pkgaddon.InstallPackage, string, error) {
		return &pkgs[0].InstallPackage, "fixture", nil
	}
	req := api.AddonRequest{Name: "kit", Version: "2.0.0", SkipVersionValidate: true}
	first, err := r.RenderAddon(context.Background(), req)
	require.NoError(t, err)
	again, err := r.RenderAddon(context.Background(), req)
	require.NoError(t, err)
	assert.Same(t, first, again, "nothing changed: served from the cache")

	require.NoError(t, r.cli.Delete(context.Background(), shop))
	second, err := r.RenderAddon(context.Background(), req)
	require.NoError(t, err)
	assert.NotSame(t, first, second, "the member is no longer used: rendered again")
	assert.Equal(t, map[string]string{"kit-v1-bucket": ""}, renderedKitV1(t, second))
}

// One request reads what the cluster holds of each inline crate once, shared
// by its cache check and its render.
func TestARenderReadsEachInlineCrateOnce(t *testing.T) {
	r := switchedOffKitRenderer(t, installedKitV1(t), kitUser())
	reads := 0
	r.cli = interceptor.NewClient(r.cli.(client.WithWatch), interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			// Type resolution reads it typed, to check who applied a
			// definition; the render reads it unstructured.
			if _, ok := obj.(*unstructured.Unstructured); ok && key.Name == "crate-kit" {
				reads++
			}
			return c.Get(ctx, key, obj, opts...)
		},
	})
	req := api.AddonRequest{Name: "kit", Version: "2.0.0", SkipVersionValidate: true}
	_, err := r.RenderAddon(context.Background(), req)
	require.NoError(t, err)
	assert.Equal(t, 1, reads, "a miss: the cache check and the render share one read")

	reads = 0
	_, err = r.RenderAddon(context.Background(), req)
	require.NoError(t, err)
	assert.Equal(t, 1, reads, "a hit: the cache check reads it once")
}
