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
	"testing"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/condition"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
)

func TestReadyConditionFollowsHealth(t *testing.T) {
	healthy := common.ApplicationComponentStatus{Name: "web", Healthy: true}
	sick := common.ApplicationComponentStatus{Name: "db", Healthy: false, Message: "Ready:0/1"}
	silent := common.ApplicationComponentStatus{Name: "cache", Healthy: false}

	cases := map[string]struct {
		phase    common.ApplicationPhase
		services []common.ApplicationComponentStatus
		status   corev1.ConditionStatus
		reason   condition.ConditionReason
		message  string
	}{
		"running with every service healthy": {
			phase: common.ApplicationRunning, services: []common.ApplicationComponentStatus{healthy},
			status: corev1.ConditionTrue, reason: condition.ReasonReconcileSuccess,
		},
		"running with no services": {
			phase:  common.ApplicationRunning,
			status: corev1.ConditionTrue, reason: condition.ReasonReconcileSuccess,
		},
		"running but a service is not healthy": {
			phase: common.ApplicationRunning, services: []common.ApplicationComponentStatus{healthy, sick},
			status: corev1.ConditionFalse, reason: "Running", message: "db: Ready:0/1",
		},
		"unhealthy, naming the first unhealthy service": {
			phase: common.ApplicationUnhealthy, services: []common.ApplicationComponentStatus{healthy, sick, silent},
			status: corev1.ConditionFalse, reason: "Unhealthy", message: "db: Ready:0/1",
		},
		"unhealthy with a service that says nothing": {
			phase: common.ApplicationUnhealthy, services: []common.ApplicationComponentStatus{silent},
			status: corev1.ConditionFalse, reason: "Unhealthy", message: "cache: not healthy",
		},
		"running its workflow": {
			phase: common.ApplicationRunningWorkflow, services: []common.ApplicationComponentStatus{healthy},
			status: corev1.ConditionFalse, reason: "RunningWorkflow",
		},
		"workflow suspended": {
			phase:  common.ApplicationWorkflowSuspending,
			status: corev1.ConditionFalse, reason: "WorkflowSuspending",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := readyCondition(&common.AppStatus{Services: tc.services}, tc.phase)
			require.Equal(t, condition.TypeReady, got.Type)
			require.Equal(t, tc.status, got.Status)
			require.Equal(t, tc.reason, got.Reason)
			require.Equal(t, tc.message, got.Message)
		})
	}
}

// Every status write carries a Ready that agrees with its phase, so a reader
// such as kstatus never sees a caught-up observedGeneration beside a missing or
// stale Ready.
func TestStatusWriteKeepsReadyInStepWithThePhase(t *testing.T) {
	readyTrue := condition.Condition{
		Type: condition.TypeReady, Status: corev1.ConditionTrue,
		Reason: condition.ReasonReconcileSuccess, LastTransitionTime: metav1.Now(),
	}
	reconcileErr := condition.Condition{
		Type: condition.TypeReady, Status: corev1.ConditionFalse,
		Reason: condition.ReasonReconcileError, Message: "boom", LastTransitionTime: metav1.Now(),
	}
	cases := map[string]struct {
		existing []condition.Condition
		phase    common.ApplicationPhase
		status   corev1.ConditionStatus
		reason   condition.ConditionReason
	}{
		"a first write while rendering gains Ready=False": {
			phase: common.ApplicationRendering, status: corev1.ConditionFalse, reason: "Rendering",
		},
		"a stale Ready=True goes False when the phase is not running": {
			existing: []condition.Condition{readyTrue},
			phase:    common.ApplicationRendering, status: corev1.ConditionFalse, reason: "Rendering",
		},
		"a Ready=False a reconcile step set stands": {
			existing: []condition.Condition{reconcileErr},
			phase:    common.ApplicationRendering, status: corev1.ConditionFalse, reason: condition.ReasonReconcileError,
		},
		"Ready=True on a running write is left as set": {
			existing: []condition.Condition{readyTrue},
			phase:    common.ApplicationRunning, status: corev1.ConditionTrue, reason: condition.ReasonReconcileSuccess,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			app := &v1beta1.Application{
				ObjectMeta: metav1.ObjectMeta{Name: "ready-sync", Namespace: "default", Generation: 2},
				Status:     common.AppStatus{ConditionedStatus: condition.ConditionedStatus{Conditions: tc.existing}},
			}
			cli := fake.NewClientBuilder().WithScheme(newTestScheme(t)).
				WithStatusSubresource(&v1beta1.Application{}).WithObjects(app).Build()
			r := &Reconciler{Client: cli}
			require.NoError(t, r.patchStatus(context.Background(), app, tc.phase))

			persisted := &v1beta1.Application{}
			require.NoError(t, cli.Get(context.Background(), types.NamespacedName{Name: app.Name, Namespace: app.Namespace}, persisted))
			got := persisted.Status.GetCondition(condition.TypeReady)
			require.Equal(t, tc.status, got.Status)
			require.Equal(t, tc.reason, got.Reason)
		})
	}
}
