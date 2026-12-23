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

// Package appstatus answers questions about an Application from its status.
package appstatus

import (
	workflowv1alpha1 "github.com/kubevela/workflow/api/v1alpha1"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
)

// Healthy mirrors the controller's health rollup (pending traits
// are skipped), which vela status follows except for pending traits. A
// terminal or unhealthy phase, a failed step or sub-step, missing service
// status, or any unhealthy service or non-pending trait means not healthy.
func Healthy(app *v1beta1.Application) bool {
	switch app.Status.Phase {
	case common.ApplicationWorkflowFailed,
		common.ApplicationWorkflowTerminated,
		common.ApplicationUnhealthy,
		common.ApplicationDeleting:
		return false
	default:
	}
	if wf := app.Status.Workflow; wf != nil {
		for i := range wf.Steps {
			if wf.Steps[i].Phase == workflowv1alpha1.WorkflowStepPhaseFailed {
				return false
			}
			for _, sub := range wf.Steps[i].SubStepsStatus {
				if sub.Phase == workflowv1alpha1.WorkflowStepPhaseFailed {
					return false
				}
			}
		}
	}
	if len(app.Status.Services) == 0 {
		return false
	}
	for _, s := range app.Status.Services {
		if !s.Healthy {
			return false
		}
		for _, t := range s.Traits {
			// The controller's own health evaluation skips pending traits.
			if !t.Pending && !t.Healthy {
				return false
			}
		}
	}
	return true
}
