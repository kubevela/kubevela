/*
Copyright 2021 The KubeVela Authors.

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

package appfile

import (
	"context"
	"encoding/json"
	"testing"

	workflowv1alpha1 "github.com/kubevela/pkg/apis/oam/v1alpha1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/oam"
)

// carryingAddonApp is an addon's own Application whose workflow runs a step
// definition it carries in addon-definitions and the cluster does not have.
func carryingAddonApp(name string) *v1beta1.Application {
	step := map[string]any{
		"apiVersion": "core.oam.dev/v1beta1",
		"kind":       "WorkflowStepDefinition",
		"metadata":   map[string]any{"name": "kit-note"},
		"spec": map[string]any{"schematic": map[string]any{"cue": map[string]any{
			"template": "parameter: {}\n",
		}}},
	}
	raw, _ := json.Marshal(map[string]any{"objects": []any{step}})
	return &v1beta1.Application{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: oam.SystemDefinitionNamespace},
		Spec: v1beta1.ApplicationSpec{
			Components: []common.ApplicationComponent{{Name: CarriedDefinitionsComponent, Type: "k8s-objects", Properties: &runtime.RawExtension{Raw: raw}}},
			Workflow: &v1beta1.Workflow{Steps: []workflowv1alpha1.WorkflowStep{{
				WorkflowStepBase: workflowv1alpha1.WorkflowStepBase{Name: "note", Type: "kit-note"},
			}}},
		},
	}
}

func carriedClient(t *testing.T) client.Client {
	t.Helper()
	scheme := runtime.NewScheme()
	require.NoError(t, v1beta1.AddToScheme(scheme))
	objects := &v1beta1.ComponentDefinition{
		ObjectMeta: metav1.ObjectMeta{Name: "k8s-objects", Namespace: oam.SystemDefinitionNamespace},
		Spec: v1beta1.ComponentDefinitionSpec{Schematic: &common.Schematic{CUE: &common.CUE{
			Template: "output: parameter.objects[0]\nparameter: objects: [...{...}]\n",
		}}},
	}
	return fake.NewClientBuilder().WithScheme(scheme).WithObjects(objects).Build()
}

func TestAnAddonApplicationParsesTheStepsItCarries(t *testing.T) {
	ctx := context.Background()
	cli := carriedClient(t)
	app := carryingAddonApp("addon-kit")

	_, err := NewApplicationParser(cli).GenerateAppFile(ctx, app)
	require.Error(t, err, "the cluster does not have kit-note")

	af, err := NewApplicationParser(WithCarriedDefinitions(cli, app)).GenerateAppFile(ctx, app)
	require.NoError(t, err)
	require.Len(t, af.WorkflowSteps, 1)
	assert.Equal(t, "kit-note", af.WorkflowSteps[0].Type)
}

func TestOnlyAnAddonApplicationReadsCarriedSteps(t *testing.T) {
	cli := carriedClient(t)
	for _, app := range []*v1beta1.Application{carryingAddonApp("kit"), func() *v1beta1.Application {
		a := carryingAddonApp("addon-kit")
		a.Namespace = "default"
		return a
	}()} {
		assert.Same(t, cli, WithCarriedDefinitions(cli, app), "%s/%s", app.Namespace, app.Name)
	}
}
