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
	"errors"
	"testing"

	wfv1alpha1 "github.com/kubevela/pkg/apis/oam/v1alpha1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/oam"
	common2 "github.com/oam-dev/kubevela/pkg/utils/common"
)

var errCDDefinitionRead = errors.New("apiserver unavailable")

// cdFlakyDefinitionClient fails every Get of an object named flaky. A type
// written flaky@v1 resolves without a read of flaky, so only the lookup of its
// base name fails.
func cdFlakyDefinitionClient(objs ...client.Object) client.Client {
	return interceptor.NewClient(fake.NewClientBuilder().WithScheme(common2.Scheme).WithObjects(objs...).Build(), interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if key.Name == "flaky" {
				return errCDDefinitionRead
			}
			return c.Get(ctx, key, obj, opts...)
		},
	})
}

func TestRetiredDefinitionsInReportsADefinitionReadFailure(t *testing.T) {
	step := func(typ string) wfv1alpha1.WorkflowStep {
		return wfv1alpha1.WorkflowStep{WorkflowStepBase: wfv1alpha1.WorkflowStepBase{Name: "s", Type: typ}}
	}
	for name, spec := range map[string]v1beta1.ApplicationSpec{
		"component type": {Components: []common.ApplicationComponent{{Name: "c", Type: "flaky@v1"}}},
		"trait":          {Components: []common.ApplicationComponent{{Name: "c", Type: "", Traits: []common.ApplicationTrait{{Type: "flaky@v1"}}}}},
		"policy":         {Policies: []v1beta1.AppPolicy{{Name: "p", Type: "flaky@v1"}}},
		"workflow step":  {Workflow: &v1beta1.Workflow{Steps: []wfv1alpha1.WorkflowStep{step("flaky@v1")}}},
		"sub-step": {Workflow: &v1beta1.Workflow{Steps: []wfv1alpha1.WorkflowStep{{
			WorkflowStepBase: wfv1alpha1.WorkflowStepBase{Name: "g", Type: "step-group"},
			SubSteps:         []wfv1alpha1.WorkflowStepBase{{Name: "s", Type: "flaky@v1"}},
		}}}},
	} {
		t.Run(name, func(t *testing.T) {
			app := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "shop", Namespace: "team-a"}, Spec: spec}
			_, err := retiredDefinitionsIn(context.Background(), cdFlakyDefinitionClient(), app)
			assert.ErrorIs(t, err, errCDDefinitionRead)
		})
	}
}

// A type that does not resolve is left to the rest of the reconcile to report.
func TestRetiredDefinitionsInSkipsATypeThatDoesNotResolve(t *testing.T) {
	app := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "shop", Namespace: "team-a"},
		Spec: v1beta1.ApplicationSpec{Components: []common.ApplicationComponent{{Name: "c", Type: "v1/flaky"}}}}
	retired, err := retiredDefinitionsIn(context.Background(), cdFlakyDefinitionClient(), app)
	require.NoError(t, err)
	assert.Empty(t, retired)
}

func TestRetiredDefinitionsInNamesARetiredDefinitionOnce(t *testing.T) {
	retired := &v1beta1.TraitDefinition{ObjectMeta: metav1.ObjectMeta{Name: "old-route", Namespace: oam.SystemDefinitionNamespace,
		Labels: map[string]string{oam.LabelDefinitionRetired: "true"}}}
	app := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "shop", Namespace: "team-a"},
		Spec: v1beta1.ApplicationSpec{Components: []common.ApplicationComponent{
			{Name: "a", Traits: []common.ApplicationTrait{{Type: "old-route"}}},
			{Name: "b", Traits: []common.ApplicationTrait{{Type: "old-route"}}},
		}}}
	got, err := retiredDefinitionsIn(context.Background(), cdFlakyDefinitionClient(retired), app)
	require.NoError(t, err)
	assert.Equal(t, []string{"trait old-route"}, got)
}

// A bare name is read to resolve it, and a failed read fails the check rather than skipping it.
func TestRetiredDefinitionsInReportsAFailedResolve(t *testing.T) {
	app := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "shop", Namespace: "team-a"},
		Spec: v1beta1.ApplicationSpec{Components: []common.ApplicationComponent{{Name: "c", Type: "flaky"}}}}
	_, err := retiredDefinitionsIn(context.Background(), cdFlakyDefinitionClient(), app)
	assert.ErrorIs(t, err, errCDDefinitionRead)
}

func TestRetiredDefinitionsInChecksSources(t *testing.T) {
	retired := &v1beta1.SourceDefinition{ObjectMeta: metav1.ObjectMeta{Name: "old-lookup", Namespace: oam.SystemDefinitionNamespace,
		Labels: map[string]string{oam.LabelDefinitionRetired: "true"}}}
	app := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "shop", Namespace: "team-a"},
		Spec: v1beta1.ApplicationSpec{Sources: []v1beta1.ApplicationSource{{Name: "s", Type: "old-lookup"}}}}
	got, err := retiredDefinitionsIn(context.Background(), cdFlakyDefinitionClient(retired), app)
	require.NoError(t, err)
	assert.Equal(t, []string{"source old-lookup"}, got)

	app.Spec.Sources[0].Type = "flaky@v1"
	_, err = retiredDefinitionsIn(context.Background(), cdFlakyDefinitionClient(), app)
	assert.ErrorIs(t, err, errCDDefinitionRead)
}
