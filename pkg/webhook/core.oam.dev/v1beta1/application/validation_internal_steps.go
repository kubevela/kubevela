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

	wfTypesv1alpha1 "github.com/kubevela/pkg/apis/oam/v1alpha1"
	wfTypes "github.com/kubevela/workflow/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation/field"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/workflow/step"
)

// internalStepMessage is the error for a step written with the type apply-component becomes once
// the controller reads its component from the Application. The controller builds such a step's
// value again from the Application, so written by hand it would only fail at run time.
const internalStepMessage = "builtin-apply-component is set by the controller; write apply-component and name the component"

// internalStepTypes refuses each step and sub-step whose type is builtin-apply-component.
func internalStepTypes(steps *field.Path, list []wfTypesv1alpha1.WorkflowStep) field.ErrorList {
	var errs field.ErrorList
	for i, s := range list {
		if s.Type == wfTypes.WorkflowStepTypeBuiltinApplyComponent {
			errs = append(errs, field.Invalid(steps.Index(i).Child("type"), s.Type, internalStepMessage))
		}
		for j, sub := range s.SubSteps {
			if sub.Type == wfTypes.WorkflowStepTypeBuiltinApplyComponent {
				errs = append(errs, field.Invalid(steps.Index(i).Child("subSteps").Index(j).Child("type"), sub.Type, internalStepMessage))
			}
		}
	}
	return errs
}

// referencedInternalSteps refuses a Workflow named by spec.workflow.ref with a step of that type,
// at the ref. A Workflow that cannot be read is left to the checks that report it.
func (h *ValidatingHandler) referencedInternalSteps(ctx context.Context, app *v1beta1.Application) field.ErrorList {
	if app.Spec.Workflow == nil || app.Spec.Workflow.Ref == "" {
		return nil
	}
	wf, err := step.GetRefWorkflow(ctx, h.Client, app.Namespace, app.Spec.Workflow.Ref)
	if err != nil || len(internalStepTypes(field.NewPath("steps"), wf.Steps)) == 0 {
		return nil
	}
	return field.ErrorList{field.Invalid(field.NewPath("spec", "workflow", "ref"), app.Spec.Workflow.Ref, internalStepMessage)}
}
