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
	"strings"
	"testing"

	wfv1alpha1 "github.com/kubevela/pkg/apis/oam/v1alpha1"
	"github.com/kubevela/pkg/controller/sharding"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	featuregatetesting "k8s.io/component-base/featuregate/testing"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1alpha1"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/crate/naming"
	"github.com/oam-dev/kubevela/pkg/features"
	"github.com/oam-dev/kubevela/pkg/oam"
)

func overridePolicy(t *testing.T, spec v1alpha1.OverridePolicySpec) v1beta1.AppPolicy {
	raw, err := json.Marshal(spec)
	require.NoError(t, err)
	return v1beta1.AppPolicy{Name: "override", Type: v1alpha1.OverridePolicyType, Properties: &runtime.RawExtension{Raw: raw}}
}

// A restriction binds every definition an Application uses, however it names it: inline, through
// an override policy, by its crate name, or in a Workflow its workflow.ref names.
func TestValidateDefinitionNamespacesThroughIndirection(t *testing.T) {
	restrictedTrait := &v1beta1.TraitDefinition{
		ObjectMeta: metav1.ObjectMeta{Name: "privileged", Namespace: oam.SystemDefinitionNamespace},
		Spec:       v1beta1.TraitDefinitionSpec{Restrictions: nsRestrictions([]string{"platform"})},
	}
	restrictedStep := &v1beta1.WorkflowStepDefinition{
		ObjectMeta: metav1.ObjectMeta{Name: "admin-step", Namespace: oam.SystemDefinitionNamespace},
		Spec:       v1beta1.WorkflowStepDefinitionSpec{Restrictions: nsRestrictions([]string{"platform"})},
	}

	t.Run("a component type set by an override policy", func(t *testing.T) {
		h := nsRestrictHandler(t, restrictedCompDef("admin-only", oam.SystemDefinitionNamespace, "platform"))
		app := appUsing("tenant-a", "webservice")
		app.Spec.Policies = []v1beta1.AppPolicy{overridePolicy(t, v1alpha1.OverridePolicySpec{
			Components: []v1alpha1.EnvComponentPatch{{Name: "web", Type: "admin-only"}},
		})}
		errs := restrictionErrs(h, app)
		require.Len(t, errs, 1)
		assert.Equal(t, "spec.policies[0].properties.components[0].type", errs[0].Field)
	})

	t.Run("a trait an override policy adds", func(t *testing.T) {
		h := nsRestrictHandler(t, restrictedTrait)
		app := appUsing("tenant-a", "webservice")
		app.Spec.Policies = []v1beta1.AppPolicy{overridePolicy(t, v1alpha1.OverridePolicySpec{
			Components: []v1alpha1.EnvComponentPatch{{Name: "web", Traits: []v1alpha1.EnvTraitPatch{{Type: "privileged"}}}},
		})}
		errs := restrictionErrs(h, app)
		require.Len(t, errs, 1)
		assert.Equal(t, "spec.policies[0].properties.components[0].traits[0].type", errs[0].Field)
	})

	t.Run("a component type an env-binding policy patches in", func(t *testing.T) {
		h := nsRestrictHandler(t, restrictedCompDef("admin-only", oam.SystemDefinitionNamespace, "platform"))
		app := appUsing("tenant-a", "webservice")
		app.Spec.Policies = []v1beta1.AppPolicy{envBindingPolicy(t, v1alpha1.EnvComponentPatch{Name: "web", Type: "admin-only"})}
		errs := restrictionErrs(h, app)
		require.Len(t, errs, 1)
		assert.Equal(t, "spec.policies[0].properties.envs[1].patch.components[0].type", errs[0].Field)
	})

	t.Run("a trait an env-binding policy patches in", func(t *testing.T) {
		h := nsRestrictHandler(t, restrictedTrait)
		app := appUsing("tenant-a", "webservice")
		app.Spec.Policies = []v1beta1.AppPolicy{envBindingPolicy(t, v1alpha1.EnvComponentPatch{Name: "web", Traits: []v1alpha1.EnvTraitPatch{{Type: "privileged"}}})}
		errs := restrictionErrs(h, app)
		require.Len(t, errs, 1)
		assert.Equal(t, "spec.policies[0].properties.envs[1].patch.components[0].traits[0].type", errs[0].Field)
	})

	t.Run("a trait an env-binding patch disables is not used", func(t *testing.T) {
		h := nsRestrictHandler(t, restrictedTrait)
		app := appUsing("tenant-a", "webservice")
		app.Spec.Policies = []v1beta1.AppPolicy{envBindingPolicy(t, v1alpha1.EnvComponentPatch{Name: "web", Traits: []v1alpha1.EnvTraitPatch{{Type: "privileged", Disable: true}}})}
		assert.Empty(t, restrictionErrs(h, app))
	})

	t.Run("an env-binding Policy object a deploy step loads", func(t *testing.T) {
		props := envBindingPolicy(t, v1alpha1.EnvComponentPatch{Name: "web", Type: "admin-only"}).Properties
		h := nsRestrictHandlerWithPolicies(t, restrictedCompDef("admin-only", oam.SystemDefinitionNamespace, "platform"),
			&v1alpha1.Policy{ObjectMeta: metav1.ObjectMeta{Name: "envs", Namespace: "tenant-a"}, Type: v1alpha1.EnvBindingPolicyType, Properties: props})
		app := appUsing("tenant-a", "webservice")
		app.Spec.Workflow = &v1beta1.Workflow{Steps: []wfv1alpha1.WorkflowStep{{WorkflowStepBase: wfv1alpha1.WorkflowStepBase{
			Name: "deploy", Type: "deploy", Properties: &runtime.RawExtension{Raw: []byte(`{"policies":["envs"]}`)}}}}}
		errs := restrictionErrs(h, app)
		require.Len(t, errs, 1)
		assert.Equal(t, "spec.workflow.steps[0].properties.policies[0]", errs[0].Field)
	})

	t.Run("a type beside a field given as an expression", func(t *testing.T) {
		// A typed read of these properties fails on the string where a bool belongs, which must not
		// leave the type beside it unchecked.
		h := nsRestrictHandler(t, restrictedCompDef("admin-only", oam.SystemDefinitionNamespace, "platform"))
		app := appUsing("tenant-a", "webservice")
		app.Spec.Policies = []v1beta1.AppPolicy{rawPolicy(v1alpha1.OverridePolicyType,
			`{"components":[{"name":"web","type":"admin-only","traits":[{"type":"scaler","disable":"$(false)"}]}]}`)}
		errs := restrictionErrs(h, app)
		require.Len(t, errs, 1)
		assert.Equal(t, "spec.policies[0].properties.components[0].type", errs[0].Field)
	})

	// The render decodes a patch into its type, matching keys in any case.
	for name, tc := range map[string]struct {
		properties string
		fields     []string
	}{
		"keys written in another case": {`{"Components":[{"name":"web","Type":"admin-only"}]}`,
			[]string{"spec.policies[0].properties.Components[0].Type"}},
		"one type in each case": {`{"components":[{"name":"web","type":"webservice","TYPE":"admin-only"}]}`,
			[]string{"spec.policies[0].properties.components[0].TYPE"}},
		"a trait's keys in another case": {`{"components":[{"name":"web","Traits":[{"Type":"privileged"}]}]}`,
			[]string{"spec.policies[0].properties.components[0].Traits[0].Type"}},
		"a disable that is an expression, not yet known": {`{"components":[{"name":"web","traits":[{"type":"privileged","disable":"$(true)"}]}]}`,
			[]string{"spec.policies[0].properties.components[0].traits[0].type"}},
	} {
		t.Run(name, func(t *testing.T) {
			h := nsRestrictHandler(t, restrictedCompDef("admin-only", oam.SystemDefinitionNamespace, "platform"), restrictedTrait)
			app := appUsing("tenant-a", "webservice")
			app.Spec.Policies = []v1beta1.AppPolicy{rawPolicy(v1alpha1.OverridePolicyType, tc.properties)}
			errs := restrictionErrs(h, app)
			got := make([]string, 0, len(errs))
			for _, e := range errs {
				got = append(got, e.Field)
			}
			assert.ElementsMatch(t, tc.fields, got)
		})
	}

	t.Run("an env-binding written in another case", func(t *testing.T) {
		h := nsRestrictHandler(t, restrictedCompDef("admin-only", oam.SystemDefinitionNamespace, "platform"))
		app := appUsing("tenant-a", "webservice")
		app.Spec.Policies = []v1beta1.AppPolicy{rawPolicy(v1alpha1.EnvBindingPolicyType,
			`{"Envs":[{"name":"prod","Patch":{"Components":[{"name":"web","Type":"admin-only"}]}}]}`)}
		errs := restrictionErrs(h, app)
		require.Len(t, errs, 1)
		assert.Equal(t, "spec.policies[0].properties.Envs[0].Patch.Components[0].Type", errs[0].Field)
	})

	t.Run("a crate type, named by crate, version and name", func(t *testing.T) {
		installed := restrictedCompDef(naming.DefinitionName("storage", "v1", "bucket"), oam.SystemDefinitionNamespace, "platform")
		installed.Labels = naming.IdentityLabels("storage", "v1", "bucket")
		installed.Annotations = map[string]string{naming.AnnoFullNameKey: naming.FullName("storage", "v1", "bucket")}
		installed.Spec.Crate, installed.Spec.APIVersion = "storage", "v1"
		h := nsRestrictHandler(t, installed)
		errs := restrictionErrs(h, appUsing("tenant-a", "storage/v1/bucket"))
		require.Len(t, errs, 1)
		assert.Equal(t, "spec.components[0].type", errs[0].Field)
	})

	t.Run("a step of the Workflow workflow.ref names", func(t *testing.T) {
		wf := &wfv1alpha1.Workflow{
			ObjectMeta:   metav1.ObjectMeta{Name: "shared-release", Namespace: "tenant-a"},
			WorkflowSpec: wfv1alpha1.WorkflowSpec{Steps: []wfv1alpha1.WorkflowStep{{WorkflowStepBase: wfv1alpha1.WorkflowStepBase{Name: "go", Type: "admin-step"}}}},
		}
		h := nsRestrictHandlerWithWorkflows(t, restrictedStep, wf)
		app := appUsing("tenant-a", "webservice")
		app.Spec.Workflow = &v1beta1.Workflow{Ref: "shared-release"}
		errs := restrictionErrs(h, app)
		require.Len(t, errs, 1)
		assert.Equal(t, "spec.workflow.ref", errs[0].Field)
	})
}

// A type a policy patch sets is substituted by the render before it is used, so as an expression
// it names nothing admission could judge. It is refused, wherever the patch is.
func TestPolicyPatchTypeCannotBeAnExpression(t *testing.T) {
	const expr = "$(context.appAnnotations.t)"
	refused := func(t *testing.T, h *ValidatingHandler, app *v1beta1.Application, field string) {
		t.Helper()
		errs := h.ValidatePolicyPatchTypes(context.Background(), app)
		require.Len(t, errs, 1)
		assert.Equal(t, field, errs[0].Field)
		assert.Contains(t, errs[0].Detail, "cannot be an expression")
	}

	t.Run("an override's component type", func(t *testing.T) {
		app := appUsing("tenant-a", "webservice")
		app.Spec.Policies = []v1beta1.AppPolicy{overridePolicy(t, v1alpha1.OverridePolicySpec{
			Components: []v1alpha1.EnvComponentPatch{{Name: "web", Type: expr}},
		})}
		refused(t, nsRestrictHandler(t), app, "spec.policies[0].properties.components[0].type")
	})

	t.Run("an override's trait type", func(t *testing.T) {
		app := appUsing("tenant-a", "webservice")
		app.Spec.Policies = []v1beta1.AppPolicy{overridePolicy(t, v1alpha1.OverridePolicySpec{
			Components: []v1alpha1.EnvComponentPatch{{Name: "web", Traits: []v1alpha1.EnvTraitPatch{{Type: "x-" + expr}}}},
		})}
		refused(t, nsRestrictHandler(t), app, "spec.policies[0].properties.components[0].traits[0].type")
	})

	t.Run("an env-binding patch's component type", func(t *testing.T) {
		app := appUsing("tenant-a", "webservice")
		app.Spec.Policies = []v1beta1.AppPolicy{envBindingPolicy(t, v1alpha1.EnvComponentPatch{Name: "web", Type: expr})}
		refused(t, nsRestrictHandler(t), app, "spec.policies[0].properties.envs[1].patch.components[0].type")
	})

	t.Run("an override Policy object a deploy step loads", func(t *testing.T) {
		props := overridePolicy(t, v1alpha1.OverridePolicySpec{Components: []v1alpha1.EnvComponentPatch{{Name: "web", Type: expr}}}).Properties
		h := nsRestrictHandlerWithPolicies(t,
			&v1alpha1.Policy{ObjectMeta: metav1.ObjectMeta{Name: "swap", Namespace: "tenant-a"}, Type: v1alpha1.OverridePolicyType, Properties: props})
		app := appUsing("tenant-a", "webservice")
		app.Spec.Workflow = &v1beta1.Workflow{Steps: []wfv1alpha1.WorkflowStep{{WorkflowStepBase: wfv1alpha1.WorkflowStepBase{
			Name: "deploy", Type: "deploy", Properties: &runtime.RawExtension{Raw: []byte(`{"policies":["swap"]}`)}}}}}
		refused(t, h, app, "spec.workflow.steps[0].properties.policies[0]")
	})

	// Where the types are, given as one expression, they are as unknown as a type would be.
	for name, tc := range map[string]struct {
		policy v1beta1.AppPolicy
		field  string
	}{
		"an override's whole component list": {rawPolicy(v1alpha1.OverridePolicyType, `{"components":"`+expr+`"}`),
			"spec.policies[0].properties.components"},
		"one override component": {rawPolicy(v1alpha1.OverridePolicyType, `{"components":["`+expr+`"]}`),
			"spec.policies[0].properties.components[0]"},
		"an override component's traits": {rawPolicy(v1alpha1.OverridePolicyType, `{"components":[{"name":"web","traits":"`+expr+`"}]}`),
			"spec.policies[0].properties.components[0].traits"},
		"an env-binding's envs": {rawPolicy(v1alpha1.EnvBindingPolicyType, `{"envs":"`+expr+`"}`),
			"spec.policies[0].properties.envs"},
		"an env's patch": {rawPolicy(v1alpha1.EnvBindingPolicyType, `{"envs":[{"name":"prod","patch":"`+expr+`"}]}`),
			"spec.policies[0].properties.envs[0].patch"},
	} {
		t.Run(name, func(t *testing.T) {
			app := appUsing("tenant-a", "webservice")
			app.Spec.Policies = []v1beta1.AppPolicy{tc.policy}
			errs := nsRestrictHandler(t).ValidatePolicyPatchTypes(context.Background(), app)
			require.Len(t, errs, 1)
			assert.Equal(t, tc.field, errs[0].Field)
			assert.Contains(t, errs[0].Detail, "cannot be an expression")
		})
	}

	t.Run("an expression in the patch's properties is not a type", func(t *testing.T) {
		app := appUsing("tenant-a", "webservice")
		app.Spec.Policies = []v1beta1.AppPolicy{overridePolicy(t, v1alpha1.OverridePolicySpec{
			Components: []v1alpha1.EnvComponentPatch{{Name: "web", Type: "worker",
				Properties: &runtime.RawExtension{Raw: []byte(`{"image":"$(context.appAnnotations.image)"}`)}}},
		})}
		assert.Empty(t, nsRestrictHandler(t).ValidatePolicyPatchTypes(context.Background(), app))
	})
}

// A trait that does not declare conflictsWith inherits its parent's, as rendering does.
func TestValidateTraitConflictsInheritsThroughExtends(t *testing.T) {
	h := nsRestrictHandler(t,
		&v1beta1.TraitDefinition{
			ObjectMeta: metav1.ObjectMeta{Name: "expose", Namespace: oam.SystemDefinitionNamespace},
			Spec:       v1beta1.TraitDefinitionSpec{ConflictsWith: []string{"gateway"}},
		},
		&v1beta1.TraitDefinition{
			ObjectMeta: metav1.ObjectMeta{Name: "expose-internal", Namespace: oam.SystemDefinitionNamespace},
			Spec:       v1beta1.TraitDefinitionSpec{Extends: "expose"},
		},
		&v1beta1.TraitDefinition{ObjectMeta: metav1.ObjectMeta{Name: "gateway", Namespace: oam.SystemDefinitionNamespace}},
	)
	app := appUsing("default", "webservice")
	app.Spec.Components[0].Traits = []common.ApplicationTrait{{Type: "expose-internal"}, {Type: "gateway"}}
	errs := h.ValidateTraitConflicts(context.Background(), app)
	require.Len(t, errs, 1)
	assert.Contains(t, errs[0].Detail, `"expose-internal" conflicts with trait "gateway"`)
}

// envBindingPolicy is an env-binding policy with two envs: one that patches nothing, and one that
// applies patch, so a patch is reported at the env it is in.
func envBindingPolicy(t *testing.T, patch v1alpha1.EnvComponentPatch) v1beta1.AppPolicy {
	raw, err := json.Marshal(v1alpha1.EnvBindingSpec{Envs: []v1alpha1.EnvConfig{
		{Name: "staging"},
		{Name: "prod", Patch: v1alpha1.EnvPatch{Components: []v1alpha1.EnvComponentPatch{patch}}},
	}})
	require.NoError(t, err)
	return v1beta1.AppPolicy{Name: "envs", Type: v1alpha1.EnvBindingPolicyType, Properties: &runtime.RawExtension{Raw: raw}}
}

// rawPolicy is a policy of type typ with properties as written.
func rawPolicy(typ, properties string) v1beta1.AppPolicy {
	return v1beta1.AppPolicy{Name: "p", Type: typ, Properties: &runtime.RawExtension{Raw: []byte(properties)}}
}

// nsRestrictHandlerWithPolicies is nsRestrictHandler with the Policy kind registered.
func nsRestrictHandlerWithPolicies(t *testing.T, objs ...client.Object) *ValidatingHandler {
	t.Helper()
	scheme := runtime.NewScheme()
	require.NoError(t, v1beta1.AddToScheme(scheme))
	require.NoError(t, v1alpha1.AddToScheme(scheme))
	require.NoError(t, corev1.AddToScheme(scheme))
	return &ValidatingHandler{Client: fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).Build()}
}

// nsRestrictHandlerWithWorkflows is nsRestrictHandler with the Workflow kind registered.
func nsRestrictHandlerWithWorkflows(t *testing.T, objs ...client.Object) *ValidatingHandler {
	t.Helper()
	scheme := runtime.NewScheme()
	require.NoError(t, v1beta1.AddToScheme(scheme))
	require.NoError(t, corev1.AddToScheme(scheme))
	require.NoError(t, wfv1alpha1.AddToScheme(scheme))
	return &ValidatingHandler{Client: fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).Build()}
}

// The controller reports restricted uses an Application already has; a quota is a budget for
// new uses, so it is not reported there.
func TestRestrictionViolationsReportsRestrictionsNotQuotas(t *testing.T) {
	restricted := restrictedCompDef("admin-only", oam.SystemDefinitionNamespace, "platform")
	full := quotaCompDef("webservice", common.NamespaceQuota{Limit: i32(0)})
	h := nsRestrictHandler(t, restricted, full)
	app := appUsing("tenant-a", "webservice")
	app.Spec.Policies = []v1beta1.AppPolicy{overridePolicy(t, v1alpha1.OverridePolicySpec{
		Components: []v1alpha1.EnvComponentPatch{{Name: "web", Type: "admin-only"}},
	})}

	errs := RestrictionViolations(context.Background(), h.Client, app)
	require.Len(t, errs, 1)
	assert.Equal(t, "spec.policies[0].properties.components[0].type", errs[0].Field)
}

// The refusal of an expression type is part of admission, on create and on update; an update that
// leaves a stored one in place is admitted with a warning, as other stored problems are.
func TestAdmissionRefusesAnExpressionType(t *testing.T) {
	featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultMutableFeatureGate, features.ValidateDefinitionPermissions, false)
	// Sharding skips the rendering phase, which needs component definitions.
	oldSharding := sharding.EnableSharding
	sharding.EnableSharding = true
	t.Cleanup(func() { sharding.EnableSharding = oldSharding })

	h := nsRestrictHandlerWithPolicies(t,
		&v1beta1.ComponentDefinition{ObjectMeta: metav1.ObjectMeta{Name: "webservice", Namespace: oam.SystemDefinitionNamespace}})
	stored := func() *v1beta1.Application {
		app := appUsing("tenant-a", "webservice")
		app.Spec.Policies = []v1beta1.AppPolicy{rawPolicy(v1alpha1.OverridePolicyType,
			`{"components":[{"name":"web","type":"$(context.appAnnotations.t)"}]}`)}
		return app
	}

	errs, _ := h.ValidateCreate(context.Background(), stored(), admission.Request{})
	require.NotEmpty(t, errs)
	assert.Contains(t, errs.ToAggregate().Error(), "a definition type cannot be an expression")

	relabelled := stored()
	relabelled.Labels = map[string]string{"team": "shop"}
	errs, warnings := h.ValidateUpdate(context.Background(), relabelled, stored(), admission.Request{})
	assert.Empty(t, errs)
	assert.Contains(t, strings.Join(warnings, "\n"), "a definition type cannot be an expression")
}
