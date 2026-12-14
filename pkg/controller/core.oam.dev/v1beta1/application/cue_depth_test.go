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
	"fmt"
	"strings"

	wfTypesv1alpha1 "github.com/kubevela/pkg/apis/oam/v1alpha1"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/cue/nesting"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/oam/testutil"
)

var _ = Describe("Test an application whose workflow CUE is nested too deeply", func() {
	ctx := context.TODO()
	namespace := "deep-cue-app"

	It("is refused before anything compiles it", func() {
		createNamespaceAndNormalWorker(ctx, namespace)
		key := types.NamespacedName{Namespace: namespace, Name: "deep"}
		app := getApp(key.Name, namespace, "normal-worker")
		app.Spec.Workflow = &v1beta1.Workflow{Steps: []wfTypesv1alpha1.WorkflowStep{{
			WorkflowStepBase: wfTypesv1alpha1.WorkflowStepBase{Name: "s", Type: "suspend",
				If: strings.Repeat("!", nesting.MaxDepth+1) + "true"}}}}
		// Stored without admission: the webhook is not part of this suite.
		Expect(k8sClient.Create(ctx, app)).Should(BeNil())
		testutil.ReconcileOnceAfterFinalizer(reconciler, ctrl.Request{NamespacedName: key})

		Expect(k8sClient.Get(ctx, key, app)).Should(BeNil())
		parsed := app.Status.GetCondition("Parsed")
		Expect(parsed.Status).Should(Equal(corev1.ConditionFalse))
		Expect(parsed.Message).Should(ContainSubstring(fmt.Sprintf("CUE is nested deeper than %d levels", nesting.MaxDepth)))
		Expect(app.Status.LatestRevision).Should(BeNil(), "no revision is made")
	})

	It("is refused when a publishVersion pin renders a revision stored with it", func() {
		createNamespaceAndNormalWorker(ctx, namespace)
		key := types.NamespacedName{Namespace: namespace, Name: "pinned"}
		app := getApp(key.Name, namespace, "normal-worker")
		app.Annotations = map[string]string{oam.AnnotationPublishVersion: "alpha"}
		Expect(k8sClient.Create(ctx, app)).Should(BeNil())
		_, err := testutil.ReconcileOnceAfterFinalizer(reconciler, ctrl.Request{NamespacedName: key})
		Expect(err).Should(BeNil())
		Expect(k8sClient.Get(ctx, key, app)).Should(BeNil())
		Expect(app.Status.LatestRevision).ShouldNot(BeNil())

		// The revision the pin renders, changed without admission; the Application is unchanged.
		rev := &v1beta1.ApplicationRevision{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Namespace: namespace, Name: app.Status.LatestRevision.Name}, rev)).Should(BeNil())
		rev.Spec.Application.Spec.Components[0].Inputs = wfTypesv1alpha1.StepInputs{{
			From: strings.Repeat("!", nesting.MaxDepth+1) + "true", ParameterKey: "cmd"}}
		Expect(k8sClient.Update(ctx, rev)).Should(BeNil())
		_, err = reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: key})
		Expect(err).Should(MatchError(ContainSubstring("CUE is nested deeper than")))

		Expect(k8sClient.Get(ctx, key, app)).Should(BeNil())
		parsed := app.Status.GetCondition("Parsed")
		Expect(parsed.Status).Should(Equal(corev1.ConditionFalse))
		Expect(parsed.Message).Should(ContainSubstring(fmt.Sprintf("CUE is nested deeper than %d levels", nesting.MaxDepth)))
	})
})
