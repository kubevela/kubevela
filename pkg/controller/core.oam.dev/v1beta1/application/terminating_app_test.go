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

package application

import (
	"context"
	"encoding/json"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/oam/testutil"
	"github.com/oam-dev/kubevela/pkg/oam/util"
)

const foreignFinalizer = "example.com/hold"

func createNamespaceAndNormalWorker(ctx context.Context, namespace string) {
	Expect(k8sClient.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: namespace}})).
		Should(SatisfyAny(BeNil(), &util.AlreadyExistMatcher{}))
	ncd := &v1beta1.ComponentDefinition{}
	raw, err := yaml.YAMLToJSON([]byte(normalCompDefYaml))
	Expect(err).Should(BeNil())
	Expect(json.Unmarshal(raw, ncd)).Should(BeNil())
	Expect(k8sClient.Create(ctx, ncd)).Should(SatisfyAny(BeNil(), &util.AlreadyExistMatcher{}))
}

var _ = Describe("Test a terminating application", func() {
	ctx := context.TODO()
	namespace := "terminating-app"

	BeforeEach(func() { createNamespaceAndNormalWorker(ctx, namespace) })

	// heldWithoutController deploys an app, then does what its author can: drops the controller's
	// finalizer, keeps another one, and deletes it. The app stays stored and terminating, and the
	// controller never cleaned up.
	heldWithoutController := func(name string) types.NamespacedName {
		key := types.NamespacedName{Namespace: namespace, Name: name}
		app := getApp(name, namespace, "normal-worker")
		app.Spec.Components[0].Name = name
		app.Finalizers = []string{foreignFinalizer}
		Expect(k8sClient.Create(ctx, app)).Should(BeNil())
		_, err := testutil.ReconcileOnceAfterFinalizer(reconciler, ctrl.Request{NamespacedName: key})
		Expect(err).Should(BeNil())
		Expect(k8sClient.Get(ctx, key, app)).Should(BeNil())
		Expect(app.Status.LatestRevision).ShouldNot(BeNil())
		Expect(app.Status.LatestRevision.Name).Should(Equal(name + "-v1"))

		app.Finalizers = []string{foreignFinalizer}
		Expect(k8sClient.Update(ctx, app)).Should(BeNil())
		Expect(k8sClient.Delete(ctx, app)).Should(BeNil())
		return key
	}

	// A reconcile that fails would leave nothing rendered too: each one must succeed.
	reconcileOK := func(key types.NamespacedName) {
		_, err := reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: key})
		Expect(err).Should(BeNil())
	}

	release := func(key types.NamespacedName) {
		app := &v1beta1.Application{}
		Expect(k8sClient.Get(ctx, key, app)).Should(BeNil())
		app.Finalizers = nil
		Expect(k8sClient.Update(ctx, app)).Should(BeNil())
	}

	It("is not rendered once the controller's finalizer is gone", func() {
		key := heldWithoutController("held")
		defer release(key)

		app := &v1beta1.Application{}
		Expect(k8sClient.Get(ctx, key, app)).Should(BeNil())
		app.Spec.Components[0].Properties = &runtime.RawExtension{Raw: []byte(`{"cmd":["sleep","2000"],"image":"busybox"}`)}
		Expect(k8sClient.Update(ctx, app)).Should(BeNil())
		reconcileOK(key)
		reconcileOK(key)

		revs := &v1beta1.ApplicationRevisionList{}
		Expect(k8sClient.List(ctx, revs, client.InNamespace(namespace), client.MatchingLabels{oam.LabelAppName: key.Name})).Should(BeNil())
		names := []string{}
		for _, r := range revs.Items {
			names = append(names, r.Name)
		}
		Expect(names).Should(ConsistOf(key.Name+"-v1"), "no revision is made for a terminating application")
		deploy := &appsv1.Deployment{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Namespace: namespace, Name: key.Name}, deploy)).Should(BeNil())
		Expect(deploy.Spec.Template.Spec.Containers[0].Command).ShouldNot(ContainElement("2000"),
			"nothing is dispatched for a terminating application")
		Expect(k8sClient.Get(ctx, key, app)).Should(BeNil())
		Expect(app.Finalizers).Should(Equal([]string{foreignFinalizer}), "the controller's finalizer is not added back")
	})

	It("keeps its workflow restart annotation", func() {
		key := heldWithoutController("held-restart")
		defer release(key)

		app := &v1beta1.Application{}
		Expect(k8sClient.Get(ctx, key, app)).Should(BeNil())
		metav1.SetMetaDataAnnotation(&app.ObjectMeta, oam.AnnotationWorkflowRestart, "true")
		Expect(k8sClient.Update(ctx, app)).Should(BeNil())
		reconcileOK(key)

		Expect(k8sClient.Get(ctx, key, app)).Should(BeNil())
		Expect(app.Annotations).Should(HaveKeyWithValue(oam.AnnotationWorkflowRestart, "true"),
			"the controller does not write to a terminating application")
	})
})
