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

package mcp

import (
	"context"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	velatypes "github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/utils/common"
	querytypes "github.com/oam-dev/kubevela/pkg/utils/types"
)

var _ = Describe("tree pass under a namespace allowlist", func() {
	fluxLabels := map[string]string{"helm.toolkit.fluxcd.io/name": "r", "helm.toolkit.fluxcd.io/namespace": "team-a"}
	deploy := func(ns string) *appsv1.Deployment {
		return &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "child", Namespace: ns, Labels: fluxLabels}}
	}

	It("turns a cluster-wide list into lists of the allowed namespaces and refuses the rest", func() {
		var listed []string
		base := fake.NewClientBuilder().WithScheme(common.Scheme).WithRESTMapper(testRESTMapper()).
			WithObjects(deploy("team-a"), deploy("team-b")).
			WithInterceptorFuncs(interceptor.Funcs{List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
				o := &client.ListOptions{}
				o.ApplyOptions(opts)
				listed = append(listed, o.Namespace)
				return c.List(ctx, list, opts...)
			}}).Build()
		cli := &allowlistTreeClient{Client: base, allowed: func(ns string) bool { return ns == "team-a" }, namespaces: []string{"team-a"}}

		list := &unstructured.UnstructuredList{}
		list.SetAPIVersion("apps/v1")
		list.SetKind("DeploymentList")
		Expect(cli.List(context.Background(), list, client.MatchingLabels(fluxLabels))).To(Succeed())
		Expect(list.Items).To(HaveLen(1))
		Expect(list.Items[0].GetNamespace()).To(Equal("team-a"))
		Expect(listed).To(Equal([]string{"team-a"}), "no cluster-wide list was sent")

		typed := &appsv1.DeploymentList{}
		// A refusal is a Forbidden error, which the tree walker skips like any
		// read it may not make, so one refused child does not lose its parent.
		Expect(kerrors.IsForbidden(cli.List(context.Background(), typed, client.InNamespace("team-b")))).To(BeTrue())
		Expect(kerrors.IsForbidden(cli.Get(context.Background(), client.ObjectKey{Namespace: "team-b", Name: "child"}, &appsv1.Deployment{}))).To(BeTrue())
		pv := &unstructured.Unstructured{}
		pv.SetAPIVersion("v1")
		pv.SetKind("PersistentVolume")
		Expect(kerrors.IsForbidden(cli.Get(context.Background(), client.ObjectKey{Name: "pv"}, pv))).To(BeTrue(), "a cluster-scoped read is outside any namespace allowlist")
		Expect(cli.Get(context.Background(), client.ObjectKey{Namespace: "team-a", Name: "child"}, &appsv1.Deployment{})).To(Succeed())
		Expect(cli.refused).To(BeNumerically(">=", 3))
	})

	It("refuses a list of a cluster-scoped kind when the mapper knows only item kinds, as an API server's does", func() {
		m := meta.NewDefaultRESTMapper(nil)
		for gvk := range common.Scheme.AllKnownTypes() {
			if strings.HasSuffix(gvk.Kind, "List") {
				continue
			}
			scope := meta.RESTScopeNamespace
			if clusterScopedTestKinds[gvk.Kind] {
				scope = meta.RESTScopeRoot
			}
			m.Add(gvk, scope)
		}
		var listed []string
		base := fake.NewClientBuilder().WithScheme(common.Scheme).WithRESTMapper(m).WithObjects(deploy("team-a")).
			WithInterceptorFuncs(interceptor.Funcs{List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
				o := &client.ListOptions{}
				o.ApplyOptions(opts)
				listed = append(listed, o.Namespace)
				return c.List(ctx, list, opts...)
			}}).Build()
		cli := &allowlistTreeClient{Client: base, allowed: func(ns string) bool { return ns == "team-a" }, namespaces: []string{"team-a"}}
		pvs := &unstructured.UnstructuredList{}
		pvs.SetAPIVersion("v1")
		pvs.SetKind("PersistentVolumeList")
		Expect(kerrors.IsForbidden(cli.List(context.Background(), pvs))).To(BeTrue())
		Expect(kerrors.IsForbidden(cli.List(context.Background(), &rbacv1.ClusterRoleList{}))).To(BeTrue())
		Expect(listed).To(BeEmpty(), "nothing cluster-scoped was listed")

		deploys := &unstructured.UnstructuredList{}
		deploys.SetAPIVersion("apps/v1")
		deploys.SetKind("DeploymentList")
		Expect(cli.List(context.Background(), deploys, client.MatchingLabels(fluxLabels))).To(Succeed())
		Expect(deploys.Items).To(HaveLen(1))
		Expect(listed).To(Equal([]string{"team-a"}))
	})

	It("passes only the tree rule ConfigMap list through in the KubeVela namespace", func() {
		base := fake.NewClientBuilder().WithScheme(common.Scheme).WithRESTMapper(testRESTMapper()).Build()
		cli := &allowlistTreeClient{Client: base, allowed: func(ns string) bool { return ns == "team-a" }, namespaces: []string{"team-a"}}
		rules := []client.ListOption{client.InNamespace(velatypes.DefaultKubeVelaNS), client.MatchingLabels{oam.LabelResourceRules: "true"}}
		Expect(cli.List(context.Background(), &corev1.ConfigMapList{}, rules...)).To(Succeed())
		Expect(kerrors.IsForbidden(cli.List(context.Background(), &corev1.SecretList{}, rules...))).To(BeTrue())
	})

	It("drops tree nodes outside the allowlist, with everything under them", func() {
		pod := &querytypes.ResourceTreeNode{Kind: "Pod", Namespace: "team-b", Name: "p"}
		applied := []querytypes.AppliedResource{{Namespace: "team-a", ResourceTree: &querytypes.ResourceTreeNode{
			Kind: "HelmRelease", Namespace: "team-a", Name: "r",
			LeafNodes: []*querytypes.ResourceTreeNode{
				{Kind: "Deployment", Namespace: "team-a", Name: "ok"},
				{Kind: "Deployment", Namespace: "team-b", Name: "child", LeafNodes: []*querytypes.ResourceTreeNode{pod}},
				{Kind: "ClusterRole", Name: "cr"},
			},
		}}}
		dropped := pruneTrees(applied, func(ns string) bool { return ns == "team-a" })
		Expect(dropped).To(Equal(3))
		Expect(applied[0].ResourceTree.LeafNodes).To(HaveLen(1))
		Expect(collectPods(applied)).To(BeEmpty(), "no log is read for a pod outside the allowlist")
	})
})
