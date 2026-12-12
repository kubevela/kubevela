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

package helm

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/kubevela/pkg/cue/cuex/providers"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"helm.sh/helm/v3/pkg/action"
	"helm.sh/helm/v3/pkg/chart"
	"helm.sh/helm/v3/pkg/kube"
	kubefake "helm.sh/helm/v3/pkg/kube/fake"
	"helm.sh/helm/v3/pkg/release"
	"helm.sh/helm/v3/pkg/releaseutil"
	"helm.sh/helm/v3/pkg/storage"
	"helm.sh/helm/v3/pkg/storage/driver"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/yaml"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/auth"
	"github.com/oam-dev/kubevela/pkg/component"
	"github.com/oam-dev/kubevela/pkg/cue/cuex/providers/velaconfig"
	"github.com/oam-dev/kubevela/pkg/resourcekeeper"
)

// countingKube is Helm's printing fake that counts the objects Helm asks it to create or update,
// and records the kinds Helm builds objects of (the fake's Build returns no objects to inspect).
type countingKube struct {
	*kubefake.PrintingKubeClient
	writes atomic.Int32
	mu     sync.Mutex
	built  []string
}

func (c *countingKube) Build(reader io.Reader, validate bool) (kube.ResourceList, error) {
	data, err := io.ReadAll(reader)
	if err != nil {
		return nil, err
	}
	for _, m := range releaseutil.SplitManifests(string(data)) {
		var obj struct{ Kind string }
		if yaml.Unmarshal([]byte(m), &obj) == nil && obj.Kind != "" {
			c.mu.Lock()
			c.built = append(c.built, obj.Kind)
			c.mu.Unlock()
		}
	}
	return c.PrintingKubeClient.Build(strings.NewReader(string(data)), validate)
}

func (c *countingKube) builtKinds() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.built...)
}

func (c *countingKube) Create(resources kube.ResourceList) (*kube.Result, error) {
	c.writes.Add(1)
	return c.PrintingKubeClient.Create(resources)
}

func (c *countingKube) Update(original, target kube.ResourceList, force bool) (*kube.Result, error) {
	c.writes.Add(1)
	return c.PrintingKubeClient.Update(original, target, force)
}

// testRESTMapper knows the kinds the specs below use.
func testRESTMapper() meta.RESTMapper {
	m := meta.NewDefaultRESTMapper(nil)
	for _, k := range []string{"ConfigMap", "Secret", "Pod", "ServiceAccount"} {
		m.Add(schema.GroupVersionKind{Version: "v1", Kind: k}, meta.RESTScopeNamespace)
	}
	m.Add(schema.GroupVersionKind{Version: "v1", Kind: "Namespace"}, meta.RESTScopeRoot)
	m.Add(schema.GroupVersionKind{Group: "rbac.authorization.k8s.io", Version: "v1", Kind: "ClusterRoleBinding"}, meta.RESTScopeRoot)
	m.Add(schema.GroupVersionKind{Group: "apiextensions.k8s.io", Version: "v1", Kind: "CustomResourceDefinition"}, meta.RESTScopeRoot)
	return m
}

const (
	configMapYAML = "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: {{ .Release.Name }}-cm\n"
	foreignCMYAML = "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: planted\n  namespace: kube-system\n"
	bindingYAML   = "apiVersion: rbac.authorization.k8s.io/v1\nkind: ClusterRoleBinding\nmetadata:\n  name: take-over\nroleRef:\n  apiGroup: rbac.authorization.k8s.io\n  kind: ClusterRole\n  name: cluster-admin\nsubjects:\n- kind: User\n  name: mallory\n"
	secretYAML    = "apiVersion: v1\nkind: Secret\nmetadata:\n  name: s\n"
	crdYAML       = "apiVersion: apiextensions.k8s.io/v1\nkind: CustomResourceDefinition\nmetadata:\n  name: widgets.example.com\n"
)

// hookYAML makes body a Helm hook: the annotation goes right under metadata, wherever metadata
// sits in the document.
func hookYAML(body, hook string) string {
	return strings.Replace(body, "metadata:\n", "metadata:\n  annotations:\n    helm.sh/hook: "+hook+"\n", 1)
}

func chartWith(name string, templates map[string]string, crds map[string]string) *chart.Chart {
	ch := minimalChart(name, "1.0.0")
	ch.Templates = nil
	for n, d := range templates {
		ch.Templates = append(ch.Templates, &chart.File{Name: "templates/" + n, Data: []byte(d)})
	}
	for n, d := range crds {
		ch.Files = append(ch.Files, &chart.File{Name: "crds/" + n, Data: []byte(d)})
	}
	return ch
}

// Under --allow-cross-namespace-resource=false and --allow-resource-types the controller refuses
// to dispatch what an Application may not own; a Helm release is held to the same rules before
// Helm creates anything.
var _ = Describe("Helm releases under the controller's admission flags", func() {
	var (
		p    *Provider
		kc   *countingKube
		cfg  *action.Configuration
		vctx *ContextParams
	)

	BeforeEach(func() {
		cross, types := resourcekeeper.AllowCrossNamespaceResource, resourcekeeper.AllowResourceTypes
		DeferCleanup(func() { resourcekeeper.AllowCrossNamespaceResource, resourcekeeper.AllowResourceTypes = cross, types })
		resourcekeeper.AllowCrossNamespaceResource = false

		cfg = fakeActionConfig()
		kc = &countingKube{PrintingKubeClient: &kubefake.PrintingKubeClient{Out: io.Discard}}
		cfg.KubeClient = kc
		p = installProviderWithFake(cfg)
		p.restMapperFor = func(*action.Configuration) (meta.RESTMapper, error) { return testRESTMapper(), nil }
		vctx = &ContextParams{AppName: "shop", AppNamespace: "team-a", Name: "web"}
	})

	install := func(ch *chart.Chart, opts *RenderOptionsParams) error {
		_, _, _, err := p.installOrUpgradeChart(context.Background(), ch, "rel", "team-a", map[string]interface{}{}, opts, vctx)
		return err
	}
	stored := func() int {
		rels, err := cfg.Releases.ListReleases()
		Expect(err).NotTo(HaveOccurred())
		return len(rels)
	}

	It("installs a chart whose objects all stay in the Application's namespace", func() {
		Expect(install(chartWith("ok", map[string]string{"cm.yaml": configMapYAML, "hook.yaml": hookYAML(secretYAML, "post-install")}, nil), nil)).To(Succeed())
		Expect(kc.writes.Load()).To(BeNumerically(">", 0))
	})

	It("refuses a cluster-scoped object, creating nothing", func() {
		err := install(chartWith("crb", map[string]string{"cm.yaml": configMapYAML, "crb.yaml": bindingYAML}, nil), nil)
		Expect(err).To(MatchError(ContainSubstring("ClusterRoleBinding")))
		Expect(err).To(MatchError(ContainSubstring("forbidden resource")))
		Expect(kc.writes.Load()).To(BeZero())
		Expect(stored()).To(BeZero())
	})

	It("refuses an object in another namespace, creating nothing", func() {
		err := install(chartWith("foreign", map[string]string{"cm.yaml": configMapYAML, "planted.yaml": foreignCMYAML}, nil), nil)
		Expect(err).To(MatchError(ContainSubstring("kube-system/planted")))
		Expect(kc.writes.Load()).To(BeZero())
	})

	It("refuses a hook outside the namespace before any object is created, a post-install one too", func() {
		err := install(chartWith("hooked", map[string]string{"cm.yaml": configMapYAML, "hook.yaml": hookYAML(bindingYAML, "post-install")}, nil), nil)
		Expect(err).To(MatchError(ContainSubstring("ClusterRoleBinding")))
		Expect(kc.writes.Load()).To(BeZero())
	})

	It("refuses CRDs from crds/ before installing them", func() {
		err := install(chartWith("crds", map[string]string{"cm.yaml": configMapYAML}, map[string]string{"widget.yaml": crdYAML}), nil)
		Expect(err).To(MatchError(ContainSubstring("CustomResourceDefinition")))
		Expect(kc.writes.Load()).To(BeZero())
	})

	It("installs a chart with CRDs when they are skipped", func() {
		skip := false
		Expect(install(chartWith("crds-skipped", map[string]string{"cm.yaml": configMapYAML}, map[string]string{"widget.yaml": crdYAML}),
			&RenderOptionsParams{IncludeCRDs: &skip})).To(Succeed())
		Expect(kc.builtKinds()).To(ContainElement("ConfigMap"))
		Expect(kc.builtKinds()).NotTo(ContainElement("CustomResourceDefinition"))
	})

	It("does not check crds/ on an upgrade, which leaves them alone", func() {
		// installed before the flags were tightened
		resourcekeeper.AllowCrossNamespaceResource = true
		Expect(install(chartWith("crds-up", map[string]string{"cm.yaml": configMapYAML}, map[string]string{"widget.yaml": crdYAML}), nil)).To(Succeed())
		resourcekeeper.AllowCrossNamespaceResource = false
		next := chartWith("crds-up", map[string]string{"cm.yaml": configMapYAML}, map[string]string{"widget.yaml": crdYAML})
		next.Metadata.Version = "1.0.1"
		Expect(install(next, nil)).To(Succeed())
		last, err := cfg.Releases.Last("rel")
		Expect(err).NotTo(HaveOccurred())
		Expect(last.Version).To(Equal(2))
	})

	It("checks the items of a List, which Helm creates one by one", func() {
		resourcekeeper.AllowCrossNamespaceResource = true
		resourcekeeper.AllowResourceTypes = "blacklist:ClusterRoleBinding.v1.rbac.authorization.k8s.io"
		list := "apiVersion: v1\nkind: List\nitems:\n- " + strings.ReplaceAll(strings.TrimSuffix(bindingYAML, "\n"), "\n", "\n  ") + "\n"
		// No namespace creation, which this flag allows and Helm does before storing the release.
		noNamespace := false
		err := install(chartWith("listed", map[string]string{"cm.yaml": configMapYAML, "list.yaml": list}, nil),
			&RenderOptionsParams{CreateNamespace: &noNamespace})
		Expect(err).To(MatchError(ContainSubstring("ClusterRoleBinding")))
		Expect(kc.writes.Load()).To(BeZero())
		Expect(stored()).To(BeZero())
	})

	It("still checks delete hooks under skipHooks, as an uninstall runs them", func() {
		skip := true
		err := install(chartWith("delete-hook", map[string]string{"cm.yaml": configMapYAML, "hook.yaml": hookYAML(bindingYAML, "pre-delete")}, nil),
			&RenderOptionsParams{SkipHooks: &skip})
		Expect(err).To(MatchError(ContainSubstring("ClusterRoleBinding")))
		Expect(kc.writes.Load()).To(BeZero())
	})

	It("uninstalls a release whose delete hook the flags now refuse without running the hook", func() {
		// Installed while the flags still allowed it.
		resourcekeeper.AllowCrossNamespaceResource = true
		Expect(install(chartWith("old", map[string]string{"cm.yaml": configMapYAML, "hook.yaml": hookYAML(bindingYAML, "pre-delete")}, nil), nil)).To(Succeed())
		resourcekeeper.AllowCrossNamespaceResource = false
		kc.mu.Lock()
		kc.built = nil
		kc.mu.Unlock()
		Expect(p.uninstallLocked(context.Background(), cfg, "team-a", "rel", "team-a")).To(Succeed())
		Expect(kc.builtKinds()).NotTo(ContainElement("ClusterRoleBinding"), "the refused delete hook was built")
		_, err := cfg.Releases.Last("rel")
		Expect(err).To(HaveOccurred(), "the release is gone")
	})

	It("decides how an uninstall treats delete hooks, failing closed", func() {
		resourcekeeper.AllowCrossNamespaceResource = true
		Expect(install(chartWith("hooks", map[string]string{"cm.yaml": configMapYAML, "hook.yaml": hookYAML(bindingYAML, "pre-delete")}, nil), nil)).To(Succeed())
		resourcekeeper.AllowCrossNamespaceResource = false

		disable, err := p.uninstallHooks(context.Background(), cfg, "team-a", "rel", "team-a")
		Expect(err).NotTo(HaveOccurred())
		Expect(disable).To(BeTrue(), "a refused delete hook is not run")

		By("A release that cannot be read is uninstalled without hooks")
		broken := *cfg
		broken.Releases = storage.Init(&failingQueryDriver{Driver: cfg.Releases.Driver})
		disable, err = p.uninstallHooks(context.Background(), &broken, "team-a", "rel", "team-a")
		Expect(err).NotTo(HaveOccurred())
		Expect(disable).To(BeTrue())

		By("Admission that cannot be evaluated stops the uninstall instead of skipping hooks")
		p.restMapperFor = func(*action.Configuration) (meta.RESTMapper, error) { return nil, errors.New("discovery is down") }
		_, err = p.uninstallHooks(context.Background(), cfg, "team-a", "rel", "team-a")
		Expect(err).To(MatchError(ContainSubstring("discovery is down")))
		Expect(p.uninstallLocked(context.Background(), cfg, "team-a", "rel", "team-a")).To(MatchError(ContainSubstring("discovery is down")))
		_, err = cfg.Releases.Last("rel")
		Expect(err).NotTo(HaveOccurred(), "the release is left for a later sweep")

		By("Admitted delete hooks run")
		p.restMapperFor = func(*action.Configuration) (meta.RESTMapper, error) { return testRESTMapper(), nil }
		resourcekeeper.AllowCrossNamespaceResource = true
		resourcekeeper.AllowResourceTypes = "blacklist:Secret.v1"
		disable, err = p.uninstallHooks(context.Background(), cfg, "team-a", "rel", "team-a")
		Expect(err).NotTo(HaveOccurred())
		Expect(disable).To(BeFalse())
	})

	It("lets a hook through that skipHooks keeps from running", func() {
		skip := true
		Expect(install(chartWith("hooks-off", map[string]string{"cm.yaml": configMapYAML, "hook.yaml": hookYAML(bindingYAML, "post-install")}, nil),
			&RenderOptionsParams{SkipHooks: &skip})).To(Succeed())
		Expect(kc.builtKinds()).To(ContainElement("ConfigMap"))
		Expect(kc.builtKinds()).NotTo(ContainElement("ClusterRoleBinding"), "the skipped hook was built")
	})

	It("refuses an upgrade that adds a hook outside the namespace, leaving the release as it was", func() {
		Expect(install(chartWith("up", map[string]string{"cm.yaml": configMapYAML}, nil), nil)).To(Succeed())
		before := kc.writes.Load()
		next := chartWith("up", map[string]string{"cm.yaml": configMapYAML, "hook.yaml": hookYAML(bindingYAML, "pre-upgrade")}, nil)
		next.Metadata.Version = "1.0.1"
		err := install(next, nil)
		Expect(err).To(MatchError(ContainSubstring("ClusterRoleBinding")))
		Expect(kc.writes.Load()).To(Equal(before))
		last, lerr := cfg.Releases.Last("rel")
		Expect(lerr).NotTo(HaveOccurred())
		Expect(last.Version).To(Equal(1))
	})

	It("refuses a type --allow-resource-types does not allow", func() {
		resourcekeeper.AllowCrossNamespaceResource = true
		resourcekeeper.AllowResourceTypes = "whitelist:ConfigMap.v1"
		err := install(chartWith("types", map[string]string{"cm.yaml": configMapYAML, "s.yaml": secretYAML}, nil), nil)
		Expect(err).To(MatchError(ContainSubstring("type (Secret)")))
		Expect(kc.writes.Load()).To(BeZero())
	})

	It("checks nothing when both flags are at their defaults", func() {
		resourcekeeper.AllowCrossNamespaceResource = true
		p.restMapperFor = func(*action.Configuration) (meta.RESTMapper, error) {
			Fail("no mapping is needed with the default flags")
			return nil, nil
		}
		Expect(install(chartWith("defaults", map[string]string{"crb.yaml": bindingYAML}, nil), nil)).To(Succeed())
	})

	It("does not create the release namespace", func() {
		ins := p.newInstallAction(cfg, "rel", "team-a", nil, nil, nil)
		Expect(ins.CreateNamespace).To(BeFalse())
		create, noCreate := true, false
		ins = p.newInstallAction(cfg, "rel", "team-a", &RenderOptionsParams{CreateNamespace: &create}, nil, nil)
		Expect(ins.CreateNamespace).To(BeFalse(), "createNamespace cannot override admission")
		resourcekeeper.AllowCrossNamespaceResource = true
		ins = p.newInstallAction(cfg, "rel", "team-a", nil, nil, nil)
		Expect(ins.CreateNamespace).To(BeTrue())
		ins = p.newInstallAction(cfg, "rel", "team-a", &RenderOptionsParams{CreateNamespace: &noCreate}, nil, nil)
		Expect(ins.CreateNamespace).To(BeFalse(), "createNamespace can still turn creation off")
	})

	It("maps kinds with the cluster's mapper in the provider every render uses", func() {
		Expect(NewProvider().restMapperFor).NotTo(BeNil())
	})

	It("refuses a release namespace other than the Application's", func() {
		p := NewProvider()
		saveConfig := p.actionConfigFactory
		defer func() { p.actionConfigFactory = saveConfig }()
		p.actionConfigFactory = func(context.Context, string) (*action.Configuration, error) {
			Fail("nothing is installed")
			return nil, nil
		}
		p.cache.Put("repo/"+sourceCacheID("admission-ns")+"/1.0.0", createChartArchive(chartWith("admission-ns", map[string]string{"cm.yaml": configMapYAML}, nil)), time.Hour)
		app := &v1beta1.Application{}
		app.Name, app.Namespace = "shop", "team-a"
		ctx := auth.WithApplicationIdentity(velaconfig.WithConsumerNamespace(context.Background(), "team-a"), app)
		_, err := Render(ctx, &providers.Params[RenderParams]{Params: RenderParams{
			Chart:   ChartSourceParams{Source: "admission-ns", Version: "1.0.0"},
			Release: &ReleaseParams{Name: "rel", Namespace: "kube-system"},
			Context: &ContextParams{Name: "web"},
		}})
		Expect(err).To(MatchError(ContainSubstring(`release namespace "kube-system" is outside the Application's namespace "team-a"`)))
	})
})

// A chart's lookup reads with the render's identity; acting as the controller under namespace
// confinement, it reaches the Application's namespace and API discovery only.
var _ = Describe("lookup under namespace confinement", func() {
	var seen []string
	confined := func(prefix string) http.RoundTripper {
		return confineToNamespace(roundTripFunc(func(r *http.Request) (*http.Response, error) {
			seen = append(seen, r.URL.Path)
			return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Request: r}, nil
		}), prefix, "team-a")
	}
	get := func(rt http.RoundTripper, path string) error {
		req, _ := http.NewRequest(http.MethodGet, "https://hub"+path, nil)
		_, err := rt.RoundTrip(req)
		return err
	}

	It("lets reads in the Application's namespace and discovery through", func() {
		rt := confined("")
		for _, path := range []string{
			"/version", "/api", "/api/v1", "/apis", "/apis/apps", "/apis/apps/v1", "/openapi/v3",
			"/api/v1/namespaces/team-a", "/api/v1/namespaces/team-a/secrets/db", "/apis/apps/v1/namespaces/team-a/deployments",
		} {
			Expect(get(rt, path)).To(Succeed(), path)
		}
	})

	It("refuses other namespaces and cluster-scoped objects", func() {
		seen = nil
		rt := confined("")
		for _, path := range []string{
			"/api/v1/namespaces/kube-system/secrets/admin", "/api/v1/secrets", "/api/v1/nodes",
			"/apis/rbac.authorization.k8s.io/v1/clusterrolebindings", "/apis/apps/v1/namespaces/team-b/deployments",
			"/api/v1/namespaces/team-a/../kube-system/secrets",
		} {
			Expect(get(rt, path)).To(MatchError(ContainSubstring("outside namespace team-a")), path)
		}
		Expect(seen).To(BeEmpty())
	})

	It("understands a cluster-gateway proxy prefix", func() {
		prefix := "/apis/cluster.core.oam.dev/v1alpha1/clustergateways/eu/proxy"
		rt := confined(prefix)
		Expect(get(rt, prefix+"/api/v1/namespaces/team-a/configmaps/x")).To(Succeed())
		Expect(get(rt, prefix+"/api/v1/namespaces/kube-system/secrets/x")).To(HaveOccurred())
	})

	It("applies under namespace confinement, whoever the render acts as", func() {
		cross, scope := resourcekeeper.AllowCrossNamespaceResource, component.RefObjectsAvailableScope
		DeferCleanup(func() { resourcekeeper.AllowCrossNamespaceResource, component.RefObjectsAvailableScope = cross, scope })

		resourcekeeper.AllowCrossNamespaceResource, component.RefObjectsAvailableScope = true, component.RefObjectsAvailableScopeGlobal
		Expect(confineLookups()).To(BeFalse())
		resourcekeeper.AllowCrossNamespaceResource = false
		Expect(confineLookups()).To(BeTrue())
		resourcekeeper.AllowCrossNamespaceResource, component.RefObjectsAvailableScope = true, component.RefObjectsAvailableScopeNamespace
		Expect(confineLookups()).To(BeTrue())
	})

	It("keeps lookups to the Application's namespace when the release is in another", func() {
		cross, scope := resourcekeeper.AllowCrossNamespaceResource, component.RefObjectsAvailableScope
		DeferCleanup(func() { resourcekeeper.AllowCrossNamespaceResource, component.RefObjectsAvailableScope = cross, scope })
		// Cross-namespace releases allowed, but reads kept to the Application's namespace: the
		// release namespace is the author's to choose, so it is no grant to read there.
		resourcekeeper.AllowCrossNamespaceResource, component.RefObjectsAvailableScope = true, component.RefObjectsAvailableScopeNamespace
		p := NewProviderWithConfig(nil)
		defer p.Close()
		getter := &clusterRESTClientGetter{config: &rest.Config{Host: "https://hub"}}
		cfg, err := p.admittedActionConfig(context.Background(), &action.Configuration{RESTClientGetter: getter},
			minimalChart("c", "1.0.0"), "rel", "kube-system", nil, &ContextParams{AppNamespace: "team-a"}, true)
		Expect(err).NotTo(HaveOccurred())
		confined, ok := cfg.RESTClientGetter.(*confinedGetter)
		Expect(ok).To(BeTrue())
		Expect(confined.namespace).To(Equal("team-a"))
	})

	It("keeps lookups to API discovery when the render has no Application namespace", func() {
		cross := resourcekeeper.AllowCrossNamespaceResource
		DeferCleanup(func() { resourcekeeper.AllowCrossNamespaceResource = cross })
		resourcekeeper.AllowCrossNamespaceResource = false
		p := NewProviderWithConfig(nil)
		defer p.Close()
		p.restMapperFor = func(*action.Configuration) (meta.RESTMapper, error) { return testRESTMapper(), nil }
		getter := &clusterRESTClientGetter{config: &rest.Config{Host: "https://hub"}}
		cfg, err := p.admittedActionConfig(context.Background(), &action.Configuration{RESTClientGetter: getter, Releases: fakeActionConfig().Releases},
			minimalChart("c", "1.0.0"), "rel", "kube-system", nil, nil, true)
		Expect(err).NotTo(HaveOccurred())
		confined, ok := cfg.RESTClientGetter.(*confinedGetter)
		Expect(ok).To(BeTrue())
		Expect(confined.namespace).To(BeEmpty(), "the release namespace is the author's, no grant to read there")
		// Through the transport the installed config wraps, so the wiring is covered too.
		rc, err := cfg.RESTClientGetter.ToRESTConfig()
		Expect(err).NotTo(HaveOccurred())
		rt := rc.WrapTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Request: r}, nil
		}))
		for _, path := range []string{"/version", "/api/v1", "/apis/apps/v1"} {
			req, _ := http.NewRequest(http.MethodGet, "https://hub"+path, nil)
			_, err := rt.RoundTrip(req)
			Expect(err).NotTo(HaveOccurred(), path)
		}
		for _, path := range []string{"/api/v1/namespaces/kube-system/secrets/x", "/api/v1/namespaces//secrets/x", "/api/v1/secrets"} {
			req, _ := http.NewRequest(http.MethodGet, "https://hub"+path, nil)
			_, err := rt.RoundTrip(req)
			Expect(err).To(HaveOccurred(), path)
		}
	})

	It("confines the action config's REST config, not its writes", func() {
		getter := &clusterRESTClientGetter{config: &rest.Config{Host: "https://hub/apis/cluster.core.oam.dev/v1alpha1/clustergateways/eu/proxy"}}
		cfg := &action.Configuration{RESTClientGetter: getter}
		confined := withConfinedLookups(cfg, "team-a")
		Expect(confined.RESTClientGetter).NotTo(BeIdenticalTo(getter))
		Expect(cfg.RESTClientGetter).To(BeIdenticalTo(getter), "the shared config is left alone")
		rc, err := confined.RESTClientGetter.ToRESTConfig()
		Expect(err).NotTo(HaveOccurred())
		Expect(rc.WrapTransport).NotTo(BeNil())
	})
})

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// failingQueryDriver is a storage driver whose release lookups fail.
type failingQueryDriver struct{ driver.Driver }

func (d *failingQueryDriver) Query(map[string]string) ([]*release.Release, error) {
	return nil, errors.New("release storage unavailable")
}
