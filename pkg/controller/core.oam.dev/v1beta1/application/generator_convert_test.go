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
	"encoding/json"
	"testing"

	workflowv1alpha1 "github.com/kubevela/workflow/api/v1alpha1"
	wfTypes "github.com/kubevela/workflow/pkg/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
)

func TestBuiltinApplyComponentIsBuiltFromTheApplication(t *testing.T) {
	app := &v1beta1.Application{Spec: v1beta1.ApplicationSpec{Components: []common.ApplicationComponent{{
		Name: "web", Type: "webservice", Properties: &runtime.RawExtension{Raw: []byte(`{"image":"nginx"}`)},
	}}}}
	convertors := workflowStepConvertors(app)

	for _, typ := range []string{wfTypes.WorkflowStepTypeApplyComponent, wfTypes.WorkflowStepTypeBuiltinApplyComponent} {
		t.Run(typ, func(t *testing.T) {
			convert := convertors[typ]
			require.NotNil(t, convert)
			step := workflowv1alpha1.WorkflowStep{WorkflowStepBase: workflowv1alpha1.WorkflowStepBase{Name: "s", Type: typ,
				Properties: &runtime.RawExtension{Raw: []byte(`{"component":"web","cluster":"local",` +
					`"value":{"name":"web","type":"admin-only"},"patch":{"metadata":{"labels":{"x":"y"}}}}`)}}}
			got, err := convert(step)
			require.NoError(t, err)
			assert.Equal(t, wfTypes.WorkflowStepTypeBuiltinApplyComponent, got.Type)
			var props map[string]interface{}
			require.NoError(t, json.Unmarshal(got.Properties.Raw, &props))
			assert.Equal(t, "local", props["cluster"])
			assert.NotContains(t, props, "patch")
			value, _ := props["value"].(map[string]interface{})
			assert.Equal(t, "webservice", value["type"], "the value is the Application's component, not the one written")

			step.Properties = &runtime.RawExtension{Raw: []byte(`{"value":{"name":"other","type":"admin-only"}}`)}
			_, err = convert(step)
			require.Error(t, err)
			assert.Contains(t, err.Error(), "convert ["+typ+"]: component  not found")

			step.Properties = nil
			_, err = convert(step)
			require.Error(t, err)
			assert.Contains(t, err.Error(), "convert ["+typ+"]: component  not found", "a step with no properties names no component")
		})
	}
}
