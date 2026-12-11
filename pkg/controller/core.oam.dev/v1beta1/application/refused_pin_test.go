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
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/oam/testutil"
)

// An Application pinned to revision 3 of a definition that then sets spec.version, with no 3.x
// release, as it stands after an upgrade to a controller that reads @v3 as a version.
var _ = Describe("An Application whose numbered pin no release matches", func() {
	ctx := context.Background()

	revisionOf := func(def *v1beta1.ComponentDefinition, name string, number int64) *v1beta1.DefinitionRevision {
		embedded := def.DeepCopy()
		embedded.ResourceVersion = ""
		return &v1beta1.DefinitionRevision{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: oam.SystemDefinitionNamespace,
				Labels: map[string]string{oam.LabelComponentDefinitionName: def.Name}},
			Spec: v1beta1.DefinitionRevisionSpec{Revision: number, DefinitionType: common.ComponentType,
				ComponentDefinition: *embedded},
		}
	}

	// running creates the definition and its revision 3, and an Application of the given
	// annotations that pins it, and reconciles the Application until it runs.
	running := func(nsName string, annotations map[string]string) (*v1beta1.ComponentDefinition, *v1beta1.Application, client.ObjectKey) {
		Expect(k8sClient.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: nsName}})).Should(Succeed())
		def := cdConfigMapDefinition(nsName + "-cm")
		Expect(k8sClient.Create(ctx, def)).Should(Succeed())
		Expect(k8sClient.Create(ctx, revisionOf(def, def.Name+"-v3", 3))).Should(Succeed())
		app := &v1beta1.Application{
			ObjectMeta: metav1.ObjectMeta{Name: "pinned", Namespace: nsName, Annotations: annotations},
			Spec: v1beta1.ApplicationSpec{Components: []common.ApplicationComponent{{Name: "web", Type: def.Name + "@v3",
				Properties: &runtime.RawExtension{Raw: []byte(`{"value":"one"}`)}}}}}
		Expect(k8sClient.Create(ctx, app)).Should(Succeed())
		key := client.ObjectKeyFromObject(app)
		Eventually(func(g Gomega) {
			_, _ = testutil.ReconcileOnceAfterFinalizer(reconciler, reconcile.Request{NamespacedName: key})
			g.Expect(k8sClient.Get(ctx, key, app)).Should(Succeed())
			g.Expect(app.Status.Phase).Should(Equal(common.ApplicationRunning))
		}).Should(Succeed())

		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(def), def)).Should(Succeed())
		def.Spec.Version = "1.0.0"
		Expect(k8sClient.Update(ctx, def)).Should(Succeed())
		Expect(k8sClient.Create(ctx, revisionOf(def, def.Name+"-v1.0.0", 4))).Should(Succeed())
		return def, app, key
	}

	It("keeps reconciling its unchanged spec from its revision", func() {
		_, app, key := running("refused-pin-unchanged", nil)
		revision := app.Status.LatestRevision.Name

		_, err := testutil.ReconcileOnceAfterFinalizer(reconciler, reconcile.Request{NamespacedName: key})
		Expect(err).ShouldNot(HaveOccurred())
		Expect(k8sClient.Get(ctx, key, app)).Should(Succeed())
		Expect(app.Status.GetCondition("Parsed").Status).Should(Equal(corev1.ConditionTrue), app.Status.GetCondition("Parsed").Message)
		Expect(app.Status.Phase).Should(Equal(common.ApplicationRunning))
		Expect(app.Status.LatestRevision.Name).Should(Equal(revision), "no revision is cut")
	})

	It("is refused at its next spec change", func() {
		_, app, key := running("refused-pin-changed", nil)
		app.Spec.Components[0].Properties = &runtime.RawExtension{Raw: json.RawMessage(`{"value":"two"}`)}
		Expect(k8sClient.Update(ctx, app)).Should(Succeed())

		_, _ = testutil.ReconcileOnceAfterFinalizer(reconciler, reconcile.Request{NamespacedName: key})
		Expect(k8sClient.Get(ctx, key, app)).Should(Succeed())
		Expect(app.Status.GetCondition("Parsed").Status).Should(Equal(corev1.ConditionFalse))
		Expect(app.Status.GetCondition("Parsed").Message).Should(ContainSubstring("no release of refused-pin-changed-cm matches v3"))
	})

	It("is refused at once when it auto-updates", func() {
		_, app, key := running("refused-pin-auto", map[string]string{oam.AnnotationAutoUpdate: "true"})

		_, _ = testutil.ReconcileOnceAfterFinalizer(reconciler, reconcile.Request{NamespacedName: key})
		Expect(k8sClient.Get(ctx, key, app)).Should(Succeed())
		Expect(app.Status.GetCondition("Parsed").Status).Should(Equal(corev1.ConditionFalse))
		Expect(app.Status.GetCondition("Parsed").Message).Should(ContainSubstring("no release of refused-pin-auto-cm matches v3"))
	})
})
