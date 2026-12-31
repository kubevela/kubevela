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

package appstatus

import (
	"testing"

	workflowv1alpha1 "github.com/kubevela/workflow/api/v1alpha1"
	"github.com/stretchr/testify/require"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
)

func TestHealthy(t *testing.T) {
	failed := workflowv1alpha1.StepStatus{Phase: workflowv1alpha1.WorkflowStepPhaseFailed}
	trait := func(healthy, pending bool) func(*common.AppStatus) {
		return func(s *common.AppStatus) {
			s.Services[0].Traits = []common.ApplicationTraitStatus{{Healthy: healthy, Pending: pending}}
		}
	}
	phase := func(p common.ApplicationPhase) func(*common.AppStatus) {
		return func(s *common.AppStatus) { s.Phase = p }
	}
	steps := func(step workflowv1alpha1.WorkflowStepStatus) func(*common.AppStatus) {
		return func(s *common.AppStatus) {
			s.Workflow = &common.WorkflowStatus{Steps: []workflowv1alpha1.WorkflowStepStatus{step}}
		}
	}
	for name, tc := range map[string]struct {
		change func(*common.AppStatus)
		want   bool
	}{
		"running":           {change: func(*common.AppStatus) {}, want: true},
		"healthy trait":     {change: trait(true, false), want: true},
		"pending trait":     {change: trait(false, true), want: true},
		"unhealthy trait":   {change: trait(false, false)},
		"unhealthy service": {change: func(s *common.AppStatus) { s.Services[0].Healthy = false }},
		"no services":       {change: func(s *common.AppStatus) { s.Services = nil }},
		"workflow failed":   {change: phase(common.ApplicationWorkflowFailed)},
		"terminated":        {change: phase(common.ApplicationWorkflowTerminated)},
		"unhealthy":         {change: phase(common.ApplicationUnhealthy)},
		"deleting":          {change: phase(common.ApplicationDeleting)},
		"finished step":     {change: steps(workflowv1alpha1.WorkflowStepStatus{}), want: true},
		"failed step":       {change: steps(workflowv1alpha1.WorkflowStepStatus{StepStatus: failed})},
		"failed sub-step":   {change: steps(workflowv1alpha1.WorkflowStepStatus{SubStepsStatus: []workflowv1alpha1.StepStatus{failed}})},
	} {
		t.Run(name, func(t *testing.T) {
			app := &v1beta1.Application{Status: common.AppStatus{Phase: common.ApplicationRunning, Services: []common.ApplicationComponentStatus{{Healthy: true}}}}
			tc.change(&app.Status)
			require.Equal(t, tc.want, Healthy(app))
		})
	}
}
