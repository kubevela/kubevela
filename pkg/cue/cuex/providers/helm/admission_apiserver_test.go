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
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"helm.sh/helm/v3/pkg/action"
	"helm.sh/helm/v3/pkg/chart"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/discovery/cached/memory"
	"k8s.io/client-go/kubernetes"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"

	"github.com/oam-dev/kubevela/pkg/component"
	"github.com/oam-dev/kubevela/pkg/resourcekeeper"
)

// The specs here install charts into an API server with Helm's own kube client and template
// engine, the ones a cluster install uses, and then ask the API server what exists.
var _ = Describe("A release held to its Application's rules, in an API server", Ordered, ContinueOnFailure, func() {
	const (
		appNamespace   = "team-a"
		otherNamespace = "team-b"
	)

	var (
		ctx     = context.Background()
		cluster client.Client
		p       *Provider
		app     = &ContextParams{AppName: "shop", AppNamespace: appNamespace, Name: "cache", Namespace: appNamespace}
	)

	BeforeAll(func() {
		env := &envtest.Environment{ControlPlaneStartTimeout: time.Minute, ControlPlaneStopTimeout: time.Minute}
		cfg, err := env.Start()
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { Expect(env.Stop()).To(Succeed()) })

		scheme := runtime.NewScheme()
		Expect(clientgoscheme.AddToScheme(scheme)).To(Succeed())
		Expect(apiextensionsv1.AddToScheme(scheme)).To(Succeed())
		cluster, err = client.New(cfg, client.Options{Scheme: scheme})
		Expect(err).NotTo(HaveOccurred())

		for _, name := range []string{appNamespace, otherNamespace} {
			Expect(cluster.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: name}})).To(Succeed())
		}
		for _, namespace := range []string{appNamespace, otherNamespace} {
			Expect(cluster.Create(ctx, &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Name: "db", Namespace: namespace},
				StringData: map[string]string{"owner": namespace},
			})).To(Succeed())
		}

		// The provider as the controller builds it, over this API server.
		dc, err := discovery.NewDiscoveryClientForConfig(cfg)
		Expect(err).NotTo(HaveOccurred())
		getter := &clusterRESTClientGetter{config: cfg, discovery: memory.NewMemCacheClient(dc)}
		clientset, err := kubernetes.NewForConfig(cfg)
		Expect(err).NotTo(HaveOccurred())
		p = NewProviderWithConfig(nil)
		p.kubeClientFactory = func(context.Context) (kubernetes.Interface, error) { return clientset, nil }
		p.actionConfigFactory = func(_ context.Context, namespace string) (*action.Configuration, error) {
			actionConfig := &action.Configuration{}
			err := actionConfig.Init(inReleaseNamespace(getter, namespace), namespace, "secret", func(string, ...interface{}) {})
			return actionConfig, err
		}
	})

	BeforeEach(func() {
		crossNamespace, scope := resourcekeeper.AllowCrossNamespaceResource, component.RefObjectsAvailableScope
		DeferCleanup(func() {
			resourcekeeper.AllowCrossNamespaceResource, component.RefObjectsAvailableScope = crossNamespace, scope
		})
	})

	install := func(release string, ch *chart.Chart, releaseNamespace string) error {
		_, _, _, err := p.installOrUpgradeChart(ctx, ch, release, releaseNamespace, map[string]interface{}{}, nil, app)
		return err
	}

	absent := func(obj client.Object) {
		GinkgoHelper()
		err := cluster.Get(ctx, client.ObjectKeyFromObject(obj), obj)
		Expect(apierrors.IsNotFound(err)).To(BeTrue(), "expected %T %s to be absent, got: %v", obj, obj.GetName(), err)
	}

	configMap := func(name string) string {
		return fmt.Sprintf("apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: %s\n", name)
	}
	binding := func(name string) string {
		return fmt.Sprintf(`apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRoleBinding
metadata:
  name: %s
roleRef: {apiGroup: rbac.authorization.k8s.io, kind: ClusterRole, name: cluster-admin}
subjects: [{kind: ServiceAccount, name: default, namespace: team-a}]
`, name)
	}
	const (
		hookRole = `apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata:
  name: hooked
  annotations:
    "helm.sh/hook": pre-install
rules: []
`
		widgetCRD = `apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  name: widgets.example.test
spec:
  group: example.test
  names: {kind: Widget, plural: widgets}
  scope: Namespaced
  versions:
  - name: v1
    served: true
    storage: true
    schema: {openAPIV3Schema: {type: object, x-kubernetes-preserve-unknown-fields: true}}
`
		// reads a Secret through the template engine's lookup and copies what it found
		lookupTemplate = `apiVersion: v1
kind: ConfigMap
metadata:
  name: %s
data:
  owner: {{ (lookup "v1" "Secret" %q "db").data.owner | b64dec | quote }}
`
	)

	Context("with --allow-cross-namespace-resource=false", func() {
		BeforeEach(func() { resourcekeeper.AllowCrossNamespaceResource = false })

		It("leaves no cluster-scoped object from a chart's templates, nor the rest of the chart", func() {
			err := install("templated", chartOf(map[string]string{"cm.yaml": configMap("beside-binding"), "crb.yaml": binding("from-templates")}, ""), appNamespace)
			Expect(err).To(MatchError(ContainSubstring("forbidden resource")))
			absent(&rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: "from-templates"}})
			absent(&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "beside-binding", Namespace: appNamespace}})
		})

		It("leaves no cluster-scoped object from a hook", func() {
			err := install("hooked", chartOf(map[string]string{"cm.yaml": configMap("beside-hook"), "hook.yaml": hookRole}, ""), appNamespace)
			Expect(err).To(MatchError(ContainSubstring("forbidden resource")))
			absent(&rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: "hooked"}})
		})

		It("leaves no CustomResourceDefinition from crds/", func() {
			err := install("with-crd", chartOf(map[string]string{"cm.yaml": configMap("beside-crd")}, widgetCRD), appNamespace)
			Expect(err).To(MatchError(ContainSubstring("forbidden resource")))
			absent(&apiextensionsv1.CustomResourceDefinition{ObjectMeta: metav1.ObjectMeta{Name: "widgets.example.test"}})
		})

		It("leaves no object in another namespace", func() {
			elsewhere := "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: stray\n  namespace: " + otherNamespace + "\n"
			err := install("straying", chartOf(map[string]string{"cm.yaml": elsewhere}, ""), appNamespace)
			Expect(err).To(MatchError(ContainSubstring("forbidden resource")))
			absent(&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "stray", Namespace: otherNamespace}})
		})

		It("neither installs into nor creates another namespace", func() {
			err := install("abroad", chartOf(map[string]string{"cm.yaml": configMap("abroad")}, ""), "team-new")
			Expect(err).To(MatchError(ContainSubstring("forbidden release namespace: team-new")))
			absent(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "team-new"}})
		})

		It("does not delete a cluster-scoped object a hook names", func() {
			kept := &rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: "kept"}}
			Expect(cluster.Create(ctx, kept)).To(Succeed())
			DeferCleanup(func() { Expect(cluster.Delete(ctx, kept)).To(Succeed()) })

			hook := strings.Replace(hookRole, "name: hooked", "name: kept", 1)
			err := install("unhooking", chartOf(map[string]string{"cm.yaml": configMap("beside-kept"), "hook.yaml": hook}, ""), appNamespace)
			Expect(err).To(MatchError(ContainSubstring("forbidden resource")))
			Expect(cluster.Get(ctx, client.ObjectKeyFromObject(kept), &rbacv1.ClusterRole{})).To(Succeed())
		})

		It("leaves what a template reads to --ref-objects-available-scope", func() {
			Expect(install("reading-across", chartOf(map[string]string{"cm.yaml": fmt.Sprintf(lookupTemplate, "read-across", otherNamespace)}, ""), appNamespace)).To(Succeed())
			copied := &corev1.ConfigMap{}
			Expect(cluster.Get(ctx, client.ObjectKey{Namespace: appNamespace, Name: "read-across"}, copied)).To(Succeed())
			Expect(copied.Data).To(HaveKeyWithValue("owner", otherNamespace))
		})

		It("refuses an upgrade that adds a cluster-scoped object, and keeps what was installed", func() {
			Expect(install("growing", chartOf(map[string]string{"cm.yaml": configMap("grown")}, ""), appNamespace)).To(Succeed())
			Expect(cluster.Get(ctx, client.ObjectKey{Namespace: appNamespace, Name: "grown"}, &corev1.ConfigMap{})).To(Succeed())

			next := chartOf(map[string]string{"cm.yaml": configMap("grown"), "crb.yaml": binding("from-upgrade")}, "")
			next.Metadata.Version = "1.0.1"
			Expect(install("growing", next, appNamespace)).To(MatchError(ContainSubstring("forbidden resource")))
			absent(&rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: "from-upgrade"}})
			Expect(cluster.Get(ctx, client.ObjectKey{Namespace: appNamespace, Name: "grown"}, &corev1.ConfigMap{})).To(Succeed())
		})
	})

	Context("with --ref-objects-available-scope=namespace", func() {
		BeforeEach(func() { component.RefObjectsAvailableScope = component.RefObjectsAvailableScopeNamespace })

		It("does not let a template read a Secret in another namespace", func() {
			err := install("peeking", chartOf(map[string]string{"cm.yaml": fmt.Sprintf(lookupTemplate, "peeked", otherNamespace)}, ""), appNamespace)
			Expect(err).To(MatchError(ContainSubstring("forbidden read")))
			absent(&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "peeked", Namespace: appNamespace}})
		})

		It("does not let a template list Secrets across namespaces", func() {
			across := "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: listed\ndata:\n  count: {{ len (lookup \"v1\" \"Secret\" \"\" \"\").items | quote }}\n"
			err := install("listing", chartOf(map[string]string{"cm.yaml": across}, ""), appNamespace)
			Expect(err).To(MatchError(ContainSubstring("forbidden read")))
			absent(&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "listed", Namespace: appNamespace}})
		})

		It("lets a template read a Secret in the Application's namespace", func() {
			Expect(install("reading", chartOf(map[string]string{"cm.yaml": fmt.Sprintf(lookupTemplate, "read", appNamespace)}, ""), appNamespace)).To(Succeed())
			copied := &corev1.ConfigMap{}
			Expect(cluster.Get(ctx, client.ObjectKey{Namespace: appNamespace, Name: "read"}, copied)).To(Succeed())
			Expect(copied.Data).To(HaveKeyWithValue("owner", appNamespace))
		})

		It("lets a template read cluster-scoped objects, such as a Namespace", func() {
			exists := "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: checked\ndata:\n  found: {{ (lookup \"v1\" \"Namespace\" \"\" \"" + otherNamespace + "\").metadata.name | quote }}\n"
			Expect(install("checking", chartOf(map[string]string{"cm.yaml": exists}, ""), appNamespace)).To(Succeed())
			copied := &corev1.ConfigMap{}
			Expect(cluster.Get(ctx, client.ObjectKey{Namespace: appNamespace, Name: "checked"}, copied)).To(Succeed())
			Expect(copied.Data).To(HaveKeyWithValue("found", otherNamespace))
		})

		It("lets a release in another namespace read that namespace", func() {
			Expect(install("abroad-reading", chartOf(map[string]string{"cm.yaml": fmt.Sprintf(lookupTemplate, "read-abroad", otherNamespace)}, ""), otherNamespace)).To(Succeed())
			copied := &corev1.ConfigMap{}
			Expect(cluster.Get(ctx, client.ObjectKey{Namespace: otherNamespace, Name: "read-abroad"}, copied)).To(Succeed())
			Expect(copied.Data).To(HaveKeyWithValue("owner", otherNamespace))
		})
	})

	Context("with no rule set", func() {
		It("installs a chart's cluster-scoped objects and lets a template read another namespace", func() {
			ch := chartOf(map[string]string{
				"crb.yaml": binding("unconfined"),
				"cm.yaml":  fmt.Sprintf(lookupTemplate, "unconfined", otherNamespace),
			}, "")
			Expect(install("unconfined", ch, appNamespace)).To(Succeed())

			created := &rbacv1.ClusterRoleBinding{}
			Expect(cluster.Get(ctx, client.ObjectKey{Name: "unconfined"}, created)).To(Succeed())
			DeferCleanup(func() { Expect(cluster.Delete(ctx, created)).To(Succeed()) })
			copied := &corev1.ConfigMap{}
			Expect(cluster.Get(ctx, client.ObjectKey{Namespace: appNamespace, Name: "unconfined"}, copied)).To(Succeed())
			Expect(copied.Data).To(HaveKeyWithValue("owner", otherNamespace))
		})
	})
})
