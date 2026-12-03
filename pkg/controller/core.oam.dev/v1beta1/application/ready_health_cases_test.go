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

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/condition"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/oam/testutil"
)

var _ = Describe("the Application's Ready condition", func() {
	ctx := context.Background()

	configMapApp := func(ns, name, compType string) *v1beta1.Application {
		return &v1beta1.Application{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
			Spec: v1beta1.ApplicationSpec{Components: []common.ApplicationComponent{{
				Name: name + "-cm", Type: compType,
				Properties: &runtime.RawExtension{Raw: []byte(`{"value":"one"}`)},
			}}},
		}
	}

	It("is True once the Application runs with every component healthy", func() {
		ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "ready-health-running"}}
		Expect(k8sClient.Create(ctx, ns)).Should(Succeed())
		def := cdConfigMapDefinition("ready-health-config")
		Expect(k8sClient.Create(ctx, def)).Should(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, def) })

		app := configMapApp(ns.Name, "ready-health-running", def.Name)
		Expect(k8sClient.Create(ctx, app)).Should(Succeed())
		key := client.ObjectKeyFromObject(app)
		testutil.ReconcileOnceAfterFinalizer(reconciler, reconcile.Request{NamespacedName: key})

		Expect(k8sClient.Get(ctx, key, app)).Should(Succeed())
		Expect(app.Status.Phase).Should(Equal(common.ApplicationRunning))
		ready := app.Status.GetCondition(condition.TypeReady)
		Expect(ready.Status).Should(Equal(corev1.ConditionTrue))
		Expect(ready.Reason).Should(Equal(condition.ReasonReconcileSuccess))
	})

	It("is False, naming the component, while a component is not healthy", func() {
		ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "ready-health-waiting"}}
		Expect(k8sClient.Create(ctx, ns)).Should(Succeed())
		def := cdConfigMapDefinition("ready-health-never")
		def.Spec.Status = &common.Status{
			HealthPolicy: "isHealth: false",
			CustomStatus: `message: "waiting for the bucket"`,
		}
		Expect(k8sClient.Create(ctx, def)).Should(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, def) })

		app := configMapApp(ns.Name, "ready-health-waiting", def.Name)
		Expect(k8sClient.Create(ctx, app)).Should(Succeed())
		key := client.ObjectKeyFromObject(app)
		testutil.ReconcileOnceAfterFinalizer(reconciler, reconcile.Request{NamespacedName: key})
		testutil.ReconcileOnce(reconciler, reconcile.Request{NamespacedName: key})

		Expect(k8sClient.Get(ctx, key, app)).Should(Succeed())
		Expect(app.Status.Phase).ShouldNot(Equal(common.ApplicationRunning))
		ready := app.Status.GetCondition(condition.TypeReady)
		Expect(ready.Status).Should(Equal(corev1.ConditionFalse))
		Expect(string(ready.Reason)).Should(Equal(phaseReason(app.Status.Phase)))
		Expect(ready.Message).Should(Equal("ready-health-waiting-cm: waiting for the bucket"))
	})
})
