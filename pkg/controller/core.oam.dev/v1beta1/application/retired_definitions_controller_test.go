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
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/condition"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/oam/testutil"
)

var _ = Describe("An Application using a retired definition", func() {
	ctx := context.Background()

	It("is still deleted, and collects what it deployed", func() {
		ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "retired-definition-delete"}}
		Expect(k8sClient.Create(ctx, ns)).Should(Succeed())
		retired := &v1beta1.TraitDefinition{ObjectMeta: metav1.ObjectMeta{Name: "retired-scaler-delete", Namespace: oam.SystemDefinitionNamespace,
			Labels: map[string]string{oam.LabelDefinitionRetired: "true"}}}
		Expect(k8sClient.Create(ctx, retired)).Should(Succeed())
		config := &v1beta1.ComponentDefinition{ObjectMeta: metav1.ObjectMeta{Name: "retired-test-config-delete", Namespace: oam.SystemDefinitionNamespace},
			Spec: v1beta1.ComponentDefinitionSpec{
				Workload: common.WorkloadTypeDescriptor{Definition: common.WorkloadGVK{APIVersion: "v1", Kind: "ConfigMap"}},
				Schematic: &common.Schematic{CUE: &common.CUE{Template: `output: {
	apiVersion: "v1"
	kind:       "ConfigMap"
	metadata: name: context.name
	data: value: parameter.value
}
parameter: value: string`}}}}
		Expect(k8sClient.Create(ctx, config)).Should(Succeed())
		app := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "shop", Namespace: ns.Name}, Spec: v1beta1.ApplicationSpec{
			Components: []common.ApplicationComponent{{Name: "web", Type: config.Name,
				Properties: &runtime.RawExtension{Raw: []byte(`{"value":"one"}`)}}}}}
		Expect(k8sClient.Create(ctx, app)).Should(Succeed())
		key := client.ObjectKeyFromObject(app)
		testutil.ReconcileOnceAfterFinalizer(reconciler, reconcile.Request{NamespacedName: key})
		cmKey := client.ObjectKey{Namespace: ns.Name, Name: "web"}
		Expect(k8sClient.Get(ctx, cmKey, &corev1.ConfigMap{})).Should(Succeed())

		Expect(k8sClient.Get(ctx, key, app)).Should(Succeed())
		app.Spec.Components[0].Traits = []common.ApplicationTrait{{Type: retired.Name}}
		Expect(k8sClient.Update(ctx, app)).Should(Succeed())
		_, err := reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: key})
		Expect(err).Should(HaveOccurred())

		Expect(k8sClient.Delete(ctx, app)).Should(Succeed())
		Eventually(func() bool {
			_, _ = reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: key})
			return kerrors.IsNotFound(k8sClient.Get(ctx, key, &v1beta1.Application{}))
		}, 15*time.Second, 500*time.Millisecond).Should(BeTrue())
		Eventually(func() bool {
			return kerrors.IsNotFound(k8sClient.Get(ctx, cmKey, &corev1.ConfigMap{}))
		}, 15*time.Second, 500*time.Millisecond).Should(BeTrue())

		Expect(k8sClient.Delete(ctx, retired)).Should(Succeed())
		Expect(k8sClient.Delete(ctx, config)).Should(Succeed())
	})

	It("stops reconciling and leaves what it deployed running", func() {
		ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "retired-definition"}}
		Expect(k8sClient.Create(ctx, ns)).Should(Succeed())
		retired := &v1beta1.TraitDefinition{ObjectMeta: metav1.ObjectMeta{Name: "retired-scaler", Namespace: oam.SystemDefinitionNamespace,
			Labels: map[string]string{oam.LabelDefinitionRetired: "true"}}}
		Expect(k8sClient.Create(ctx, retired)).Should(Succeed())
		config := &v1beta1.ComponentDefinition{ObjectMeta: metav1.ObjectMeta{Name: "retired-test-config", Namespace: oam.SystemDefinitionNamespace},
			Spec: v1beta1.ComponentDefinitionSpec{
				Workload: common.WorkloadTypeDescriptor{Definition: common.WorkloadGVK{APIVersion: "v1", Kind: "ConfigMap"}},
				Schematic: &common.Schematic{CUE: &common.CUE{Template: `output: {
	apiVersion: "v1"
	kind:       "ConfigMap"
	metadata: name: context.name
	data: value: parameter.value
}
parameter: value: string`}}}}
		Expect(k8sClient.Create(ctx, config)).Should(Succeed())

		app := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "shop", Namespace: ns.Name}, Spec: v1beta1.ApplicationSpec{
			Components: []common.ApplicationComponent{{Name: "web", Type: "retired-test-config",
				Properties: &runtime.RawExtension{Raw: []byte(`{"value":"one"}`)}}}}}
		Expect(k8sClient.Create(ctx, app)).Should(Succeed())
		key := client.ObjectKeyFromObject(app)
		testutil.ReconcileOnceAfterFinalizer(reconciler, reconcile.Request{NamespacedName: key})
		Expect(k8sClient.Get(ctx, key, app)).Should(Succeed())
		Expect(app.Status.Phase).Should(Equal(common.ApplicationRunning))
		Expect(app.Status.GetCondition("DefinitionsActive").Status).Should(Equal(corev1.ConditionUnknown), "set only once a retired definition has stopped it")
		Expect(k8sClient.Get(ctx, client.ObjectKey{Namespace: ns.Name, Name: "web"}, &corev1.ConfigMap{})).Should(Succeed())

		By("adding the retired trait, past the webhook")
		app.Spec.Components[0].Traits = []common.ApplicationTrait{{Type: "retired-scaler"}}
		app.Spec.Components[0].Properties = &runtime.RawExtension{Raw: []byte(`{"value":"two"}`)}
		Expect(k8sClient.Update(ctx, app)).Should(Succeed())
		_, err := reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: key})
		Expect(err).Should(HaveOccurred())

		Expect(k8sClient.Get(ctx, key, app)).Should(Succeed())
		Expect(app.Status.Phase).Should(Equal(common.ApplicationUnhealthy))
		cond := app.Status.GetCondition("DefinitionsActive")
		Expect(cond.Status).Should(Equal(corev1.ConditionFalse))
		Expect(cond.Message).Should(ContainSubstring("uses retired definitions: trait retired-scaler"))
		Expect(string(cond.Reason)).Should(Equal("DefinitionRetired"))
		ready := app.Status.GetCondition(condition.TypeReady)
		Expect(ready.Status).Should(Equal(corev1.ConditionFalse))
		Expect(string(ready.Reason)).Should(Equal("DefinitionRetired"), "Ready carries the reason of the condition that stopped it")

		cm := &corev1.ConfigMap{}
		Expect(k8sClient.Get(ctx, client.ObjectKey{Namespace: ns.Name, Name: "web"}, cm)).Should(Succeed())
		Expect(cm.Data["value"]).Should(Equal("one"), "nothing rendered or dispatched")

		By("removing the use resumes it")
		app.Spec.Components[0].Traits = nil
		Expect(k8sClient.Update(ctx, app)).Should(Succeed())
		testutil.ReconcileRetry(reconciler, reconcile.Request{NamespacedName: key})
		Expect(k8sClient.Get(ctx, key, app)).Should(Succeed())
		Expect(app.Status.Phase).Should(Equal(common.ApplicationRunning))
		Expect(app.Status.GetCondition("DefinitionsActive").Status).Should(Equal(corev1.ConditionTrue))

		Expect(k8sClient.Delete(ctx, app)).Should(Succeed())
		Expect(k8sClient.Delete(ctx, retired)).Should(Succeed())
		Expect(k8sClient.Delete(ctx, config)).Should(Succeed())
	})
})
