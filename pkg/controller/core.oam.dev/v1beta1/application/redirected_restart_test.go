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
	"time"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	monitorContext "github.com/kubevela/pkg/monitor/context"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/condition"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
)

// A workflow restart keeps the Redirected condition, on a scheduled restart
// and on a new revision alike: the Application still names the old types.
func TestWorkflowRestartKeepsRedirected(t *testing.T) {
	ended := metav1.NewTime(time.Now().Add(-10 * time.Minute))
	cases := map[string]struct {
		scheduled *metav1.Time
		desired   string
	}{
		"a scheduled restart": {scheduled: &metav1.Time{Time: time.Now().Add(-time.Minute)}, desired: "app-v1"},
		"a new revision":      {desired: "app-v2"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			app := &v1beta1.Application{
				ObjectMeta: metav1.ObjectMeta{Name: "redirected-app", Namespace: "default"},
				Status: common.AppStatus{
					WorkflowRestartScheduledAt: tc.scheduled,
					Workflow:                   &common.WorkflowStatus{AppRevision: "app-v1", Finished: true, EndTime: ended},
				},
			}
			app.Status.SetConditions(
				condition.Condition{Type: redirectedCondition, Status: corev1.ConditionTrue, Reason: "TypeRedirected",
					Message: `component type "kserve-inference" is redirected to "kserve/v1/inference"`},
				condition.ReadyCondition("Parsed"),
				condition.ReadyCondition("Ready"),
			)
			cli := fake.NewClientBuilder().WithScheme(newTestScheme(t)).WithObjects(app).WithStatusSubresource(app).Build()
			r := &Reconciler{Client: cli}
			handler := &AppHandler{
				currentAppRev: &v1beta1.ApplicationRevision{ObjectMeta: metav1.ObjectMeta{Name: tc.desired}},
				latestAppRev: &v1beta1.ApplicationRevision{ObjectMeta: metav1.ObjectMeta{Name: tc.desired},
					Status: v1beta1.ApplicationRevisionStatus{Workflow: &common.WorkflowStatus{}}},
			}

			r.checkWorkflowRestart(monitorContext.NewTraceContext(context.Background(), ""), app, handler)

			require.Equal(t, tc.desired, app.Status.Workflow.AppRevision, "the workflow restarted")
			require.Equal(t, corev1.ConditionTrue, app.Status.GetCondition(redirectedCondition).Status)
			require.Equal(t, corev1.ConditionTrue, app.Status.GetCondition("Parsed").Status)
			for _, c := range app.Status.Conditions {
				require.NotEqual(t, condition.ConditionType("Ready"), c.Type, "a restart clears Ready")
			}
		})
	}
}
