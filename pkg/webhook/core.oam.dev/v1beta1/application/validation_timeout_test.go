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
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	wfv1alpha1 "github.com/kubevela/pkg/apis/oam/v1alpha1"
)

// A sub-step's timeout is parsed when the step starts, so an invalid one has to be
// refused at admission as a step's own is.
func TestValidateWorkflowSubStepTimeout(t *testing.T) {
	h := &ValidatingHandler{Client: fake.NewClientBuilder().WithScheme(runtime.NewScheme()).Build()}
	for name, tc := range map[string]struct {
		step, sub string
		wantErr   string
	}{
		"valid sub-step timeout":                  {sub: "5s"},
		"invalid sub-step timeout":                {sub: "soon", wantErr: "inner"},
		"invalid sub-step timeout, valid on step": {step: "5s", sub: "soon", wantErr: "inner"},
		"invalid step timeout is reported once":   {step: "soon", sub: "5s", wantErr: "group"},
	} {
		t.Run(name, func(t *testing.T) {
			step := wfv1alpha1.WorkflowStep{
				WorkflowStepBase: wfv1alpha1.WorkflowStepBase{Name: "group", Type: "step-group", Timeout: tc.step},
				SubSteps:         []wfv1alpha1.WorkflowStepBase{{Name: "inner", Type: "suspend", Timeout: tc.sub}},
			}
			errs := h.ValidateWorkflow(context.Background(), stepReadsApp(step))
			if tc.wantErr == "" {
				require.Empty(t, errs)
				return
			}
			require.Len(t, errs, 1)
			require.Equal(t, tc.wantErr, errs[0].BadValue)
			require.Contains(t, errs[0].Detail, "invalid timeout")
		})
	}
}
