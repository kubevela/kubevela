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
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/pkg/errors"
	"helm.sh/helm/v3/pkg/action"
	"helm.sh/helm/v3/pkg/chart"
	"helm.sh/helm/v3/pkg/kube"
	kubefake "helm.sh/helm/v3/pkg/kube/fake"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/cli-runtime/pkg/resource"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	restfake "k8s.io/client-go/rest/fake"
	"sigs.k8s.io/yaml"

	"github.com/oam-dev/kubevela/pkg/component"
	"github.com/oam-dev/kubevela/pkg/resourcekeeper"
)

// recordingKubeClient is Helm's fake kube client, except that Build parses the manifests it is
// given, as the real client does, and Create and Update record what they were asked to write.
type recordingKubeClient struct {
	*kubefake.PrintingKubeClient
	namespace string
	written   []string
	deleted   []string
}

// nothingExists is a REST client for a cluster that holds no object.
var nothingExists = &restfake.RESTClient{
	NegotiatedSerializer: scheme.Codecs.WithoutConversion(),
	Client: restfake.CreateHTTPClient(func(*http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusNotFound,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"NotFound","code":404}`)),
		}, nil
	}),
}

var clusterScopedKinds = map[string]bool{
	"Namespace": true, "ClusterRole": true, "ClusterRoleBinding": true, "CustomResourceDefinition": true,
}

func (c *recordingKubeClient) Build(reader io.Reader, _ bool) (kube.ResourceList, error) {
	data, err := io.ReadAll(reader)
	if err != nil {
		return nil, err
	}
	var list kube.ResourceList
	for _, doc := range strings.Split(string(data), "\n---") {
		obj := map[string]interface{}{}
		if err := yaml.Unmarshal([]byte(doc), &obj); err != nil {
			return nil, err
		}
		if len(obj) == 0 {
			continue
		}
		u := &unstructured.Unstructured{Object: obj}
		info := &resource.Info{Name: u.GetName(), Object: u}
		scope := meta.RESTScopeRoot
		if !clusterScopedKinds[u.GetKind()] {
			scope = meta.RESTScopeNamespace
			info.Namespace = u.GetNamespace()
			if info.Namespace == "" {
				info.Namespace = c.namespace
			}
		}
		gvk := u.GroupVersionKind()
		info.Mapping = &meta.RESTMapping{
			GroupVersionKind: gvk,
			Resource:         gvk.GroupVersion().WithResource(strings.ToLower(gvk.Kind) + "s"),
			Scope:            scope,
		}
		// the release's own check for objects that already exist finds none
		info.Client = nothingExists
		list = append(list, info)
	}
	return list, nil
}

func (c *recordingKubeClient) record(resources kube.ResourceList) *kube.Result {
	for _, info := range resources {
		c.written = append(c.written, info.Mapping.GroupVersionKind.Kind+"/"+info.Name)
	}
	return &kube.Result{Created: resources}
}

func (c *recordingKubeClient) Create(resources kube.ResourceList) (*kube.Result, error) {
	return c.record(resources), nil
}

func (c *recordingKubeClient) Update(_, target kube.ResourceList, _ bool) (*kube.Result, error) {
	return c.record(target), nil
}

func (c *recordingKubeClient) Wait(kube.ResourceList, time.Duration) error            { return nil }
func (c *recordingKubeClient) WaitWithJobs(kube.ResourceList, time.Duration) error    { return nil }
func (c *recordingKubeClient) WatchUntilReady(kube.ResourceList, time.Duration) error { return nil }
func (c *recordingKubeClient) Delete(resources kube.ResourceList) (*kube.Result, []error) {
	for _, info := range resources {
		c.deleted = append(c.deleted, info.Mapping.GroupVersionKind.Kind+"/"+info.Name)
	}
	return &kube.Result{Deleted: resources}, nil
}

// chartOf is a chart of the given template files, with an optional crds/ file.
func chartOf(templates map[string]string, crd string) *chart.Chart {
	ch := &chart.Chart{
		Metadata: &chart.Metadata{Name: "sample", Version: "1.0.0", APIVersion: chart.APIVersionV2},
		Values:   map[string]interface{}{},
	}
	for name, data := range templates {
		ch.Templates = append(ch.Templates, &chart.File{Name: "templates/" + name, Data: []byte(data)})
	}
	if crd != "" {
		ch.Files = append(ch.Files, &chart.File{Name: "crds/crd.yaml", Data: []byte(crd)})
	}
	return ch
}

const (
	ownConfigMap = `apiVersion: v1
kind: ConfigMap
metadata:
  name: settings
`
	otherNamespaceConfigMap = `apiVersion: v1
kind: ConfigMap
metadata:
  name: settings
  namespace: kube-system
`
	clusterRoleBinding = `apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRoleBinding
metadata:
  name: sample-binding
roleRef: {apiGroup: rbac.authorization.k8s.io, kind: ClusterRole, name: cluster-admin}
subjects: [{kind: ServiceAccount, name: default, namespace: team-a}]
`
	hookClusterRole = `apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata:
  name: hooked
  annotations:
    "helm.sh/hook": pre-install
rules: []
`
	sampleCRD = `apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  name: things.example.test
`
)

var _ = Describe("A release held to its Application's rules", func() {
	const appNamespace = "team-a"

	var (
		ctx    context.Context
		client *recordingKubeClient
		p      *Provider
		app    *ContextParams
	)

	BeforeEach(func() {
		ctx = context.Background()
		client = &recordingKubeClient{PrintingKubeClient: &kubefake.PrintingKubeClient{Out: io.Discard}, namespace: appNamespace}
		cfg := fakeActionConfig()
		cfg.KubeClient = client
		p = installProviderWithFake(cfg)
		app = &ContextParams{AppName: "shop", AppNamespace: appNamespace, Name: "cache", Namespace: appNamespace}

		crossNamespace, types, scope := resourcekeeper.AllowCrossNamespaceResource, resourcekeeper.AllowResourceTypes, component.RefObjectsAvailableScope
		DeferCleanup(func() {
			resourcekeeper.AllowCrossNamespaceResource, resourcekeeper.AllowResourceTypes, component.RefObjectsAvailableScope = crossNamespace, types, scope
		})
	})

	install := func(ch *chart.Chart, releaseNamespace string, velaCtx *ContextParams) error {
		_, _, _, err := p.installOrUpgradeChart(ctx, ch, "cache", releaseNamespace, map[string]interface{}{}, nil, velaCtx)
		return err
	}

	Context("with --allow-cross-namespace-resource=false", func() {
		BeforeEach(func() { resourcekeeper.AllowCrossNamespaceResource = false })

		DescribeTable("refuses the chart and writes none of what it refused",
			func(templates map[string]string, crd, refused string) {
				err := install(chartOf(templates, crd), appNamespace, app)
				Expect(err).To(MatchError(ContainSubstring("forbidden resource")))
				Expect(client.written).NotTo(ContainElement(refused))
			},
			Entry("a cluster-scoped object in its templates",
				map[string]string{"cm.yaml": ownConfigMap, "crb.yaml": clusterRoleBinding}, "", "ClusterRoleBinding/sample-binding"),
			Entry("an object in another namespace",
				map[string]string{"cm.yaml": otherNamespaceConfigMap}, "", "ConfigMap/settings"),
			Entry("a cluster-scoped object in a hook",
				map[string]string{"cm.yaml": ownConfigMap, "hook.yaml": hookClusterRole}, "", "ClusterRole/hooked"),
			Entry("a CustomResourceDefinition under crds/",
				map[string]string{"cm.yaml": ownConfigMap}, sampleCRD, "CustomResourceDefinition/things.example.test"),
		)

		It("writes nothing at all when a template is refused", func() {
			Expect(install(chartOf(map[string]string{"cm.yaml": ownConfigMap, "crb.yaml": clusterRoleBinding}, ""), appNamespace, app)).NotTo(Succeed())
			Expect(client.written).To(BeEmpty())
		})

		It("refuses a release in another namespace, before anything is fetched or written", func() {
			err := install(chartOf(map[string]string{"cm.yaml": ownConfigMap}, ""), "kube-system", app)
			Expect(err).To(MatchError(ContainSubstring("forbidden release namespace: kube-system")))
			Expect(client.written).To(BeEmpty())
			Expect(checkReleaseNamespace(app, "kube-system")).NotTo(Succeed())
			Expect(checkReleaseNamespace(app, appNamespace)).To(Succeed())
		})

		It("installs a chart that stays in the Application's namespace, without creating the namespace", func() {
			Expect(install(chartOf(map[string]string{"cm.yaml": ownConfigMap}, ""), appNamespace, app)).To(Succeed())
			Expect(client.written).To(ConsistOf("ConfigMap/settings"))
		})

		It("deletes nothing it would not create: a hook's object is deleted before it is created", func() {
			Expect(install(chartOf(map[string]string{"cm.yaml": ownConfigMap, "hook.yaml": hookClusterRole}, ""), appNamespace, app)).NotTo(Succeed())
			Expect(client.deleted).NotTo(ContainElement("ClusterRole/hooked"))
		})

		It("leaves the template engine's reads alone: the flag is about writes", func() {
			getter := stubGetter{}
			cfg := &action.Configuration{RESTClientGetter: getter}
			Expect(confine(ctx, cfg, app, appNamespace)).To(Succeed())
			Expect(cfg.RESTClientGetter).To(Equal(getter))
		})
	})

	Context("with --allow-resource-types", func() {
		It("refuses a type on the blacklist", func() {
			resourcekeeper.AllowResourceTypes = "blacklist:ConfigMap.v1"
			err := install(chartOf(map[string]string{"cm.yaml": ownConfigMap}, ""), appNamespace, app)
			Expect(err).To(MatchError(ContainSubstring("type (ConfigMap) of resource")))
			Expect(client.written).NotTo(ContainElement("ConfigMap/settings"))
		})

		It("installs the types on the whitelist, without creating the namespace", func() {
			resourcekeeper.AllowResourceTypes = "whitelist:ConfigMap.v1"
			Expect(install(chartOf(map[string]string{"cm.yaml": ownConfigMap}, ""), appNamespace, app)).To(Succeed())
			Expect(client.written).To(ConsistOf("ConfigMap/settings"))
		})
	})

	Context("with no rule set", func() {
		It("installs a chart with cluster-scoped objects, and creates the namespace", func() {
			Expect(install(chartOf(map[string]string{"cm.yaml": ownConfigMap, "crb.yaml": clusterRoleBinding}, ""), "elsewhere", app)).To(Succeed())
			Expect(client.written).To(ContainElements("Namespace/elsewhere", "ClusterRoleBinding/sample-binding", "ConfigMap/settings"))
		})

		It("leaves the template engine's reads alone", func() {
			getter := stubGetter{}
			cfg := &action.Configuration{RESTClientGetter: getter}
			Expect(confine(ctx, cfg, app, appNamespace)).To(Succeed())
			Expect(cfg.RESTClientGetter).To(Equal(getter))
		})

		It("keeps the template engine's reads to the namespace under --ref-objects-available-scope=namespace", func() {
			component.RefObjectsAvailableScope = component.RefObjectsAvailableScopeNamespace
			cfg := &action.Configuration{RESTClientGetter: stubGetter{}}
			Expect(confine(ctx, cfg, app, "elsewhere")).To(Succeed())
			Expect(cfg.RESTClientGetter).To(Equal(&namespaceReadsGetter{RESTClientGetter: stubGetter{}, namespaces: []string{appNamespace, "elsewhere"}}))
		})
	})

	It("holds a render for no Application to no rule", func() {
		resourcekeeper.AllowCrossNamespaceResource = false
		Expect(install(chartOf(map[string]string{"crb.yaml": clusterRoleBinding}, ""), "anywhere", nil)).To(Succeed())
		Expect(client.written).To(ContainElement("ClusterRoleBinding/sample-binding"))
	})
})

// stubGetter is a getter whose REST config reaches nothing.
type stubGetter struct{ action.RESTClientGetter }

var _ = Describe("Reads kept to an Application's namespaces", func() {
	// what the API server's discovery would say of the resources the paths below name
	namespaced := func(_, _, resource string) (bool, error) {
		switch resource {
		case "secrets", "deployments":
			return true, nil
		case "namespaces", "clusterroles", "customresourcedefinitions":
			return false, nil
		}
		return false, errors.New("no such resource")
	}

	DescribeTable("a path on the API server",
		func(basePath, path string, allowed bool) {
			reads := &namespaceReads{basePath: basePath, namespaces: []string{"team-a", "team-release"}, namespaced: namespaced}
			Expect(reads.allows(path)).To(Equal(allowed))
		},
		Entry("a Secret in the Application's namespace", "", "/api/v1/namespaces/team-a/secrets/db", true),
		Entry("a Secret in the release namespace", "", "/api/v1/namespaces/team-release/secrets/db", true),
		Entry("a list in the namespace", "", "/api/v1/namespaces/team-a/secrets", true),
		Entry("a grouped resource in the namespace", "", "/apis/apps/v1/namespaces/team-a/deployments/web", true),
		Entry("a Secret in another namespace", "", "/api/v1/namespaces/vela-system/secrets/cluster", false),
		Entry("a list across namespaces", "", "/api/v1/secrets", false),
		Entry("a grouped list across namespaces", "", "/apis/apps/v1/deployments", false),
		Entry("a cluster-scoped object", "", "/apis/rbac.authorization.k8s.io/v1/clusterroles/admin", true),
		Entry("a CustomResourceDefinition", "", "/apis/apiextensions.k8s.io/v1/customresourcedefinitions/things.example.test", true),
		Entry("a Namespace", "", "/api/v1/namespaces/kube-system", true),
		Entry("the list of Namespaces", "", "/api/v1/namespaces", true),
		Entry("a resource discovery does not know", "", "/api/v1/widgets", false),
		Entry("core discovery", "", "/api/v1", true),
		Entry("group discovery", "", "/apis/apps/v1", true),
		Entry("the group list", "", "/apis", true),
		Entry("the version", "", "/version", true),
		Entry("a path that is none of these", "", "/k8s/clusters/c-x/api/v1/namespaces/vela-system/secrets/cluster", false),
		Entry("under the server's path, a Secret in the namespace", "/k8s/clusters/c-x", "/k8s/clusters/c-x/api/v1/namespaces/team-a/secrets/db", true),
		Entry("under the server's path, a Secret in another namespace", "/k8s/clusters/c-x", "/k8s/clusters/c-x/api/v1/namespaces/vela-system/secrets/cluster", false),
		Entry("under the server's path, a list across namespaces", "/k8s/clusters/c-x", "/k8s/clusters/c-x/api/v1/secrets", false),
		Entry("under the server's path, discovery", "/k8s/clusters/c-x", "/k8s/clusters/c-x/api/v1", true),
		Entry("outside the server's path", "/k8s/clusters/c-x", "/api/v1/namespaces/team-a/secrets/db", false),
		Entry("a path that only starts like the server's", "/k8s/clusters/c-x", "/k8s/clusters/c-xy/api/v1/namespaces/team-a/secrets/db", false),
	)

	DescribeTable("refuses the request before it is sent",
		func(basePath string) {
			var served []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				served = append(served, r.URL.Path)
				w.WriteHeader(http.StatusOK)
			}))
			DeferCleanup(server.Close)

			getter := &namespaceReadsGetter{RESTClientGetter: hostGetter{host: server.URL + basePath}, namespaces: []string{"team-a"}}
			cfg, err := getter.ToRESTConfig()
			Expect(err).NotTo(HaveOccurred())
			httpClient, err := rest.HTTPClientFor(cfg)
			Expect(err).NotTo(HaveOccurred())

			_, err = httpClient.Get(server.URL + basePath + "/api/v1/namespaces/vela-system/secrets/cluster")
			Expect(err).To(MatchError(ContainSubstring("forbidden read")))
			Expect(served).To(BeEmpty())

			resp, err := httpClient.Get(server.URL + basePath + "/api/v1/namespaces/team-a/secrets/db")
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Body.Close()).To(Succeed())
			Expect(served).To(ConsistOf(basePath + "/api/v1/namespaces/team-a/secrets/db"))
		},
		Entry("an API server at the root of its host", ""),
		Entry("an API server under a path, as behind a proxy", "/k8s/clusters/c-x"),
	)
})

// hostGetter is a getter whose REST config reaches one host.
type hostGetter struct {
	action.RESTClientGetter
	host string
}

func (g hostGetter) ToRESTConfig() (*rest.Config, error) { return &rest.Config{Host: g.host}, nil }
