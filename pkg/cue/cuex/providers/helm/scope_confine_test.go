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
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/oam-dev/kubevela/pkg/legacy"
	"github.com/oam-dev/kubevela/pkg/legacy/legacytest"
	"github.com/oam-dev/kubevela/pkg/oam/renderscope"
	"github.com/oam-dev/kubevela/pkg/scopeconfine"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/pkg/errors"
	"helm.sh/helm/v3/pkg/action"
	kubefake "helm.sh/helm/v3/pkg/kube/fake"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/oam-dev/kubevela/pkg/resourcekeeper"
)

// The controller installs a check at the end of the admission chain (pkg/scopeconfine) that
// applies with the admission flags at their defaults. A Helm release goes through it too.
var _ = Describe("Helm releases under the controller's installed admission check", func() {
	var (
		p    *Provider
		kc   *countingKube
		cfg  *action.Configuration
		vctx *ContextParams
	)

	BeforeEach(func() {
		cross, types := resourcekeeper.AllowCrossNamespaceResource, resourcekeeper.AllowResourceTypes
		DeferCleanup(func() { resourcekeeper.AllowCrossNamespaceResource, resourcekeeper.AllowResourceTypes = cross, types })
		resourcekeeper.AllowCrossNamespaceResource, resourcekeeper.AllowResourceTypes = true, ""
		// stands in for scopeconfine: no ClusterRoleBinding, nothing in vela-system
		DeferCleanup(resourcekeeper.SetAdmissionCheck(func(_ context.Context, owner string, objs []*unstructured.Unstructured) error {
			for _, o := range objs {
				if o.GetKind() == "ClusterRoleBinding" || o.GetNamespace() == "vela-system" {
					return errors.Errorf("refused %s %s/%s for %s", o.GetKind(), o.GetNamespace(), o.GetName(), owner)
				}
			}
			return nil
		}))

		cfg = fakeActionConfig()
		kc = &countingKube{PrintingKubeClient: &kubefake.PrintingKubeClient{Out: io.Discard}}
		cfg.KubeClient = kc
		p = installProviderWithFake(cfg)
		p.restMapperFor = func(*action.Configuration) (meta.RESTMapper, error) { return testRESTMapper(), nil }
		vctx = &ContextParams{AppName: "shop", AppNamespace: "team-a", Name: "web"}
	})

	// No namespace creation, which Helm does before it stores the release.
	install := func(ch string, files map[string]string, releaseNamespace string) error {
		noNamespace := false
		_, _, _, err := p.installOrUpgradeChart(context.Background(), chartWith(ch, files, nil), "rel", releaseNamespace,
			map[string]interface{}{}, &RenderOptionsParams{CreateNamespace: &noNamespace}, vctx)
		return err
	}

	It("installs a chart the check admits", func() {
		Expect(install("ok", map[string]string{"cm.yaml": configMapYAML}, "team-a")).To(Succeed())
		_, err := cfg.Releases.Last("rel")
		Expect(err).NotTo(HaveOccurred(), "the release is stored")
	})

	It("refuses an object the check refuses, creating nothing, with the admission flags at their defaults", func() {
		err := install("binding", map[string]string{"cm.yaml": configMapYAML, "crb.yaml": bindingYAML}, "team-a")
		Expect(err).To(MatchError(ContainSubstring("refused ClusterRoleBinding")))
		Expect(kc.writes.Load()).To(BeZero())
	})

	It("refuses a release in a namespace the check refuses, before the chart is fetched", func() {
		var opts *RenderOptionsParams
		err := checkRelease(context.Background(), "rel", "vela-system", "team-a", &opts)
		Expect(err).To(MatchError(ContainSubstring("refused Secret vela-system/sh.helm.release.v1.rel")))
		Expect(checkRelease(context.Background(), "rel", "team-b", "team-a", &opts)).To(Succeed())
	})

	It("still refuses it at install, where Helm stores the release", func() {
		err := install("in-system", map[string]string{"cm.yaml": configMapYAML}, "vela-system")
		Expect(err).To(MatchError(ContainSubstring("vela-system")))
		Expect(kc.writes.Load()).To(BeZero())
		rels, lerr := cfg.Releases.ListReleases()
		Expect(lerr).NotTo(HaveOccurred())
		Expect(rels).To(BeEmpty())
	})
})

// Helm installs a chart's crds/ before it stores the release, so the resources of those CRDs are
// judged by them when the release is checked, not refused as kinds no cluster reports yet.
var _ = Describe("A chart's CRDs and their resources under the installed admission check", func() {
	It("installs a chart whose custom resources are of kinds its crds/ define", func() {
		cross, types := resourcekeeper.AllowCrossNamespaceResource, resourcekeeper.AllowResourceTypes
		DeferCleanup(func() { resourcekeeper.AllowCrossNamespaceResource, resourcekeeper.AllowResourceTypes = cross, types })
		resourcekeeper.AllowCrossNamespaceResource, resourcekeeper.AllowResourceTypes = true, ""
		nsCli := fake.NewClientBuilder().WithObjects(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "team-a", Annotations: map[string]string{
			scopeconfine.AnnotationAllowedClusterScopedTypes: "CustomResourceDefinition.v1.apiextensions.k8s.io"}}}).Build()
		scope := func(_ context.Context, _ string, gk schema.GroupKind) (bool, bool) {
			switch gk {
			case schema.GroupKind{Kind: "ConfigMap"}:
				return true, true
			case schema.GroupKind{Group: "apiextensions.k8s.io", Kind: "CustomResourceDefinition"}:
				return false, true
			}
			return false, false
		}
		DeferCleanup(resourcekeeper.SetAdmissionCheck(scopeconfine.NewChecker(scope, func() client.Reader { return nsCli }, time.Second).Check))

		cfg := fakeActionConfig()
		cfg.KubeClient = &countingKube{PrintingKubeClient: &kubefake.PrintingKubeClient{Out: io.Discard}}
		p := installProviderWithFake(cfg)
		p.restMapperFor = func(*action.Configuration) (meta.RESTMapper, error) { return testRESTMapper(), nil }
		vctx := &ContextParams{AppName: "shop", AppNamespace: "team-a", Name: "web"}
		crd := "apiVersion: apiextensions.k8s.io/v1\nkind: CustomResourceDefinition\nmetadata:\n  name: widgets.example.com\nspec:\n  group: example.com\n  scope: Namespaced\n  names:\n    kind: Widget\n    plural: widgets\n"
		widget := "apiVersion: example.com/v1\nkind: Widget\nmetadata:\n  name: w\n  namespace: team-a\n"
		noNamespace := false
		_, _, _, err := p.installOrUpgradeChart(context.Background(), chartWith("crd-and-cr", map[string]string{"w.yaml": widget}, map[string]string{"widget.yaml": crd}),
			"rel", "team-a", map[string]interface{}{}, &RenderOptionsParams{CreateNamespace: &noNamespace}, vctx)
		Expect(err).NotTo(HaveOccurred())
	})
})

// A release the installed check lets through under audit is reported on the Application the
// render is for.
var _ = Describe("Audited releases under the installed admission check", func() {
	It("reports each audited use on the Application", func() {
		cross, types := resourcekeeper.AllowCrossNamespaceResource, resourcekeeper.AllowResourceTypes
		DeferCleanup(func() { resourcekeeper.AllowCrossNamespaceResource, resourcekeeper.AllowResourceTypes = cross, types })
		resourcekeeper.AllowCrossNamespaceResource, resourcekeeper.AllowResourceTypes = true, ""
		prevNS, prevCS := renderscope.LegacyCrossNamespaceWrites, renderscope.LegacyClusterScopedWrites
		DeferCleanup(func() { renderscope.LegacyCrossNamespaceWrites, renderscope.LegacyClusterScopedWrites = prevNS, prevCS })
		renderscope.LegacyCrossNamespaceWrites, renderscope.LegacyClusterScopedWrites = legacy.Audit, legacy.Audit
		nsCli := fake.NewClientBuilder().WithObjects(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "team-a"}}).Build()
		scope := func(_ context.Context, _ string, gk schema.GroupKind) (bool, bool) {
			switch gk {
			case schema.GroupKind{Kind: "ConfigMap"}, schema.GroupKind{Kind: "Secret"}:
				return true, true
			case schema.GroupKind{Group: "rbac.authorization.k8s.io", Kind: "ClusterRoleBinding"}:
				return false, true
			}
			return false, false
		}
		DeferCleanup(resourcekeeper.SetAdmissionCheck(scopeconfine.NewChecker(scope, func() client.Reader { return nsCli }, time.Second).Check))

		cfg := fakeActionConfig()
		cfg.KubeClient = &countingKube{PrintingKubeClient: &kubefake.PrintingKubeClient{Out: io.Discard}}
		p := installProviderWithFake(cfg)
		p.restMapperFor = func(*action.Configuration) (meta.RESTMapper, error) { return testRESTMapper(), nil }
		vctx := &ContextParams{AppName: "shop", AppNamespace: "team-a", Name: "web"}
		app := legacytest.Application("team-a", "shop")
		ctx, rec := legacytest.WithApplication(context.Background(), app)

		var opts *RenderOptionsParams
		Expect(checkRelease(ctx, "rel", "vela-system", "team-a", &opts)).To(Succeed())
		msgs := rec.On(app)
		Expect(msgs).To(HaveLen(1))
		Expect(msgs[0]).To(ContainSubstring("Secret vela-system/sh.helm.release.v1.rel"))
		Expect(msgs[0]).To(ContainSubstring("--legacy-cross-namespace-writes=audit"))

		noNamespace := false
		_, _, _, err := p.installOrUpgradeChart(ctx, chartWith("audited", map[string]string{"cm.yaml": configMapYAML, "crb.yaml": bindingYAML}, nil),
			"rel", "team-a", map[string]interface{}{}, &RenderOptionsParams{CreateNamespace: &noNamespace}, vctx)
		Expect(err).NotTo(HaveOccurred())
		msgs = rec.On(app)
		Expect(len(msgs)).To(BeNumerically(">", 1))
		Expect(msgs[len(msgs)-1]).To(ContainSubstring("ClusterRoleBinding"))
		Expect(msgs[len(msgs)-1]).To(ContainSubstring("--legacy-cluster-scoped-writes=audit"))

		By("An uninstall's delete hooks are reported on the Application too")
		_, _, _, err = p.installOrUpgradeChart(ctx, chartWith("hooked", map[string]string{"cm.yaml": configMapYAML, "hook.yaml": hookYAML(deleteBindingYAML, "pre-delete")}, nil),
			"hooked", "team-a", map[string]interface{}{}, &RenderOptionsParams{CreateNamespace: &noNamespace}, vctx)
		Expect(err).NotTo(HaveOccurred())
		before := len(rec.On(app))
		Expect(p.uninstallLocked(ctx, cfg, "team-a", "hooked", "team-a")).To(Succeed())
		msgs = rec.On(app)
		Expect(len(msgs)).To(BeNumerically(">", before), "the audited delete hook is reported")
		Expect(msgs[len(msgs)-1]).To(ContainSubstring("ClusterRoleBinding.rbac.authorization.k8s.io delete-hook"))
	})
})

// deleteBindingYAML is a cluster-scoped object a delete hook creates.
const deleteBindingYAML = "apiVersion: rbac.authorization.k8s.io/v1\nkind: ClusterRoleBinding\nmetadata:\n  name: delete-hook\nroleRef:\n  apiGroup: rbac.authorization.k8s.io\n  kind: ClusterRole\n  name: view\n"

// A release refused for a cluster-scoped kind fails the workflow, and the grant alone does not
// run it again, so the refusal says to restart it.
var _ = Describe("A release refused for a cluster-scoped kind", func() {
	It("says to restart the workflow after the grant", func() {
		cross, types := resourcekeeper.AllowCrossNamespaceResource, resourcekeeper.AllowResourceTypes
		DeferCleanup(func() { resourcekeeper.AllowCrossNamespaceResource, resourcekeeper.AllowResourceTypes = cross, types })
		resourcekeeper.AllowCrossNamespaceResource, resourcekeeper.AllowResourceTypes = true, ""
		prevCS := renderscope.LegacyClusterScopedWrites
		DeferCleanup(func() { renderscope.LegacyClusterScopedWrites = prevCS })
		renderscope.LegacyClusterScopedWrites = legacy.Off
		nsCli := fake.NewClientBuilder().WithObjects(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "team-a"}}).Build()
		scope := func(_ context.Context, _ string, gk schema.GroupKind) (bool, bool) {
			switch gk {
			case schema.GroupKind{Kind: "ConfigMap"}, schema.GroupKind{Kind: "Secret"}:
				return true, true
			case schema.GroupKind{Group: "rbac.authorization.k8s.io", Kind: "ClusterRoleBinding"}:
				return false, true
			}
			return false, false
		}
		DeferCleanup(resourcekeeper.SetAdmissionCheck(scopeconfine.NewChecker(scope, func() client.Reader { return nsCli }, time.Second).Check))

		cfg := fakeActionConfig()
		cfg.KubeClient = &countingKube{PrintingKubeClient: &kubefake.PrintingKubeClient{Out: io.Discard}}
		p := installProviderWithFake(cfg)
		p.restMapperFor = func(*action.Configuration) (meta.RESTMapper, error) { return testRESTMapper(), nil }
		noNamespace := false
		_, _, _, err := p.installOrUpgradeChart(context.Background(), chartWith("refused", map[string]string{"crb.yaml": bindingYAML}, nil),
			"rel", "team-a", map[string]interface{}{}, &RenderOptionsParams{CreateNamespace: &noNamespace},
			&ContextParams{AppName: "shop", AppNamespace: "team-a", Name: "web"})
		Expect(err).To(MatchError(ContainSubstring(scopeconfine.AnnotationAllowedClusterScopedTypes)))
		Expect(err).To(MatchError(ContainSubstring("vela workflow restart")))
	})
})
