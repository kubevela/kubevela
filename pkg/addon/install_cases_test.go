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
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	velatypes "github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/crate"
	crateservice "github.com/oam-dev/kubevela/pkg/crate/service"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/utils/apply"
	httpoption "github.com/oam-dev/kubevela/pkg/utils/common"
)

var errICBoom = errors.New("boom")

// icClient is a fake hub with the given interceptors.
func icClient(funcs interceptor.Funcs, objs ...client.Object) client.Client {
	return fake.NewClientBuilder().WithScheme(httpoption.Scheme).WithRESTMapper(mapperServing()).
		WithObjects(objs...).WithInterceptorFuncs(funcs).Build()
}

// icInstaller is an installer against cli that records what it applies.
func icInstaller(cli client.Client, args map[string]interface{}, opts ...InstallOption) *Installer {
	var events []string
	h := NewAddonInstaller(context.Background(), cli, nil, recordingApplicator{&events}, nil, &Registry{Name: "r"}, args, nil, nil, opts...)
	return &h
}

type icFailingApplicator struct{}

func (icFailingApplicator) Apply(context.Context, client.Object, ...apply.ApplyOption) error {
	return errICBoom
}

// icOSSServer serves an OSS bucket listing over files, keyed by object path.
func icOSSServer(t *testing.T, files map[string]string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if strings.Contains(req.URL.RawQuery, "prefix") {
			prefix := req.URL.Query().Get("prefix")
			res := ListBucketResult{}
			for k, v := range files {
				if strings.HasPrefix(k, prefix) {
					res.Files = append(res.Files, File{Name: k, Size: len(v)})
					res.Count++
				}
			}
			data, err := xml.Marshal(res)
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			_, _ = w.Write(data)
			return
		}
		if content, ok := files[strings.TrimPrefix(req.URL.Path, "/")]; ok {
			_, _ = w.Write([]byte(content))
			return
		}
		http.NotFound(w, req)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func icAddonFiles(name, metadata string, extra map[string]string) map[string]string {
	files := map[string]string{
		name + "/metadata.yaml": metadata,
		name + "/template.yaml": "apiVersion: core.oam.dev/v1beta1\nkind: Application\nmetadata:\n  name: addon-" + name + "\n  namespace: vela-system\nspec:\n  components: []\n",
	}
	for k, v := range extra {
		files[name+"/"+k] = v
	}
	return files
}

// icDependencyInstaller installs parent's dependencies from an OSS registry
// serving files.
func icDependencyInstaller(t *testing.T, files map[string]string, cache *Cache) (*Installer, client.Client) {
	t.Helper()
	srv := icOSSServer(t, files)
	reg := &Registry{Name: "primary", OSS: &OSSAddonSource{Endpoint: srv.URL}}
	cli := fake.NewClientBuilder().WithScheme(httpoption.Scheme).Build()
	require.NoError(t, NewRegistryDataStore(cli).AddRegistry(context.Background(), *reg))
	if cache == nil {
		cache = NewCache(nil)
	}
	h := NewAddonInstaller(context.Background(), cli, nil, apply.NewAPIApplicator(cli), nil, reg, nil, cache, nil)
	return &h, cli
}

func icParent(deps ...string) *InstallPackage {
	pkg := &InstallPackage{Meta: Meta{Name: "parent", Version: "1.0.0"}}
	for _, d := range deps {
		pkg.Dependencies = append(pkg.Dependencies, &Dependency{Name: d})
	}
	return pkg
}

// icConditioned is an addon whose plan reads metadata.cue doc against params.
func icConditioned(t *testing.T, name, version, doc, params string) *InstallPackage {
	t.Helper()
	c, err := ParseConditions(name, doc, params)
	require.NoError(t, err)
	return &InstallPackage{Meta: Meta{Name: name, Version: version, Conditions: c}, Parameters: params, AppTemplate: &v1beta1.Application{}}
}

func icCrate(t *testing.T, crateCUE string) *crate.Crate {
	t.Helper()
	c, err := crate.ParseCrate(crateservice.MapFS{
		"_crate.cue":                 []byte(crateCUE),
		"v1/_version.cue":            []byte(`apiVersion: "v1"`),
		"v1/definitions/bucket.yaml": []byte("apiVersion: core.oam.dev/v1beta1\nkind: ComponentDefinition\nmetadata:\n  name: bucket\n"),
	})
	require.NoError(t, err)
	return c
}

func TestICReadingAnAddonRefusesABrokenMetadataCUE(t *testing.T) {
	r := conditionsReader(map[string]string{
		MetadataFileName:    "name: crossplane\nversion: 1.0.0\n",
		MetadataCUEFileName: "import \"strings\"\nscenarios: {}\n",
	})
	metas, err := r.ListAddonMeta()
	require.NoError(t, err)
	meta := metas["crossplane"]
	_, err = GetUIDataFromReader(r, &meta, ListOptions{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "imports are not allowed")
}

func TestICAcknowledgeBreakingAccumulates(t *testing.T) {
	h := icInstaller(fake.NewClientBuilder().Build(), nil, AcknowledgeBreaking("lock-format"), AcknowledgeBreaking("v2", "v3"))
	assert.Equal(t, []string{"lock-format", "v2", "v3"}, h.acknowledged)
}

func TestICEnableRefusesAnUpgradeTheRulesDeny(t *testing.T) {
	srv := httptest.NewServer(multiVersionHandler)
	t.Cleanup(srv.Close)
	pkg := icConditioned(t, "fluxcd", "1.0.0", `upgrades: defaults: downgrade: "deny"`, "")
	installed := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "addon-fluxcd", Namespace: velatypes.DefaultKubeVelaNS,
		Labels: map[string]string{oam.LabelAddonVersion: "2.0.0"}}}
	h := icInstaller(icClient(interceptor.Funcs{}, installed), nil)
	h.r = &Registry{Name: "multi", Helm: &HelmSource{URL: srv.URL}}

	_, err := h.enableAddon(context.Background(), pkg)
	var refused *UpgradeRefusedError
	require.True(t, errors.As(err, &refused), "%v", err)
	assert.Equal(t, "addon fluxcd cannot upgrade from 2.0.0 to 1.0.0: a downgrade is not allowed", refused.Error())
}

// An upgrade whose installed version is not recorded goes ahead, comparing
// the version it installs.
func TestICEnableGoesAheadWhenTheInstalledVersionIsNotRecorded(t *testing.T) {
	const params = "parameter: {version: *\"1.20.0\" | string}\n"
	pkg := icConditioned(t, "crossplane", "3.0.0", "upgrades: {version: parameter.version, defaults: major: \"deny\"}\n", params)
	installed := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "addon-crossplane", Namespace: velatypes.DefaultKubeVelaNS}}
	cli := icClient(interceptor.Funcs{}, installed)
	h := icInstaller(cli, nil, SkipValidateVersion)

	info, err := h.enableAddon(context.Background(), pkg)
	require.NoError(t, err)
	assert.Contains(t, info, "Note: the installed parameter.version is not recorded, so the upgrade rules are not applied to this upgrade", "the CLI prints why")
	assert.Equal(t, "1.20.0", h.addon.Plan.UpgradeVersion)
	app := &v1beta1.Application{}
	require.NoError(t, cli.Get(context.Background(), client.ObjectKeyFromObject(installed), app))
	assert.Contains(t, app.Annotations[AnnotationAddonPlan], `"upgradeVersion":"1.20.0"`)
}

func TestICEnableChecksTheConditionalRequirements(t *testing.T) {
	pkg := icConditioned(t, "gitops", "1.0.0", `scenarios: argo: {label: "Installed with Argo CD", when: parameter.installWith == "argo", example: parameter: installWith: "argo"}
system: {
	apis: argocd: {group: "argoproj.io", kind: "Application"}
	conditional: [{api: "argocd", scenario: "argo"}]
}`, "parameter: {installWith: *\"vela\" | \"argo\"}\n")
	h := icInstaller(icClient(interceptor.Funcs{}), map[string]interface{}{"installWith": "argo"})

	_, err := h.enableAddon(context.Background(), pkg)
	require.Error(t, err)
	assert.Equal(t, "addon gitops requires API argocd (Application.argoproj.io) for Installed with Argo CD; the cluster does not serve it", err.Error())
}

func TestICAddonVersions(t *testing.T) {
	srv := httptest.NewServer(multiVersionHandler)
	t.Cleanup(srv.Close)
	at := func(r *Registry) *Installer { return &Installer{ctx: context.Background(), r: r} }

	assert.ElementsMatch(t, []string{"1.0.0", "2.0.0"}, at(&Registry{Name: "multi", Helm: &HelmSource{URL: srv.URL}}).addonVersions("fluxcd"))
	assert.Nil(t, at(&Registry{Name: "multi", Helm: &HelmSource{URL: srv.URL}}).addonVersions("not-there"), "an addon the registry lacks")
	assert.Nil(t, at(&Registry{Name: "oss", OSS: &OSSAddonSource{Endpoint: srv.URL}}).addonVersions("fluxcd"), "a registry with no version list")
	assert.Nil(t, at(nil).addonVersions("fluxcd"))
	assert.Nil(t, at(&Registry{Name: "bad", Helm: &HelmSource{URL: "oci://registry.example/addons", Password: "p"}}).addonVersions("fluxcd"),
		"a registry record that cannot be read")
}

func TestICDependencyMissingFromEveryRegistry(t *testing.T) {
	// The registry lists the dependency, but the installer's cached view of
	// it has nothing, as after the addon was removed from the registry.
	cache := NewCache(nil)
	cache.putAddonMeta2Cache("primary", map[string]SourceMeta{})
	h, _ := icDependencyInstaller(t, icAddonFiles("dep-a", "name: dep-a\nversion: 1.0.0\n", nil), cache)
	h.skipVersionValidate = true

	err := h.installDependency(context.Background(), icParent("dep-a"))
	require.Error(t, err)
	assert.Equal(t, "dependency addon: dep-a with version: 1.0.0 cannot be found from all registries", err.Error())
}

func TestICDependencyThatFailsToEnable(t *testing.T) {
	h, cli := icDependencyInstaller(t, icAddonFiles("dep-a", "name: dep-a\nversion: 1.0.0\nsystem:\n  vela: \">=1.0.0\"\n", nil), nil)

	err := h.installDependency(context.Background(), icParent("dep-a"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "fail to dispatch dependent addon resource")
	assert.Contains(t, err.Error(), "can't find a running KubeVela instance")
	_, err = FetchAddonRelatedApp(context.Background(), cli, "dep-a")
	assert.True(t, apierrors.IsNotFound(err), "nothing was installed")
}

func TestICDependencyWithNotesInstalls(t *testing.T) {
	h, cli := icDependencyInstaller(t, icAddonFiles("dep-a", "name: dep-a\nversion: 1.0.0\n",
		map[string]string{NotesCUEFileName: "notes: \"dep-a is ready\"\n"}), nil)
	h.skipVersionValidate = true

	require.NoError(t, h.installDependency(context.Background(), icParent("dep-a")))
	app, err := FetchAddonRelatedApp(context.Background(), cli, "dep-a")
	require.NoError(t, err)
	assert.Equal(t, "dep-a", app.Labels[oam.LabelAddonName])
}

const icLegacyParams = "parameter: {legacy: *false | bool}\n"

// icUpgradingPackage is version 2.0.0 of addon x, whose plan leaves out the
// old-bucket definition an earlier version installed.
func icUpgradingPackage(t *testing.T) *InstallPackage {
	t.Helper()
	pkg := icConditioned(t, "x", "2.0.0", `scenarios: legacy: {label: "Legacy API", when: parameter.legacy, example: parameter: legacy: true}
definitions: [{name: "old-bucket", scenario: "legacy"}]`, icLegacyParams)
	pkg.Definitions = []ElementFile{{Name: "old-bucket.yaml", Data: "apiVersion: core.oam.dev/v1beta1\nkind: ComponentDefinition\nmetadata:\n  name: old-bucket\n  namespace: vela-system\n"}}
	planned, err := PlanFor(context.Background(), nil, pkg, nil, nil)
	require.NoError(t, err)
	return planned
}

func icInstalledOldBucket() *v1beta1.ComponentDefinition {
	return &v1beta1.ComponentDefinition{ObjectMeta: metav1.ObjectMeta{Name: "old-bucket", Namespace: velatypes.DefaultKubeVelaNS, OwnerReferences: ownedBy("addon-x")}}
}

func icDispatch(cli client.Client, pkg *InstallPackage) (*Installer, error) {
	h := icInstaller(cli, nil)
	h.addon = pkg
	return h, h.dispatchAddonResource(context.Background(), pkg)
}

// A definition an earlier version installed and the plan leaves out is
// pruned once nothing uses it, and the plan is recorded on the Application.
func TestICDispatchPrunesALeftOutDefinition(t *testing.T) {
	cli := icClient(interceptor.Funcs{}, icInstalledOldBucket())
	h, err := icDispatch(cli, icUpgradingPackage(t))
	require.NoError(t, err)

	require.NotNil(t, h.upgrade)
	assert.Equal(t, []DefinitionRef{{Kind: "ComponentDefinition", Name: "old-bucket"}}, h.upgrade.Prune)
	err = cli.Get(context.Background(), client.ObjectKey{Namespace: velatypes.DefaultKubeVelaNS, Name: "old-bucket"}, &v1beta1.ComponentDefinition{})
	assert.True(t, apierrors.IsNotFound(err), "pruned")
	app := &v1beta1.Application{}
	require.NoError(t, cli.Get(context.Background(), client.ObjectKey{Namespace: velatypes.DefaultKubeVelaNS, Name: "addon-x"}, app))
	plan, err := ReadPlan(app)
	require.NoError(t, err)
	require.NotNil(t, plan)
	assert.Equal(t, map[string]bool{"old-bucket": false}, plan.Definitions)
}

func TestICDispatchFailsWhenTheUpgradeCannotBePlanned(t *testing.T) {
	cli := icClient(interceptor.Funcs{Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
		if _, ok := obj.(*unstructured.Unstructured); ok && key.Name == "old-bucket" {
			return errICBoom
		}
		return c.Get(ctx, key, obj, opts...)
	}}, icInstalledOldBucket())
	_, err := icDispatch(cli, icUpgradingPackage(t))
	require.Error(t, err)
	assert.Equal(t, "read definition old-bucket: boom", err.Error())
}

func TestICDispatchFailsWhenTheUpgradeCannotBeApplied(t *testing.T) {
	cli := icClient(interceptor.Funcs{Delete: func(context.Context, client.WithWatch, client.Object, ...client.DeleteOption) error {
		return errICBoom
	}}, icInstalledOldBucket())
	h, err := icDispatch(cli, icUpgradingPackage(t))
	require.Error(t, err)
	assert.Equal(t, "prune ComponentDefinition old-bucket: boom", err.Error())
	assert.Nil(t, h.upgrade)
}

func TestICDispatchFailsWhenANewDefinitionCannotBeAppliedAhead(t *testing.T) {
	pkg := &InstallPackage{Meta: Meta{Name: "x", Version: "1.0.0"}, Definitions: []ElementFile{{Name: "wait-ready.yaml", Data: `apiVersion: core.oam.dev/v1beta1
kind: WorkflowStepDefinition
metadata:
  name: wait-ready
  namespace: vela-system
spec:
  schematic:
    cue:
      template: "parameter: {}"
`}}}
	cli := icClient(interceptor.Funcs{})
	h := NewAddonInstaller(context.Background(), cli, nil, icFailingApplicator{}, nil, &Registry{Name: "r"}, nil, nil, nil)
	h.addon = pkg
	err := h.dispatchAddonResource(context.Background(), pkg)
	require.Error(t, err)
	assert.Equal(t, "apply definition wait-ready ahead of addon application addon-x: boom", err.Error())
	err = cli.Get(context.Background(), client.ObjectKey{Namespace: velatypes.DefaultKubeVelaNS, Name: "addon-x"}, &v1beta1.Application{})
	assert.True(t, apierrors.IsNotFound(err), "the Application waits for its definitions")
}

func TestICCrateComponentsRefuseAddonsThatCannotRender(t *testing.T) {
	render := func(pkg *InstallPackage) error {
		h := icInstaller(icClient(interceptor.Funcs{}), nil)
		h.hubReader = func() (crate.Cluster, crate.Facts, error) { return crate.Cluster{}, crate.Facts{}, nil }
		app := pkg.AppTemplate.DeepCopy()
		_, err := h.withCrateComponents(context.Background(), app, pkg)
		return err
	}

	t.Run("a resource that does not render", func(t *testing.T) {
		pkg := resourcesPackage("storage")
		pkg.Imports = []CrateImport{{Crate: "aws-s3", Enabled: true}}
		pkg.CUETemplates = []ElementFile{{Name: "broken.cue", Data: "output: {"}}
		err := render(pkg)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "render resources for addon storage")
	})
	t.Run("definitions selected from an imported crate", func(t *testing.T) {
		pkg := resourcesPackage("storage")
		pkg.Imports = []CrateImport{{Crate: "aws-s3", Enabled: true}}
		pkg.Plan = &Plan{Definitions: map[string]bool{"aws-s3/v1/bucket": true}}
		err := render(pkg)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "render crate components for addon storage")
		assert.Contains(t, err.Error(), "select its lines instead")
	})
	t.Run("a workflow given by ref", func(t *testing.T) {
		pkg := resourcesPackage("storage")
		pkg.Imports = []CrateImport{{Crate: "aws-s3", Enabled: true}}
		pkg.AppTemplate.Spec.Workflow = &v1beta1.Workflow{Ref: "shared-flow"}
		err := render(pkg)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "render addon storage")
		assert.Contains(t, err.Error(), `the workflow is the ref "shared-flow"`)
	})
}

func TestICHubPrefersTheInjectedReader(t *testing.T) {
	h := icInstaller(icClient(interceptor.Funcs{}), nil)
	h.hubReader = func() (crate.Cluster, crate.Facts, error) {
		return crate.Cluster{VelaVersion: "v9.9.9"}, crate.Facts{}, nil
	}
	cluster, _, err := h.hub(context.Background())()
	require.NoError(t, err)
	assert.Equal(t, "v9.9.9", cluster.VelaVersion)
}

func icVersionServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path != "/version" {
			http.NotFound(w, req)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"major":"1","minor":"31+","gitVersion":"v1.31.2"}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// Without published gates, the CLI reads vela-core's version from its
// image tag, and the cluster's version from the API server.
func TestICCLIHubReadsTheClusterAndTheImageTag(t *testing.T) {
	core := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "vela-core", Namespace: velatypes.DefaultKubeVelaNS,
			Labels: map[string]string{oam.LabelControllerName: oam.ApplicationControllerName}},
		Spec: appsv1.DeploymentSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{
			{Name: velatypes.DefaultKubeVelaReleaseName, Image: "oamdev/vela-core:v1.12.3"},
		}}}},
	}
	h := icInstaller(icClient(interceptor.Funcs{}, core), nil)
	h.config = &rest.Config{Host: icVersionServer(t).URL}

	cluster, facts, err := h.cliHub(context.Background())()
	require.NoError(t, err)
	assert.Equal(t, "v1.12.3", cluster.VelaVersion)
	assert.Equal(t, "v1.12.3", facts.VelaVersion)
	assert.Equal(t, "v1.31.2", facts.KubernetesVersion)
	assert.Equal(t, 31, cluster.KubernetesVersion.Minor)
	on, known := facts.Gate("EnableCrateComponent")
	assert.False(t, on || known, "no gates are published")
}

func TestICCLIHubFailures(t *testing.T) {
	t.Run("a cluster whose version cannot be read", func(t *testing.T) {
		srv := httptest.NewServer(http.NotFoundHandler())
		srv.Close()
		h := icInstaller(icClient(interceptor.Funcs{}), nil)
		h.config = &rest.Config{Host: srv.URL}
		_, _, err := h.cliHub(context.Background())()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "read the cluster version")
	})
	t.Run("gates that cannot be read", func(t *testing.T) {
		h := icInstaller(icClient(interceptor.Funcs{Get: func(context.Context, client.WithWatch, client.ObjectKey, client.Object, ...client.GetOption) error {
			return errICBoom
		}}), nil)
		_, _, err := h.cliHub(context.Background())()
		require.Error(t, err)
		assert.Equal(t, "read the feature gates vela-core publishes: boom", err.Error())
	})
}

// A failure to read the gates is reported as it is, not as a version mismatch.
func TestICCheckFeatureGatesReportsAReadFailure(t *testing.T) {
	cli := icClient(interceptor.Funcs{Get: func(context.Context, client.WithWatch, client.ObjectKey, client.Object, ...client.GetOption) error {
		return errICBoom
	}})
	err := checkFeatureGates(context.Background(), cli, []string{"EnableCrateComponent"})
	require.Error(t, err)
	assert.True(t, errors.Is(err, errICBoom))
	assert.False(t, errors.Is(err, ErrVersionMismatch))
}

func TestICCrateDeciderFailures(t *testing.T) {
	t.Run("a hub that cannot be read", func(t *testing.T) {
		c := icCrate(t, "crate: \"kit\"\nversion: \"0.1.0\"\nsystem: apis: [{group: \"x.io\", kind: \"Thing\"}]\n")
		decide := NewCrateDecider(context.Background(), "", nil, func() (crate.Cluster, crate.Facts, error) {
			return crate.Cluster{}, crate.Facts{}, errICBoom
		})
		_, err := decide(c)
		assert.True(t, errors.Is(err, errICBoom), "%v", err)
	})
	t.Run("a plan selecting a line the crate lacks", func(t *testing.T) {
		c := icCrate(t, "crate: \"kit\"\nversion: \"0.1.0\"\n")
		plan := &Plan{Crates: map[string]CratePlan{"kit": {Lines: map[string]bool{"v9": true}}}}
		decide := NewCrateDecider(context.Background(), "", plan, func() (crate.Cluster, crate.Facts, error) {
			t.Fatal("a crate with no conditions or requirements does not read the hub")
			return crate.Cluster{}, crate.Facts{}, nil
		})
		_, err := decide(c)
		require.Error(t, err)
		assert.Equal(t, "crate kit has no line v9; it has [v1]", err.Error())
	})
}

// A metadata.cue that names a definition which does not render stops the lint.
func TestICLintAddonDirStopsOnADefinitionThatDoesNotRender(t *testing.T) {
	dir := writeAddonDir(t, map[string]string{
		"metadata.yaml":           "name: kit\nversion: 1.0.0\n",
		"template.cue":            "output: {apiVersion: \"core.oam.dev/v1beta1\", kind: \"Application\", spec: components: []}\n",
		"parameter.cue":           "parameter: {extras: *false | bool}\n",
		"metadata.cue":            "scenarios: extras: {when: parameter.extras, example: parameter: extras: true}\ndefinitions: [{name: \"bucket\", scenario: \"extras\"}]\n",
		"definitions/bucket.yaml": "kind: [\n",
	})
	var out bytes.Buffer
	err := LintAddonDir(context.Background(), dir, &out, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "addon kit")
	assert.NotContains(t, err.Error(), "fails its lint")
	assert.Empty(t, out.String())
}
