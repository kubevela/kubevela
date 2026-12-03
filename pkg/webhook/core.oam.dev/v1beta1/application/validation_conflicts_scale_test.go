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
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/oam"
)

func conflictScaleHandler(t *testing.T) *ValidatingHandler {
	t.Helper()
	scheme := runtime.NewScheme()
	require.NoError(t, v1beta1.AddToScheme(scheme))
	return &ValidatingHandler{Client: fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		// labels conflicts with nothing it is used with here, so every pair is checked and passes.
		&v1beta1.TraitDefinition{
			ObjectMeta: metav1.ObjectMeta{Name: "labels", Namespace: oam.SystemDefinitionNamespace},
			Spec:       v1beta1.TraitDefinitionSpec{ConflictsWith: []string{"unrelated"}},
		},
		// singleton conflicts with itself: two copies on one component are refused.
		&v1beta1.TraitDefinition{
			ObjectMeta: metav1.ObjectMeta{Name: "singleton", Namespace: oam.SystemDefinitionNamespace},
			Spec:       v1beta1.TraitDefinitionSpec{ConflictsWith: []string{"singleton"}},
		},
		&v1beta1.TraitDefinition{
			ObjectMeta: metav1.ObjectMeta{Name: "gateway", Namespace: oam.SystemDefinitionNamespace},
			Spec:       v1beta1.TraitDefinitionSpec{ConflictsWith: []string{"labels"}},
		},
	).Build()}
}

func appWithTraitTypes(types ...string) *v1beta1.Application {
	app := &v1beta1.Application{
		ObjectMeta: metav1.ObjectMeta{Name: "test-app", Namespace: "default"},
		Spec:       v1beta1.ApplicationSpec{Components: []common.ApplicationComponent{{Name: "web", Type: "webservice"}}},
	}
	for _, typ := range types {
		app.Spec.Components[0].Traits = append(app.Spec.Components[0].Traits, common.ApplicationTrait{Type: typ})
	}
	return app
}

func repeatType(typ string, n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = typ
	}
	return out
}

// A component carrying 100,000 copies of one trait (about what fits in an API server request) is
// checked in time linear in the trait count: copies of one definition are compared once, not
// pairwise. Comparing every pair is 5*10^9 comparisons and takes minutes.
func TestValidateTraitConflictsIsLinearInTraitCount(t *testing.T) {
	h := conflictScaleHandler(t)
	app := appWithTraitTypes(repeatType("labels", 100000)...)
	done := make(chan int, 1)
	go func() { done <- len(h.ValidateTraitConflicts(context.Background(), app)) }()
	select {
	case n := <-done:
		require.Equal(t, 0, n)
	case <-time.After(10 * time.Second):
		t.Fatal("ValidateTraitConflicts on 100000 copies of one trait did not finish within 10s")
	}
}

// Many copies of a definition that conflicts with itself yield one error, not one per pair.
func TestValidateTraitConflictsSelfConflictReportedOnce(t *testing.T) {
	h := conflictScaleHandler(t)
	errs := h.ValidateTraitConflicts(context.Background(), appWithTraitTypes(repeatType("singleton", 1000)...))
	require.Len(t, errs, 1)
	assert.Equal(t, "spec.components[0].traits[1].type", errs[0].Field)
	assert.Contains(t, errs[0].Detail, `trait "singleton" conflicts with trait "singleton" on component "web"`)

	// One copy alone is fine.
	require.Empty(t, h.ValidateTraitConflicts(context.Background(), appWithTraitTypes("singleton", "labels")))
}

// A conflict between two definitions is reported once, at the first trait of the later
// definition, however many copies of each the component carries.
func TestValidateTraitConflictsDistinctDefinitions(t *testing.T) {
	h := conflictScaleHandler(t)
	types := append(repeatType("labels", 50), "singleton")
	types = append(types, repeatType("gateway", 50)...)
	types = append(types, repeatType("labels", 50)...)
	errs := h.ValidateTraitConflicts(context.Background(), appWithTraitTypes(types...))
	require.Len(t, errs, 1)
	assert.Equal(t, "spec.components[0].traits[51].type", errs[0].Field)
	assert.Contains(t, errs[0].Detail, `trait "labels" conflicts with trait "gateway" on component "web"`)
}

// A cancelled admission context stops the check, failing closed.
func TestValidateTraitConflictsStopsOnCancel(t *testing.T) {
	h := conflictScaleHandler(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	errs := h.ValidateTraitConflicts(ctx, appWithTraitTypes("singleton", "singleton"))
	require.Len(t, errs, 1)
	assert.Contains(t, errs[0].Error(), context.Canceled.Error())
}

// A definition that recurs after the one it conflicts with is reported once, at the first trait
// of the later definition, not again at its second copy.
func TestValidateTraitConflictsRecurringDefinition(t *testing.T) {
	h := conflictScaleHandler(t)
	errs := h.ValidateTraitConflicts(context.Background(), appWithTraitTypes("labels", "gateway", "labels"))
	require.Len(t, errs, 1)
	assert.Equal(t, "spec.components[0].traits[1].type", errs[0].Field)
}
