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
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	workflowv1alpha1 "github.com/kubevela/pkg/apis/oam/v1alpha1"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/oam"
)

func crateStepApp(stepType, subStepType string) *v1beta1.Application {
	app := &v1beta1.Application{
		ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: "default"},
		Spec: v1beta1.ApplicationSpec{
			Components: []common.ApplicationComponent{{Name: "objects", Type: "k8s-objects"}},
			Workflow: &v1beta1.Workflow{Steps: []workflowv1alpha1.WorkflowStep{{
				WorkflowStepBase: workflowv1alpha1.WorkflowStepBase{Name: "note", Type: stepType},
			}}},
		},
	}
	if subStepType != "" {
		app.Spec.Workflow.Steps = append(app.Spec.Workflow.Steps, workflowv1alpha1.WorkflowStep{
			WorkflowStepBase: workflowv1alpha1.WorkflowStepBase{Name: "group", Type: "step-group"},
			SubSteps:         []workflowv1alpha1.WorkflowStepBase{{Name: "sub", Type: subStepType}},
		})
	}
	return app
}

func crateStepClient(t *testing.T, objs ...client.Object) client.Client {
	objects := &v1beta1.ComponentDefinition{
		ObjectMeta: metav1.ObjectMeta{Name: "k8s-objects", Namespace: oam.SystemDefinitionNamespace},
		Spec: v1beta1.ComponentDefinitionSpec{Schematic: &common.Schematic{CUE: &common.CUE{
			Template: "output: {}\nparameter: {...}\n",
		}}},
	}
	return resolutionClient(t, append(objs, objects)...)
}

// A workflow step or sub-step may name a crate-backed step definition in
// Form 3, as a component, trait or policy may.
func TestAWorkflowStepResolvesAForm3Reference(t *testing.T) {
	cli := crateStepClient(t,
		crateDefinitionOf(types.TypeWorkflowStep, oam.SystemDefinitionNamespace, "kit", "v1", "note"),
		crateDefinitionOf(types.TypeWorkflowStep, oam.SystemDefinitionNamespace, "kit", "v1", "check"))

	af, err := NewApplicationParser(cli).GenerateAppFile(context.Background(), crateStepApp("kit/v1/note", "kit/v1/check"))
	require.NoError(t, err)
	require.Contains(t, af.RelatedWorkflowStepDefinitions, "kit/v1/note")
	assert.Equal(t, "kit-v1-note", af.RelatedWorkflowStepDefinitions["kit/v1/note"].Name)
	require.Contains(t, af.RelatedWorkflowStepDefinitions, "kit/v1/check")
	assert.Equal(t, "kit-v1-check", af.RelatedWorkflowStepDefinitions["kit/v1/check"].Name)
}

func TestAWorkflowStepNamesWhatAMissingForm3ReferenceLacks(t *testing.T) {
	cli := crateStepClient(t, crateDefinitionOf(types.TypeWorkflowStep, oam.SystemDefinitionNamespace, "kit", "v2", "note"))

	_, err := NewApplicationParser(cli).GenerateAppFile(context.Background(), crateStepApp("kit/v1/note", ""))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no definition kit/v1/note: crate kit has no line v1 installed (installed: v2)")
}

// A bare name that only a crate ships is refused, as for a component.
func TestAWorkflowStepRefusesABareNameForACrateBackedStep(t *testing.T) {
	cli := crateStepClient(t, crateDefinitionOf(types.TypeWorkflowStep, oam.SystemDefinitionNamespace, "kit", "v1", "note"))

	_, err := NewApplicationParser(cli).GenerateAppFile(context.Background(), crateStepApp("note", ""))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "use {crate}/{apiVersion}/{name} (Form 3)")
}
