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

package resourcekeeper

import (
	"context"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	v1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	v12 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/rand"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/utils/common"
)

// These need a real API server: the fake client does not check that a namespace exists.
var _ = Describe("Dispatch a Namespace together with objects in it", func() {
	var (
		ctx    context.Context
		suffix string
		rk     ResourceKeeper
	)
	object := func(kind, namespace, name string) *unstructured.Unstructured {
		o := &unstructured.Unstructured{}
		o.SetAPIVersion("v1")
		o.SetKind(kind)
		o.SetNamespace(namespace)
		o.SetName(name)
		return o
	}

	// slowNamespaceClient creates Namespaces slowly. The API server waits 50ms for a missing
	// namespace, so an object applied before its slower Namespace is refused.
	slowNamespaceClient := func() client.Client {
		c, err := client.NewWithWatch(testEnv.Config, client.Options{Scheme: common.Scheme})
		Expect(err).Should(Succeed())
		return interceptor.NewClient(c, interceptor.Funcs{
			Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
				if obj.GetObjectKind().GroupVersionKind().Kind == "Namespace" && len((&client.CreateOptions{}).ApplyOptions(opts).DryRun) == 0 {
					time.Sleep(500 * time.Millisecond)
				}
				return c.Create(ctx, obj, opts...)
			},
		})
	}
	// owned labels o as the Application's: the test owner does not label what it applies.
	owned := func(o *unstructured.Unstructured) *unstructured.Unstructured {
		o.SetLabels(map[string]string{oam.LabelAppName: "ns-batch-" + suffix, oam.LabelAppNamespace: "default"})
		return o
	}

	BeforeEach(func() {
		ctx = context.Background()
		// envtest never finishes deleting a namespace, so each run takes new names
		suffix = rand.String(8)
		var err error
		rk, err = newAppKeeper(ctx, testClient, &v1beta1.Application{
			ObjectMeta: v12.ObjectMeta{Name: "ns-batch-" + suffix, Namespace: "default", Generation: 1},
		}, Policies{})
		Expect(err).Should(Succeed())
	})

	It("applies them all in one dispatch", func() {
		ns := "in-batch-" + suffix
		Expect(rk.Dispatch(ctx, []*unstructured.Unstructured{
			object("ConfigMap", ns, "settings"),
			object("ServiceAccount", ns, "runner"),
			object("Namespace", "", ns),
		}, nil)).Should(Succeed())
		Expect(testClient.Get(ctx, types.NamespacedName{Namespace: ns, Name: "settings"}, &v1.ConfigMap{})).Should(Succeed())
		Expect(testClient.Get(ctx, types.NamespacedName{Namespace: ns, Name: "runner"}, &v1.ServiceAccount{})).Should(Succeed())
	})

	It("applies them again on the next reconcile", func() {
		ns := "in-batch-" + suffix
		batch := func() []*unstructured.Unstructured {
			return []*unstructured.Unstructured{owned(object("ConfigMap", ns, "settings")), owned(object("Namespace", "", ns))}
		}
		Expect(rk.Dispatch(ctx, batch(), nil)).Should(Succeed())
		Expect(rk.Dispatch(ctx, batch(), nil)).Should(Succeed())
	})

	It("waits for the Namespace before applying the objects in it", func() {
		var err error
		slow := slowNamespaceClient()
		rk, err = newAppKeeper(ctx, slow, &v1beta1.Application{
			ObjectMeta: v12.ObjectMeta{Name: "ns-slow-" + suffix, Namespace: "default", Generation: 1},
		}, Policies{})
		Expect(err).Should(Succeed())
		ns := "in-batch-" + suffix
		Expect(rk.Dispatch(ctx, []*unstructured.Unstructured{
			object("ConfigMap", ns, "settings"),
			object("Namespace", "", ns),
		}, nil)).Should(Succeed())
		Expect(testClient.Get(ctx, types.NamespacedName{Namespace: ns, Name: "settings"}, &v1.ConfigMap{})).Should(Succeed())
	})

	It("also applies Namespaces first with the dry run off", func() {
		var err error
		rk, err = newAppKeeper(ctx, slowNamespaceClient(), &v1beta1.Application{
			ObjectMeta: v12.ObjectMeta{Name: "ns-nodry-" + suffix, Namespace: "default", Generation: 1},
		}, Policies{}, Options{PreDispatchDryRun: func() bool { return false }})
		Expect(err).Should(Succeed())
		ns := "in-batch-" + suffix
		Expect(rk.Dispatch(ctx, []*unstructured.Unstructured{
			object("ConfigMap", ns, "settings"),
			object("Namespace", "", ns),
		}, nil)).Should(Succeed())
		Expect(testClient.Get(ctx, types.NamespacedName{Namespace: ns, Name: "settings"}, &v1.ConfigMap{})).Should(Succeed())
	})

	// A limitation of the dry run: the API server refuses an object in a missing namespace
	// before it validates it, so the dry run cannot see that it is invalid.
	It("refuses an invalid object in a batch Namespace only when applying it", func() {
		ns := "in-batch-" + suffix
		batch := func() []*unstructured.Unstructured {
			return []*unstructured.Unstructured{
				owned(object("Namespace", "", ns)),
				owned(object("ConfigMap", ns, "settings")),
				owned(object("ConfigMap", ns, "Not_A_Valid_Name")),
			}
		}
		err := rk.Dispatch(ctx, batch(), nil)
		Expect(err).Should(MatchError(ContainSubstring(`"Not_A_Valid_Name" is invalid`)))
		Expect(err).ShouldNot(MatchError(ContainSubstring("pre-dispatch dryrun failed")))
		Expect(testClient.Get(ctx, types.NamespacedName{Name: ns}, &v1.Namespace{})).Should(Succeed())
		Expect(testClient.Get(ctx, types.NamespacedName{Namespace: ns, Name: "settings"}, &v1.ConfigMap{})).Should(Succeed())

		// once the Namespace exists, the dry run sees the invalid object again
		Expect(rk.Dispatch(ctx, batch(), nil)).Should(MatchError(And(
			ContainSubstring("pre-dispatch dryrun failed"),
			ContainSubstring(`"Not_A_Valid_Name" is invalid`))))
	})

	It("still refuses an object whose namespace is not in the batch", func() {
		ns, missing := "in-batch-"+suffix, "missing-"+suffix
		err := rk.Dispatch(ctx, []*unstructured.Unstructured{
			object("Namespace", "", ns),
			object("ConfigMap", missing, "settings"),
		}, nil)
		Expect(err).Should(MatchError(And(
			ContainSubstring("pre-dispatch dryrun failed"),
			ContainSubstring(`namespaces "`+missing+`" not found`))))
		Expect(kerrors.IsNotFound(testClient.Get(ctx, types.NamespacedName{Name: ns}, &v1.Namespace{}))).Should(BeTrue(),
			"a refused dry run must apply nothing")
	})

	It("still refuses an object in a batch Namespace for a reason other than the Namespace", func() {
		ns := "in-batch-" + suffix
		unknown := &unstructured.Unstructured{}
		unknown.SetAPIVersion("example.com/v1")
		unknown.SetKind("Unknown")
		unknown.SetNamespace(ns)
		unknown.SetName("thing")
		Expect(rk.Dispatch(ctx, []*unstructured.Unstructured{object("Namespace", "", ns), unknown}, nil)).
			Should(MatchError(And(
				ContainSubstring("pre-dispatch dryrun failed"),
				ContainSubstring(`no matches for kind "Unknown"`))))
		Expect(kerrors.IsNotFound(testClient.Get(ctx, types.NamespacedName{Name: ns}, &v1.Namespace{}))).Should(BeTrue(),
			"a refused dry run must apply nothing")
	})

	It("still refuses an object whose namespace is created in another cluster", func() {
		ns := "in-batch-" + suffix
		cm := object("ConfigMap", ns, "settings")
		cm.SetLabels(map[string]string{oam.LabelAppCluster: "other"})
		Expect(rk.Dispatch(ctx, []*unstructured.Unstructured{object("Namespace", "", ns), cm}, nil)).
			Should(MatchError(And(
				ContainSubstring("pre-dispatch dryrun failed"),
				ContainSubstring(`namespaces "`+ns+`" not found`))))
	})

	It("still refuses an invalid object that is in an existing namespace", func() {
		ns := "in-batch-" + suffix
		err := rk.Dispatch(ctx, []*unstructured.Unstructured{
			object("Namespace", "", ns),
			object("ConfigMap", "default", "Not_A_Valid_Name"),
		}, nil)
		Expect(err).Should(MatchError(And(
			ContainSubstring("pre-dispatch dryrun failed"),
			ContainSubstring(`"Not_A_Valid_Name" is invalid`))))
	})
})
