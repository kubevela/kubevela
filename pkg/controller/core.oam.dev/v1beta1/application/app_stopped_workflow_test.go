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
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	"sigs.k8s.io/yaml"

	wfTypesv1alpha1 "github.com/kubevela/pkg/apis/oam/v1alpha1"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
)

// A workflow that has stopped does not run again, but the objects it applied can
// still change, so each service's health has to keep following them instead of
// staying at what it was when the workflow stopped.
var _ = Describe("An Application whose workflow has stopped", func() {
	ctx := context.Background()

	reconcileOnce := func(app *v1beta1.Application) *v1beta1.Application {
		GinkgoHelper()
		// A failed workflow step makes the reconcile return an error, which is
		// part of the scenario rather than a problem with the call.
		_, _ = reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(app)})
		updated := &v1beta1.Application{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(app), updated)).To(Succeed())
		return updated
	}

	It("keeps the services' health current once the workflow has failed", func() {
		ns := corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "stopped-workflow"}}
		Expect(k8sClient.Create(ctx, &ns)).Should(Succeed())

		healthComponentDef := &v1beta1.ComponentDefinition{}
		defJson, err := yaml.YAMLToJSON([]byte(cdDefWithHealthStatusYaml))
		Expect(err).ShouldNot(HaveOccurred())
		Expect(json.Unmarshal(defJson, healthComponentDef)).ShouldNot(HaveOccurred())
		healthComponentDef.Name = "worker-with-health"
		healthComponentDef.Namespace = ns.Name
		Expect(k8sClient.Create(ctx, healthComponentDef)).Should(Succeed())

		// The step applies the component and times out before the workload is
		// ready, so the workflow ends failed with the service already in status.
		app := &v1beta1.Application{
			ObjectMeta: metav1.ObjectMeta{Name: "stopped-app", Namespace: ns.Name},
			Spec: v1beta1.ApplicationSpec{
				Components: []common.ApplicationComponent{{
					Name:       "myweb1",
					Type:       "worker-with-health",
					Properties: &runtime.RawExtension{Raw: []byte(`{"cmd":["sleep","1000"],"image":"busybox","lives":"i am lives","enemies":"empty"}`)},
				}},
				Workflow: &v1beta1.Workflow{Steps: []wfTypesv1alpha1.WorkflowStep{
					{WorkflowStepBase: wfTypesv1alpha1.WorkflowStepBase{
						Name:       "myweb1",
						Type:       "apply-component",
						Timeout:    "1s",
						Properties: &runtime.RawExtension{Raw: []byte(`{"component":"myweb1"}`)},
					}},
				}},
			},
		}
		Expect(k8sClient.Create(ctx, app)).Should(Succeed())

		By("letting the step time out, which fails the workflow")
		reconcileOnce(app)
		reconcileOnce(app)
		time.Sleep(time.Second)
		Eventually(func() common.ApplicationPhase {
			return reconcileOnce(app).Status.Phase
		}, time.Second*30, time.Millisecond*500).Should(Equal(common.ApplicationWorkflowFailed))

		stopped := &v1beta1.Application{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(app), stopped)).To(Succeed())
		Expect(stopped.Status.Services).To(HaveLen(1), "the step that ran left its service in status")
		Expect(stopped.Status.Services[0].Healthy).To(BeFalse(), "nothing is ready in this cluster")

		By("making the applied workload healthy after the workflow stopped")
		dep := &appsv1.Deployment{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: "myweb1", Namespace: ns.Name}, dep)).To(Succeed())
		dep.Status.Replicas = 1
		dep.Status.ReadyReplicas = 1
		Expect(k8sClient.Status().Update(ctx, dep)).To(Succeed())

		By("seeing the stopped workflow's status follow the workload")
		Eventually(func() bool {
			services := reconcileOnce(app).Status.Services
			if len(services) == 0 {
				return false
			}
			return services[0].Healthy
		}, time.Second*30, time.Millisecond*500).Should(BeTrue(),
			"status.services should follow the workload after the workflow stopped")
	})
})
