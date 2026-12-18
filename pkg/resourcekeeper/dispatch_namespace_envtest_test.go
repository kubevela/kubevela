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
	v12 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/rand"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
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
})
