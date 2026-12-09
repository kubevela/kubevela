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
	"fmt"
	"time"

	"github.com/kubevela/pkg/cue/cuex/providers"
	"github.com/kubevela/pkg/util/singleton"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"helm.sh/helm/v3/pkg/action"
	"helm.sh/helm/v3/pkg/chart"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes"
	clientsetfake "k8s.io/client-go/kubernetes/fake"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/oam/renderscope"
)

var _ = Describe("helm releases follow the definition confinement rules", func() {
	var (
		releaseNamespaces []string
		cfg               *action.Configuration
		charts            int
	)

	BeforeEach(func() {
		scheme := runtime.NewScheme()
		Expect(v1beta1.AddToScheme(scheme)).To(Succeed())
		Expect(corev1.AddToScheme(scheme)).To(Succeed())
		mapper := meta.NewDefaultRESTMapper(nil)
		for _, k := range []string{"ConfigMap", "ResourceQuota", "ServiceAccount"} {
			mapper.Add(schema.GroupVersionKind{Version: "v1", Kind: k}, meta.RESTScopeNamespace)
		}
		mapper.Add(schema.GroupVersionKind{Group: "rbac.authorization.k8s.io", Version: "v1", Kind: "ClusterRoleBinding"}, meta.RESTScopeRoot)
		mapper.Add(schema.GroupVersionKind{Version: "v1", Kind: "Namespace"}, meta.RESTScopeRoot)
		cli := fake.NewClientBuilder().WithScheme(scheme).WithRESTMapper(mapper).WithObjects(
			&v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "shop", Namespace: "team-a"}},
			&v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "core", Namespace: "vela-system"}},
			&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "team-a"}},
			&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "vela-system"}},
			&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "shared", Annotations: map[string]string{renderscope.AnnotationWritableFrom: "team-a"}}},
		).Build()
		origKube := singleton.KubeClient.Get()
		singleton.KubeClient.Set(cli)
		DeferCleanup(func() { singleton.KubeClient.Set(origKube) })
		prevGrants := renderscope.DefaultGrants
		renderscope.DefaultGrants = renderscope.NewGrants(func() client.Reader { return cli }, 0)
		DeferCleanup(func() { renderscope.DefaultGrants = prevGrants })

		p := NewProvider()
		saveConfig, saveClient := p.actionConfigFactory, p.kubeClientFactory
		DeferCleanup(func() { p.actionConfigFactory, p.kubeClientFactory = saveConfig, saveClient })
		releaseNamespaces = nil
		cfg = fakeActionConfig()
		p.actionConfigFactory = func(_ context.Context, ns string) (*action.Configuration, error) {
			releaseNamespaces = append(releaseNamespaces, ns)
			return cfg, nil
		}
		p.kubeClientFactory = func(context.Context) (kubernetes.Interface, error) { return clientsetfake.NewSimpleClientset(), nil }
	})

	// chartWith caches a chart holding templates under a fresh name.
	chartWith := func(templates ...string) string {
		charts++
		name := fmt.Sprintf("scope-%d", charts)
		var files []*chart.File
		for i, t := range templates {
			files = append(files, &chart.File{Name: fmt.Sprintf("templates/t%d.yaml", i), Data: []byte(t)})
		}
		NewProvider().cache.Put("repo/"+sourceCacheID(name)+"/1.0.0", createChartArchive(&chart.Chart{
			Metadata: &chart.Metadata{Name: name, Version: "1.0.0"}, Templates: files,
		}), time.Hour)
		return name
	}
	const configMap = "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: cm\n"
	const quota = "apiVersion: v1\nkind: ResourceQuota\nmetadata:\n  name: starve\nspec:\n  hard:\n    pods: \"0\"\n"
	const crb = "apiVersion: rbac.authorization.k8s.io/v1\nkind: ClusterRoleBinding\nmetadata:\n  name: tenant-admin\nroleRef:\n  apiGroup: rbac.authorization.k8s.io\n  kind: ClusterRole\n  name: cluster-admin\n"

	tenantCtx := func() context.Context {
		return renderscope.WithDefinition(renderscope.WithAppNamespace(context.Background(), "team-a"),
			renderscope.DefinitionRef{Kind: "ComponentDefinition", Name: "mine", Namespace: "team-a"})
	}
	platformCtx := func(appNs string) context.Context {
		return renderscope.WithDefinition(renderscope.WithAppNamespace(context.Background(), appNs),
			renderscope.DefinitionRef{Kind: "ComponentDefinition", Name: "helmchart", Namespace: "vela-system"})
	}
	render := func(ctx context.Context, source, appName, appNs, releaseNs string, opts *RenderOptionsParams) error {
		_, err := Render(ctx, &providers.Params[RenderParams]{Params: RenderParams{
			Chart:   ChartSourceParams{Source: source, Version: "1.0.0"},
			Release: &ReleaseParams{Name: "rel", Namespace: releaseNs},
			Context: &ContextParams{AppName: appName, AppNamespace: appNs, Name: "web", Namespace: appNs},
			Options: opts,
		}})
		return err
	}

	It("refuses a tenant release into another namespace before anything is installed", func() {
		err := render(tenantCtx(), chartWith(configMap), "shop", "team-a", "vela-system", nil)
		Expect(err).Should(MatchError(ContainSubstring("writable-from")))
		Expect(releaseNamespaces).Should(BeEmpty())
	})

	It("refuses a template context naming another Application namespace", func() {
		err := render(tenantCtx(), chartWith(configMap), "core", "vela-system", "vela-system", nil)
		Expect(err).Should(MatchError(ContainSubstring(`renders for an Application in "team-a"`)))
		Expect(releaseNamespaces).Should(BeEmpty())
	})

	It("refuses cluster-scoped objects, other namespaces and built-in exclusions in a tenant chart", func() {
		Expect(render(tenantCtx(), chartWith(configMap, crb), "shop", "team-a", "team-a", nil)).Should(MatchError(ContainSubstring("cluster-scoped")))
		Expect(render(tenantCtx(), chartWith(configMap, quota), "shop", "team-a", "shared", nil)).Should(MatchError(ContainSubstring("never granted")))
		Expect(render(tenantCtx(), chartWith(configMap+"  namespace: vela-system\n"), "shop", "team-a", "team-a", nil)).Should(MatchError(ContainSubstring("vela-system")))
		_, err := action.NewGet(cfg).Run("rel")
		Expect(err).Should(HaveOccurred(), "nothing was installed")
	})

	It("installs a tenant release in its own or a granted namespace, without creating it", func() {
		opts := &RenderOptionsParams{}
		Expect(render(tenantCtx(), chartWith(configMap), "shop", "team-a", "team-a", opts)).Should(Succeed())
		Expect(opts.CreateNamespace).ShouldNot(BeNil())
		Expect(*opts.CreateNamespace).Should(BeFalse())
		Expect(render(tenantCtx(), chartWith(configMap), "shop", "team-a", "shared", nil)).Should(Succeed())
		Expect(render(tenantCtx(), chartWith(configMap), "shop", "team-a", "team-a", &RenderOptionsParams{CreateNamespace: ptr.To(true)})).
			Should(MatchError(ContainSubstring("may not create its namespace")))
	})

	It("leaves a platform release to the admission flags", func() {
		Expect(render(platformCtx("team-a"), chartWith(configMap, quota, crb), "shop", "team-a", "vela-system", nil)).Should(Succeed())
	})
})
