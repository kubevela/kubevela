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
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
)

// A sub-step's timeout is parsed when the step starts, so an invalid one has to be
// refused at admission as a step's own is.
func TestValidateWorkflowSubStepTimeout(t *testing.T) {
	const steps = `{"spec": {"workflow": {"steps": [{"name": "group", "type": "step-group", "timeout": %q,
		"subSteps": [{"name": "inner", "type": "suspend", "timeout": %q}]}]}}}`
	h := &ValidatingHandler{Client: fake.NewClientBuilder().WithScheme(runtime.NewScheme()).Build()}
	for name, tc := range map[string]struct {
		step, sub string
		wantErr   string
		wantField string
	}{
		"valid sub-step timeout":                  {sub: "5s"},
		"invalid sub-step timeout":                {sub: "soon", wantErr: "inner", wantField: "spec.workflow.steps.subSteps.timeout"},
		"invalid sub-step timeout, valid on step": {step: "5s", sub: "soon", wantErr: "inner", wantField: "spec.workflow.steps.subSteps.timeout"},
		"invalid step timeout is reported once":   {step: "soon", sub: "5s", wantErr: "group", wantField: "spec.workflow.steps.timeout"},
	} {
		t.Run(name, func(t *testing.T) {
			app := &v1beta1.Application{}
			require.NoError(t, json.Unmarshal([]byte(fmt.Sprintf(steps, tc.step, tc.sub)), app))
			errs := h.ValidateWorkflow(context.Background(), app)
			if tc.wantErr == "" {
				require.Empty(t, errs)
				return
			}
			require.Len(t, errs, 1)
			require.Equal(t, tc.wantErr, errs[0].BadValue)
			require.Equal(t, tc.wantField, errs[0].Field)
			require.Contains(t, errs[0].Detail, "invalid timeout")
		})
	}
}
