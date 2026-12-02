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

	wfv1alpha1 "github.com/kubevela/pkg/apis/oam/v1alpha1"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/oam"
	common2 "github.com/oam-dev/kubevela/pkg/utils/common"
)

// An Application stops at every retired definition it uses, whatever kind.
func TestRetiredDefinitionsIn(t *testing.T) {
	retired := func(name string) metav1.ObjectMeta {
		return metav1.ObjectMeta{Name: name, Namespace: oam.SystemDefinitionNamespace, Labels: map[string]string{oam.LabelDefinitionRetired: "true"}}
	}
	cli := fake.NewClientBuilder().WithScheme(common2.Scheme).WithObjects(
		&v1beta1.ComponentDefinition{ObjectMeta: retired("old-db")},
		&v1beta1.ComponentDefinition{ObjectMeta: metav1.ObjectMeta{Name: "webservice", Namespace: oam.SystemDefinitionNamespace}},
		&v1beta1.TraitDefinition{ObjectMeta: retired("old-route")},
		&v1beta1.WorkflowStepDefinition{ObjectMeta: retired("old-notify")},
	).Build()
	app := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "shop", Namespace: "team-a"}, Spec: v1beta1.ApplicationSpec{
		Components: []common.ApplicationComponent{
			{Name: "web", Type: "webservice", Traits: []common.ApplicationTrait{{Type: "old-route"}}},
			{Name: "db", Type: "old-db"},
		},
		Workflow: &v1beta1.Workflow{Steps: []wfv1alpha1.WorkflowStep{{WorkflowStepBase: wfv1alpha1.WorkflowStepBase{Name: "g", Type: "step-group"},
			SubSteps: []wfv1alpha1.WorkflowStepBase{{Name: "n", Type: "old-notify"}, {Name: "d", Type: "deploy"}}}}},
	}}
	got, err := retiredDefinitionsIn(context.Background(), cli, app)
	require.NoError(t, err)
	require.Equal(t, []string{"component type old-db", "trait old-route", "workflow step old-notify"}, got)

	app.Spec.Components = app.Spec.Components[:1]
	app.Spec.Components[0].Traits = nil
	app.Spec.Workflow = nil
	got, err = retiredDefinitionsIn(context.Background(), cli, app)
	require.NoError(t, err)
	require.Empty(t, got)
}

// A type an override policy sets is used as much as one written on a component.
func TestRetiredDefinitionsInOverridePolicies(t *testing.T) {
	retired := func(name string) metav1.ObjectMeta {
		return metav1.ObjectMeta{Name: name, Namespace: oam.SystemDefinitionNamespace, Labels: map[string]string{oam.LabelDefinitionRetired: "true"}}
	}
	cli := fake.NewClientBuilder().WithScheme(common2.Scheme).WithObjects(
		&v1beta1.ComponentDefinition{ObjectMeta: retired("old-db")},
		&v1beta1.ComponentDefinition{ObjectMeta: metav1.ObjectMeta{Name: "webservice", Namespace: oam.SystemDefinitionNamespace}},
		&v1beta1.TraitDefinition{ObjectMeta: retired("kit-retire")},
	).Build()
	app := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "shop", Namespace: "team-a"}, Spec: v1beta1.ApplicationSpec{
		Components: []common.ApplicationComponent{{Name: "web", Type: "webservice"}},
		Policies: []v1beta1.AppPolicy{{Name: "o", Type: "override", Properties: &runtime.RawExtension{
			Raw: []byte(`{"components":[{"name":"web","type":"old-db","traits":[{"type":"kit-retire"}]}]}`)}}},
	}}
	got, err := retiredDefinitionsIn(context.Background(), cli, app)
	require.NoError(t, err)
	require.Equal(t, []string{"component type old-db", "trait kit-retire"}, got)
}
