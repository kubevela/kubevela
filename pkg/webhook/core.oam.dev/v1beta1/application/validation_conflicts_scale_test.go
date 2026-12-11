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
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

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

// A component with more traits than maxTraitsPerComponent is refused first, before any check
// reads a definition, with a clear error: 30,000 plain traits otherwise ran the whole webhook
// timeout and failed as an InternalError ("trait conflict validation stopped: context deadline
// exceeded").
func TestTraitCountIsCappedPerComponent(t *testing.T) {
	h := conflictScaleHandler(t)
	app := appWithTraitTypes(repeatType("labels", 30000)...)
	start := time.Now()
	errs := h.ValidateCreate(context.Background(), app, admission.Request{})
	require.Len(t, errs, 1, "%v", errs)
	assert.Equal(t, field.ErrorTypeTooMany, errs[0].Type)
	assert.Equal(t, "spec.components[0].traits", errs[0].Field)
	assert.Contains(t, errs[0].Error(), "must have at most 1000 items")
	// Counting is all it takes; generous for a loaded CI runner.
	assert.Less(t, time.Since(start), 5*time.Second)

	at := appWithTraitTypes(repeatType("labels", maxTraitsPerComponent)...)
	require.Empty(t, validateTraitCounts(at, nil))

	// Ratcheted: a stored component over the cap may be updated as long as it gains no trait.
	stored := appWithTraitTypes(repeatType("labels", maxTraitsPerComponent+5)...)
	relabelled := stored.DeepCopy()
	relabelled.Labels = map[string]string{"team": "shop"}
	require.Empty(t, validateTraitCounts(relabelled, stored))
	grown := appWithTraitTypes(repeatType("labels", maxTraitsPerComponent+6)...)
	require.Len(t, validateTraitCounts(grown, stored), 1)
	errs = h.ValidateUpdate(context.Background(), grown, stored, admission.Request{})
	require.NotEmpty(t, errs)
	assert.Equal(t, field.ErrorTypeTooMany, errs[0].Type)
}

// withPolicy adds an inline policy of type typ with properties props (JSON) to app.
func withPolicy(t *testing.T, app *v1beta1.Application, name, typ string, props interface{}) *v1beta1.Application {
	t.Helper()
	raw, err := json.Marshal(props)
	require.NoError(t, err)
	app.Spec.Policies = append(app.Spec.Policies, v1beta1.AppPolicy{Name: name, Type: typ, Properties: &runtime.RawExtension{Raw: raw}})
	return app
}

// patchTraits is n trait patches of distinct types, as an override policy writes them.
func patchTraits(n int) []map[string]interface{} {
	out := make([]map[string]interface{}, n)
	for i := range out {
		out[i] = map[string]interface{}{"type": fmt.Sprintf("labels-%d", i)}
	}
	return out
}

// The cap counts the traits a component has once the Application's override and env-binding
// policies have patched it, not only those written on it: a component with one inline trait and
// an override policy that adds 1,500 still reached a render with 1,501 traits. The check is the
// patch itself (envbinding.PatchComponents, which the controller's deploy step runs too), so no
// definition is read. Ratcheted on update, as the inline cap is.
func TestTraitCountCapsThePatchedComponents(t *testing.T) {
	h := conflictScaleHandler(t)
	override := func(n int) *v1beta1.Application {
		return withPolicy(t, appWithTraitTypes("labels"), "grow", "override",
			map[string]interface{}{"components": []map[string]interface{}{{"name": "web", "traits": patchTraits(n)}}})
	}
	start := time.Now()
	errs := h.ValidateCreate(context.Background(), override(1500), admission.Request{})
	require.Len(t, errs, 1, "%v", errs)
	assert.Equal(t, "spec.policies[0].properties", errs[0].Field)
	assert.Contains(t, errs[0].Error(), "more than the 1000 a component may have")
	assert.Less(t, time.Since(start), 5*time.Second)

	// Two policies that each fit, together past the cap.
	two := withPolicy(t, override(600), "more", "override",
		map[string]interface{}{"components": []map[string]interface{}{{"name": "", "traits": []map[string]interface{}{{"type": "gateway"}}}}})
	two.Spec.Policies[0].Properties.Raw, _ = json.Marshal(map[string]interface{}{"components": []map[string]interface{}{{"name": "web", "traits": patchTraits(999)}}})
	errs = validatePatchedTraitCounts(two, nil)
	require.Len(t, errs, 1, "%v", errs)
	assert.Equal(t, "spec.policies[1].properties", errs[0].Field)

	// An env-binding env, applied on its own.
	env := withPolicy(t, appWithTraitTypes("labels"), "envs", "env-binding", map[string]interface{}{"envs": []map[string]interface{}{
		{"name": "small", "patch": map[string]interface{}{"components": []map[string]interface{}{{"name": "web", "traits": patchTraits(10)}}}},
		{"name": "big", "patch": map[string]interface{}{"components": []map[string]interface{}{{"name": "web", "traits": patchTraits(1001)}}}},
	}})
	errs = validatePatchedTraitCounts(env, nil)
	require.Len(t, errs, 1, "%v", errs)
	assert.Equal(t, "spec.policies[0].properties.envs[1]", errs[0].Field)

	// At the cap is fine.
	require.Empty(t, validatePatchedTraitCounts(override(maxTraitsPerComponent-1), nil))

	// Ratcheted: a stored policy over the cap may stay while the Application is updated, as long
	// as it does not grow.
	stored := override(1500)
	relabelled := stored.DeepCopy()
	relabelled.Labels = map[string]string{"team": "shop"}
	require.Empty(t, validatePatchedTraitCounts(relabelled, stored))
	require.Len(t, validatePatchedTraitCounts(override(1501), stored), 1)
	errs = h.ValidateUpdate(context.Background(), override(1501), stored, admission.Request{})
	require.NotEmpty(t, errs)
	assert.Equal(t, "spec.policies[0].properties", errs[0].Field)
}
