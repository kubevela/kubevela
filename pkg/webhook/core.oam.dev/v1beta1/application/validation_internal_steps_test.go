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

	wfTypesv1alpha1 "github.com/kubevela/pkg/apis/oam/v1alpha1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/oam"
)

// builtin-apply-component is the type an apply-component step becomes once the controller reads
// its component from the Application. Written by hand, it is refused where it is written.
func TestHandWrittenBuiltinApplyComponentIsRefused(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, v1beta1.AddToScheme(scheme))
	require.NoError(t, wfTypesv1alpha1.AddToScheme(scheme))
	stepOf := func(name, typ string) wfTypesv1alpha1.WorkflowStep {
		return wfTypesv1alpha1.WorkflowStep{WorkflowStepBase: wfTypesv1alpha1.WorkflowStepBase{Name: name, Type: typ,
			Properties: &runtime.RawExtension{Raw: []byte(`{"component":"web"}`)}}}
	}
	group := stepOf("g", "step-group")
	group.SubSteps = []wfTypesv1alpha1.WorkflowStepBase{stepOf("sub", "builtin-apply-component").WorkflowStepBase}
	refWorkflow := func(name, namespace string, steps ...wfTypesv1alpha1.WorkflowStep) *wfTypesv1alpha1.Workflow {
		return &wfTypesv1alpha1.Workflow{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace}, Steps: steps}
	}
	h := &ValidatingHandler{Client: fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		refWorkflow("internal", "tenant-a", stepOf("s", "apply-component"), group),
		refWorkflow("plain", "tenant-a", stepOf("s", "apply-component")),
		refWorkflow("shared", oam.SystemDefinitionNamespace, stepOf("s", "builtin-apply-component")),
	).Build()}

	for name, tc := range map[string]struct {
		workflow *v1beta1.Workflow
		fields   []string
	}{
		"a step":                            {&v1beta1.Workflow{Steps: []wfTypesv1alpha1.WorkflowStep{stepOf("s", "builtin-apply-component")}}, []string{"spec.workflow.steps[0].type"}},
		"a sub-step":                        {&v1beta1.Workflow{Steps: []wfTypesv1alpha1.WorkflowStep{group}}, []string{"spec.workflow.steps[0].subSteps[0].type"}},
		"a step of the referenced Workflow": {&v1beta1.Workflow{Ref: "internal"}, []string{"spec.workflow.ref"}},
		"a step of a referenced Workflow in vela-system": {&v1beta1.Workflow{Ref: "shared"}, []string{"spec.workflow.ref"}},
		"apply-component and suspend":                    {&v1beta1.Workflow{Steps: []wfTypesv1alpha1.WorkflowStep{stepOf("a", "apply-component"), stepOf("b", "suspend")}}, nil},
		"a referenced Workflow without one":              {&v1beta1.Workflow{Ref: "plain"}, nil},
		"a referenced Workflow not there yet":            {&v1beta1.Workflow{Ref: "missing"}, nil},
		"another case is not the internal type":          {&v1beta1.Workflow{Steps: []wfTypesv1alpha1.WorkflowStep{stepOf("s", "Builtin-Apply-Component")}}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			app := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: "tenant-a"}}
			app.Spec.Workflow = tc.workflow
			var got []string
			for _, e := range h.ValidateWorkflow(context.Background(), app) {
				if e.Detail == internalStepMessage {
					got = append(got, e.Field)
				}
			}
			assert.ElementsMatch(t, tc.fields, got)
		})
	}
}
