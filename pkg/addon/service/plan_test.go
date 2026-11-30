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
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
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
	return &rendererImpl{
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

// A cached render is reused while what it read from the cluster holds, and
// redone from the cached package, without a registry read, once it changes.
func TestACachedRenderFollowsTheCluster(t *testing.T) {
	c, err := pkgaddon.ParseConditions("gw", `scenarios: "no-gateway": {label: "if the cluster has no Gateway API", hidden: true, when: !system.apis.gateway, example: {}}
system: apis: gateway: {group: "gateway.networking.k8s.io", kind: "Gateway"}
definitions: [{name: "route", scenario: "no-gateway"}]`, "")
	require.NoError(t, err)
	pkg := &pkgaddon.InstallPackage{
		Meta:        pkgaddon.Meta{Name: "gw", Version: "1.0.0", Conditions: c},
		AppTemplate: &v1beta1.Application{},
		Definitions: []pkgaddon.ElementFile{{Name: "route.yaml", Data: "apiVersion: core.oam.dev/v1beta1\nkind: TraitDefinition\nmetadata:\n  name: route\n"}},
	}
	mapper := meta.NewDefaultRESTMapper([]schema.GroupVersion{{Group: "gateway.networking.k8s.io", Version: "v1"}})
	fetches := 0
	r := &rendererImpl{
		cli: fake.NewClientBuilder().WithScheme(velacommon.Scheme).WithRESTMapper(mapper).Build(),
		fetchFn: func(context.Context, api.AddonRequest) (*pkgaddon.InstallPackage, string, error) {
			fetches++
			return pkg, "fixture", nil
		},
	}
	req := api.AddonRequest{Name: "gw", Version: "1.0.0", SkipVersionValidate: true}

	res, err := r.RenderAddon(context.Background(), req)
	require.NoError(t, err)
	assert.Equal(t, []string{"route"}, definitionNames(t, res))
	again, err := r.RenderAddon(context.Background(), req)
	require.NoError(t, err)
	assert.Same(t, res, again, "nothing changed: the cached render")

	mapper.Add(schema.GroupVersionKind{Group: "gateway.networking.k8s.io", Version: "v1", Kind: "Gateway"}, meta.RESTScopeNamespace)
	res, err = r.RenderAddon(context.Background(), req)
	require.NoError(t, err)
	assert.Empty(t, definitionNames(t, res), "Gateway API is served now")
	assert.Equal(t, 1, fetches, "the registry is read once")
}

// An inline crate's requirements are re-checked on a cache hit, so a
// cluster that stops meeting them stops the cached render.
func TestACachedRenderRechecksCrateRequirements(t *testing.T) {
	inline, err := crate.ParseCrate(cratesvc.MapFS{
		"_crate.cue":                 []byte("crate: \"kit\"\nversion: \"0.1.0\"\nsystem: apis: [{group: \"x.io\", kind: \"Thing\"}]\n"),
		"v1/_version.cue":            []byte(`apiVersion: "v1"`),
		"v1/definitions/bucket.yaml": []byte("apiVersion: core.oam.dev/v1beta1\nkind: ComponentDefinition\nmetadata:\n  name: bucket\n"),
	})
	require.NoError(t, err)
	pkg := &pkgaddon.InstallPackage{Meta: pkgaddon.Meta{Name: "kit", Version: "1.0.0"}, AppTemplate: &v1beta1.Application{}, InlineCrates: []*crate.Crate{inline}}
	mapper := meta.NewDefaultRESTMapper([]schema.GroupVersion{{Group: "x.io", Version: "v1"}})
	mapper.Add(schema.GroupVersionKind{Group: "x.io", Version: "v1", Kind: "Thing"}, meta.RESTScopeNamespace)
	served := true
	r := &rendererImpl{
		cli:       fake.NewClientBuilder().WithScheme(velacommon.Scheme).WithRESTMapper(apiSwitch{mapper, &served}).Build(),
		clusterFn: func() (crate.Cluster, error) { return crate.Cluster{VelaVersion: "v1.12.0"}, nil },
		fetchFn: func(context.Context, api.AddonRequest) (*pkgaddon.InstallPackage, string, error) {
			return pkg, "fixture", nil
		},
	}
	req := api.AddonRequest{Name: "kit", Version: "1.0.0", SkipVersionValidate: true}

	_, err = r.RenderAddon(context.Background(), req)
	require.NoError(t, err)
	served = false
	_, err = r.RenderAddon(context.Background(), req)
	require.Error(t, err)
	assert.True(t, errors.Is(err, crate.ErrRequirementNotMet))
}

// apiSwitch serves its mapper's kinds while *on.
type apiSwitch struct {
	meta.RESTMapper
	on *bool
}

func (a apiSwitch) RESTMapping(gk schema.GroupKind, versions ...string) (*meta.RESTMapping, error) {
	if !*a.on {
		return nil, &meta.NoKindMatchError{GroupKind: gk}
	}
	return a.RESTMapper.RESTMapping(gk, versions...)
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
	assert.Equal(t, "example@1.0.0", issuer.GetAnnotations()[oam.AnnotationAddonDeprecatedBy])

	res, err = plannedRenderer(t, installed).resolveAndRender(context.Background(), api.AddonRequest{Name: "example", SkipVersionValidate: true})
	require.NoError(t, err)
	assert.Equal(t, []string{"always"}, definitionNames(t, res), "unused: collected")
}

func definitionObject(t *testing.T, res *api.AddonResult, name string) *unstructured.Unstructured {
	t.Helper()
	for _, c := range res.Application["spec"].(map[string]interface{})["components"].([]interface{}) {
		comp := c.(map[string]interface{})
		if comp["name"] != "addon-definitions" {
			continue
		}
		for _, o := range comp["properties"].(map[string]interface{})["objects"].([]interface{}) {
			u := &unstructured.Unstructured{Object: o.(map[string]interface{})}
			if u.GetName() == name {
				return u
			}
		}
	}
	t.Fatalf("no definition %s", name)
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
	r := &rendererImpl{cli: cli, fetchFn: func(context.Context, api.AddonRequest) (*pkgaddon.InstallPackage, string, error) {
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
