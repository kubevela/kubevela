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

package cli

import (
	"testing"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/condition"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
)

func TestReadyConditionText(t *testing.T) {
	withReady := func(c condition.Condition) *v1beta1.Application {
		app := &v1beta1.Application{}
		c.Type = condition.TypeReady
		app.Status.SetConditions(c)
		return app
	}
	tests := []struct {
		name string
		app  *v1beta1.Application
		want string
	}{{
		name: "no Ready condition, from a controller before 1.12",
		app:  &v1beta1.Application{Status: common.AppStatus{Phase: common.ApplicationRunning}},
		want: "",
	}, {
		name: "True prints the status alone",
		app:  withReady(condition.Condition{Status: corev1.ConditionTrue, Reason: condition.ReasonReconcileSuccess}),
		want: "True",
	}, {
		name: "False prints the reason and message",
		app: withReady(condition.Condition{Status: corev1.ConditionFalse, Reason: "RunningWorkflow",
			Message: "web: waiting for the deployment"}),
		want: "False (RunningWorkflow): web: waiting for the deployment",
	}, {
		name: "False without a message prints the reason",
		app:  withReady(condition.Condition{Status: corev1.ConditionFalse, Reason: "WorkflowFailed"}),
		want: "False (WorkflowFailed)",
	}, {
		name: "Unknown prints like False",
		app:  withReady(condition.Condition{Status: corev1.ConditionUnknown, Reason: "Rendering", Message: "rendering"}),
		want: "Unknown (Rendering): rendering",
	}}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, readyConditionText(tc.app))
		})
	}
}
