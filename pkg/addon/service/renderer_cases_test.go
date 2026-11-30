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
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	pkgaddon "github.com/oam-dev/kubevela/pkg/addon"
	"github.com/oam-dev/kubevela/pkg/addon/service/api"
	"github.com/oam-dev/kubevela/pkg/crate"
	cratesvc "github.com/oam-dev/kubevela/pkg/crate/service"
	"github.com/oam-dev/kubevela/pkg/oam"
	velacommon "github.com/oam-dev/kubevela/pkg/utils/common"
)

var errICBoom = errors.New("boom")

func icClient(funcs interceptor.Funcs, objs ...client.Object) client.Client {
	return fake.NewClientBuilder().WithScheme(velacommon.Scheme).WithObjects(objs...).WithInterceptorFuncs(funcs).Build()
}

// icFixed renders pkg from registry "fixture" with no registry I/O.
func icFixed(cli client.Client, pkg *pkgaddon.InstallPackage) *rendererImpl {
	return &rendererImpl{clusterFn: icHub, cli: cli, fetchFn: func(context.Context, api.AddonRequest) (*pkgaddon.InstallPackage, string, error) {
		return pkg, "fixture", nil
	}}
}

func icConditioned(t *testing.T, name, version, doc, params string) *pkgaddon.InstallPackage {
	t.Helper()
	c, err := pkgaddon.ParseConditions(name, doc, params)
	require.NoError(t, err)
	return &pkgaddon.InstallPackage{Meta: pkgaddon.Meta{Name: name, Version: version, Conditions: c}, Parameters: params, AppTemplate: &v1beta1.Application{}}
}

// icPlanned is the plannedRenderer fixture as a package.
func icPlanned(t *testing.T) *pkgaddon.InstallPackage {
	t.Helper()
	pkgs, err := plannedRenderer(t).findPackagesFn(context.Background(), nil, nil, nil)
	require.NoError(t, err)
	return &pkgs[0].InstallPackage
}

func icInlineCrate(t *testing.T, crateCUE string) *crate.Crate {
	t.Helper()
	c, err := crate.ParseCrate(cratesvc.MapFS{
		"_crate.cue":                 []byte(crateCUE),
		"v1/_version.cue":            []byte(`apiVersion: "v1"`),
		"v1/definitions/bucket.yaml": []byte("apiVersion: core.oam.dev/v1beta1\nkind: ComponentDefinition\nmetadata:\n  name: bucket\n"),
	})
	require.NoError(t, err)
	return c
}

func icUsedIssuer() []client.Object {
	return []client.Object{
		&v1beta1.ComponentDefinition{ObjectMeta: metav1.ObjectMeta{Name: "issuer", Namespace: oam.SystemDefinitionNamespace,
			Labels: map[string]string{oam.LabelAppName: "addon-example", oam.LabelAppNamespace: oam.SystemDefinitionNamespace}}},
		&v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "shop", Namespace: "team-a"}, Spec: v1beta1.ApplicationSpec{
			Components: []common.ApplicationComponent{{Name: "c", Type: "issuer"}}}},
	}
}

func icSchemaNames(res *api.AddonResult) []string {
	var names []string
	for _, c := range res.Application["spec"].(map[string]interface{})["components"].([]interface{}) {
		comp := c.(map[string]interface{})
		if comp["name"] != "addon-schemas" {
			continue
		}
		for _, o := range comp["properties"].(map[string]interface{})["objects"].([]interface{}) {
			names = append(names, (&unstructured.Unstructured{Object: o.(map[string]interface{})}).GetName())
		}
	}
	return names
}

// A failed resolve is returned and not cached, so the next request resolves again.
func TestICRenderAddonDoesNotCacheAFailedResolve(t *testing.T) {
	calls := 0
	r := &rendererImpl{clusterFn: icHub, resolveFn: func(context.Context, api.AddonRequest) (*api.AddonResult, error) {
		calls++
		return nil, errICBoom
	}}
	req := api.AddonRequest{Name: "example", Version: "1.0.0"}
	for i := 0; i < 2; i++ {
		_, err := r.RenderAddon(context.Background(), req)
		assert.True(t, errors.Is(err, errICBoom), "%v", err)
	}
	assert.Equal(t, 2, calls)
}

// A render that fails after the cluster facts were read is returned as it is.
func TestICRenderAddonReportsAFailedRender(t *testing.T) {
	pkg := &pkgaddon.InstallPackage{Meta: pkgaddon.Meta{Name: "kit", Version: "1.0.0"}, AppTemplate: &v1beta1.Application{},
		Definitions: []pkgaddon.ElementFile{{Name: "broken.yaml", Data: "{"}}}
	_, err := icFixed(icClient(interceptor.Funcs{}), pkg).RenderAddon(context.Background(), api.AddonRequest{Name: "kit", Version: "1.0.0", SkipVersionValidate: true})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "render definition file broken.yaml")
}

func TestICClusterFacts(t *testing.T) {
	ctx := context.Background()

	t.Run("an addon that reads nothing else from the cluster has the installed version and the hub", func(t *testing.T) {
		pkg := &pkgaddon.InstallPackage{Meta: pkgaddon.Meta{Name: "kit", Version: "1.0.0"},
			InlineCrates: []*crate.Crate{icInlineCrate(t, "crate: \"kit\"\nversion: \"0.1.0\"\n")}}
		reads := 0
		r := &rendererImpl{cli: icClient(interceptor.Funcs{}), clusterFn: func() (crate.Cluster, error) {
			reads++
			return icHub()
		}}
		facts, err := r.clusterFacts(ctx, api.AddonRequest{Name: "kit"}, pkg)
		require.NoError(t, err)
		assert.NotEmpty(t, facts)
		assert.Equal(t, 1, reads, "a crate with no conditions or requirements does not read the hub itself")
	})
	t.Run("arguments the addon refuses", func(t *testing.T) {
		r := &rendererImpl{clusterFn: icHub, cli: icClient(interceptor.Funcs{})}
		_, err := r.clusterFacts(ctx, api.AddonRequest{Name: "example", Properties: map[string]interface{}{"installWith": "helm"}}, icPlanned(t))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "parameter installWith")
	})
	t.Run("definitions that do not render", func(t *testing.T) {
		pkg := icConditioned(t, "rules", "1.0.0", `upgrades: defaults: downgrade: "deny"`, "")
		pkg.Definitions = []pkgaddon.ElementFile{{Name: "broken.yaml", Data: "{"}}
		r := &rendererImpl{clusterFn: icHub, cli: icClient(interceptor.Funcs{}), config: &rest.Config{Host: "https://example.invalid"}}
		_, err := r.clusterFacts(ctx, api.AddonRequest{Name: "rules"}, pkg)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "render definition file broken.yaml")
	})
	t.Run("definition use that cannot be read", func(t *testing.T) {
		r := &rendererImpl{clusterFn: icHub, cli: icClient(interceptor.Funcs{Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if _, app := obj.(*v1beta1.Application); app {
				return c.Get(ctx, key, obj, opts...)
			}
			return errICBoom
		}}), config: &rest.Config{Host: "https://example.invalid"}}
		_, err := r.clusterFacts(ctx, api.AddonRequest{Name: "example"}, icPlanned(t))
		require.Error(t, err)
		assert.Equal(t, "read definition issuer: boom", err.Error())
	})
	t.Run("a hub that cannot be read", func(t *testing.T) {
		pkg := &pkgaddon.InstallPackage{Meta: pkgaddon.Meta{Name: "kit", Version: "1.0.0"},
			InlineCrates: []*crate.Crate{icInlineCrate(t, "crate: \"kit\"\nversion: \"0.1.0\"\nsystem: apis: [{group: \"x.io\", kind: \"Thing\"}]\n")}}
		r := &rendererImpl{cli: icClient(interceptor.Funcs{}), clusterFn: func() (crate.Cluster, error) { return crate.Cluster{}, errICBoom }}
		_, err := r.clusterFacts(ctx, api.AddonRequest{Name: "kit"}, pkg)
		assert.True(t, errors.Is(err, errICBoom), "%v", err)
	})
}

func TestICHubClusterReadsTheHub(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path != "/version" {
			http.NotFound(w, req)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"major":"1","minor":"30","gitVersion":"v1.30.4"}`))
	}))
	t.Cleanup(srv.Close)
	r := &rendererImpl{config: &rest.Config{Host: srv.URL}}
	cluster, err := r.hubCluster()
	require.NoError(t, err)
	assert.Equal(t, "v1.30.4", cluster.KubernetesVersion.GitVersion)
	assert.Equal(t, 30, cluster.KubernetesVersion.Minor)
}

func TestICFetchPackageFailures(t *testing.T) {
	ctx := context.Background()

	t.Run("registries that cannot be read", func(t *testing.T) {
		r := &rendererImpl{clusterFn: icHub, cli: icClient(interceptor.Funcs{Get: func(context.Context, client.WithWatch, client.ObjectKey, client.Object, ...client.GetOption) error {
			return errICBoom
		}})}
		_, _, err := r.fetchPackage(ctx, api.AddonRequest{Name: "example"})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "read the addon registries")
	})
	t.Run("a pinned version no registry has", func(t *testing.T) {
		r := &rendererImpl{clusterFn: icHub, cli: icClient(interceptor.Funcs{}),
			fetchExactFn: func(context.Context, string, string, string) (*pkgaddon.InstallPackage, error) {
				return nil, pkgaddon.ErrNotExist
			}}
		_, _, err := r.fetchPackage(ctx, api.AddonRequest{Name: "example", Version: "9.9.9", Registry: "fixture"})
		require.Error(t, err)
		assert.True(t, errors.Is(err, pkgaddon.ErrNotExist), "%v", err)
		assert.Contains(t, err.Error(), `addon "example" version "9.9.9" not found`)
	})
	t.Run("a latest version no registry has", func(t *testing.T) {
		r := &rendererImpl{clusterFn: icHub, cli: icClient(interceptor.Funcs{}),
			findPackagesFn: func(context.Context, client.Client, []string, []string) ([]*pkgaddon.WholeAddonPackage, error) {
				return nil, nil
			}}
		_, _, err := r.fetchPackage(ctx, api.AddonRequest{Name: "example", Registry: "fixture"})
		require.Error(t, err)
		assert.Equal(t, `addon "example" not found in registries [fixture]`, err.Error())
	})
}

func TestICRenderPackageRefusesBadArguments(t *testing.T) {
	_, err := plannedRenderer(t).resolveAndRender(context.Background(), api.AddonRequest{
		Name: "example", SkipVersionValidate: true, Properties: map[string]interface{}{"installWith": "helm"}})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "parameter installWith")
}

// A refused upgrade is reported by the render itself, not only on a cache hit.
func TestICRenderPackageRefusesAnUpgradeTheRulesDeny(t *testing.T) {
	pkg := icConditioned(t, "rules", "1.0.0", `upgrades: defaults: downgrade: "deny"`, "")
	installed := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "addon-rules", Namespace: oam.SystemDefinitionNamespace,
		Labels: map[string]string{oam.LabelAddonVersion: "2.0.0"}}}
	r := &rendererImpl{clusterFn: icHub, cli: icClient(interceptor.Funcs{}, installed)}
	_, err := r.renderPackage(context.Background(), api.AddonRequest{Name: "rules", SkipVersionValidate: true}, pkg, "fixture")
	var refused *pkgaddon.UpgradeRefusedError
	require.True(t, errors.As(err, &refused), "%v", err)
	assert.Equal(t, "addon rules cannot upgrade from 2.0.0 to 1.0.0: a downgrade is not allowed", err.Error())
}

// An upgrade whose installed version is not recorded renders, comparing the
// version it installs.
func TestICRenderGoesAheadWhenTheInstalledVersionIsNotRecorded(t *testing.T) {
	pkg := icConditioned(t, "rules", "3.0.0", "upgrades: {version: parameter.version, defaults: major: \"deny\"}\n", "parameter: {version: *\"1.20.0\" | string}\n")
	installed := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "addon-rules", Namespace: oam.SystemDefinitionNamespace}}
	r := &rendererImpl{clusterFn: icHub, cli: icClient(interceptor.Funcs{}, installed)}
	res, err := r.renderPackage(context.Background(), api.AddonRequest{Name: "rules", SkipVersionValidate: true}, pkg, "fixture")
	require.NoError(t, err)
	annotations := res.Application["metadata"].(map[string]interface{})["annotations"].(map[string]interface{})
	assert.Contains(t, annotations[pkgaddon.AnnotationAddonPlan], `"upgradeVersion":"1.20.0"`)
}

func TestICValidateSystemRequirementsChecksThePlan(t *testing.T) {
	pkg := icConditioned(t, "gitops", "1.0.0", `scenarios: argo: {label: "Installed with Argo CD", when: parameter.installWith == "argo", example: parameter: installWith: "argo"}
system: {
	apis: argocd: {group: "argoproj.io", kind: "Application"}
	conditional: [{api: "argocd", scenario: "argo"}]
}`, "parameter: {installWith: *\"vela\" | \"argo\"}\n")
	planned, err := pkgaddon.PlanFor(context.Background(), meta.NewDefaultRESTMapper(nil), pkg, map[string]interface{}{"installWith": "argo"}, nil)
	require.NoError(t, err)
	r := &rendererImpl{clusterFn: icHub, cli: icClient(interceptor.Funcs{}), config: &rest.Config{Host: "https://example.invalid"}}

	err = r.validateSystemRequirements(context.Background(), "gitops", planned)
	require.Error(t, err)
	assert.Equal(t, "addon gitops requires API argocd (Application.argoproj.io) for Installed with Argo CD; the cluster does not serve it", err.Error())
}

// A definition kept deprecated while in use keeps its UI schema; the schema
// of one collected goes with it.
func TestICKeptDefinitionKeepsItsSchema(t *testing.T) {
	withSchemas := func(t *testing.T, objs ...client.Object) *rendererImpl {
		r := plannedRenderer(t, objs...)
		pkg := icPlanned(t)
		pkg.DefSchemas = []pkgaddon.ElementFile{
			{Name: "component-uischema-issuer.yaml", Data: "- jsonKey: name\n"},
			{Name: "trait-uischema-always.yaml", Data: "- jsonKey: replicas\n"},
		}
		r.findPackagesFn = func(context.Context, client.Client, []string, []string) ([]*pkgaddon.WholeAddonPackage, error) {
			return []*pkgaddon.WholeAddonPackage{{InstallPackage: *pkg, RegistryName: "fixture"}}, nil
		}
		return r
	}

	res, err := withSchemas(t, icUsedIssuer()...).resolveAndRender(context.Background(), api.AddonRequest{Name: "example", SkipVersionValidate: true})
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"component-uischema-issuer", "trait-uischema-always"}, icSchemaNames(res))

	res, err = withSchemas(t).resolveAndRender(context.Background(), api.AddonRequest{Name: "example", SkipVersionValidate: true})
	require.NoError(t, err)
	assert.Equal(t, []string{"trait-uischema-always"}, icSchemaNames(res))
}

func TestICKeptSchemasRefusesASchemaThatDoesNotRender(t *testing.T) {
	pkg := &pkgaddon.InstallPackage{DefSchemas: []pkgaddon.ElementFile{{Name: "component-uischema-issuer.yaml", Data: "key: [\n"}}}
	_, err := keptSchemas(pkg, nil, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "render uiSchema file component-uischema-issuer.yaml")
}
