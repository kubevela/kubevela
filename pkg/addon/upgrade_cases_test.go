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

package addon

import (
	"context"
	"errors"
	"testing"

	wfv1alpha1 "github.com/kubevela/pkg/apis/oam/v1alpha1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/oam"
	httpoption "github.com/oam-dev/kubevela/pkg/utils/common"
)

var errURBoom = errors.New("boom")

// urClient builds a fake client over objs whose calls go through funcs.
func urClient(funcs interceptor.Funcs, objs ...client.Object) client.Client {
	return fake.NewClientBuilder().WithScheme(httpoption.Scheme).WithObjects(objs...).WithInterceptorFuncs(funcs).Build()
}

// urFailApplicationList fails listing Applications and passes every other list through.
func urFailApplicationList(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
	if _, ok := list.(*v1beta1.ApplicationList); ok {
		return errURBoom
	}
	return c.List(ctx, list, opts...)
}

func urOwnedDef(name string, labels, annotations map[string]string) *v1beta1.ComponentDefinition {
	return &v1beta1.ComponentDefinition{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "vela-system",
		OwnerReferences: ownedBy("addon-x"), Labels: labels, Annotations: annotations}}
}

func TestPlanUpgradeReadError(t *testing.T) {
	cli := urClient(interceptor.Funcs{Get: func(context.Context, client.WithWatch, client.ObjectKey, client.Object, ...client.GetOption) error {
		return errURBoom
	}})
	_, err := PlanUpgrade(context.Background(), cli, "addon-x", &Plan{}, []*unstructured.Unstructured{renderedDef("ComponentDefinition", "a")})
	require.ErrorIs(t, err, errURBoom)
	assert.Contains(t, err.Error(), "read definition a")
}

func TestPlanUpgradeListError(t *testing.T) {
	cli := urClient(interceptor.Funcs{List: urFailApplicationList}, urOwnedDef("a", nil, nil))
	plan := &Plan{Definitions: map[string]bool{"a": false}}
	_, err := PlanUpgrade(context.Background(), cli, "addon-x", plan, []*unstructured.Unstructured{renderedDef("ComponentDefinition", "a")})
	require.ErrorIs(t, err, errURBoom)
	assert.Contains(t, err.Error(), "list applications")
}

// A rendered definition with no namespace is looked up in vela-system, and one
// pending for the addon Application counts as installed by it.
func TestPlanUpgradeDefaultNamespaceAndPending(t *testing.T) {
	pending := &v1beta1.TraitDefinition{ObjectMeta: metav1.ObjectMeta{Name: "p", Namespace: "vela-system",
		Labels: map[string]string{oam.LabelAddonPending: "addon-x"}}}
	cli := urClient(interceptor.Funcs{}, urOwnedDef("a", nil, nil), pending)
	bare := defObj("ComponentDefinition", "a")
	bare.SetAPIVersion("core.oam.dev/v1beta1")
	plan := &Plan{Definitions: map[string]bool{"p": false}}
	up, err := PlanUpgrade(context.Background(), cli, "addon-x", plan, []*unstructured.Unstructured{bare, renderedDef("TraitDefinition", "p")})
	require.NoError(t, err)
	assert.Equal(t, []DefinitionRef{{Kind: "ComponentDefinition", Name: "a"}}, up.Kept)
	assert.Equal(t, []DefinitionRef{{Kind: "TraitDefinition", Name: "p"}}, up.Prune)
}

func TestApplyUpgradeErrors(t *testing.T) {
	ctx := context.Background()
	t.Run("prune fails", func(t *testing.T) {
		cli := urClient(interceptor.Funcs{Delete: func(context.Context, client.WithWatch, client.Object, ...client.DeleteOption) error {
			return errURBoom
		}})
		err := applyUpgrade(ctx, cli, "addon:x@2", &UpgradePlan{Prune: []DefinitionRef{{Kind: "TraitDefinition", Name: "t"}}})
		require.ErrorIs(t, err, errURBoom)
		assert.Contains(t, err.Error(), "prune TraitDefinition t")
	})
	t.Run("prune of a definition already gone", func(t *testing.T) {
		assert.NoError(t, applyUpgrade(ctx, urClient(interceptor.Funcs{}), "addon:x@2", &UpgradePlan{Prune: []DefinitionRef{{Kind: "TraitDefinition", Name: "t"}}}))
	})
	t.Run("deprecate a missing definition", func(t *testing.T) {
		err := applyUpgrade(ctx, urClient(interceptor.Funcs{}), "addon:x@2", &UpgradePlan{Deprecate: []DeprecatedDefinition{{DefinitionRef: DefinitionRef{Kind: "ComponentDefinition", Name: "gone"}}}})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "read ComponentDefinition gone")
	})
	t.Run("restore a missing definition", func(t *testing.T) {
		err := applyUpgrade(ctx, urClient(interceptor.Funcs{}), "addon:x@2", &UpgradePlan{Restore: []DefinitionRef{{Kind: "ComponentDefinition", Name: "gone"}}})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "read ComponentDefinition gone")
	})
	t.Run("patch fails", func(t *testing.T) {
		cli := urClient(interceptor.Funcs{Patch: func(context.Context, client.WithWatch, client.Object, client.Patch, ...client.PatchOption) error {
			return errURBoom
		}}, urOwnedDef("a", nil, nil))
		err := applyUpgrade(ctx, cli, "addon:x@2", &UpgradePlan{Deprecate: []DeprecatedDefinition{{DefinitionRef: DefinitionRef{Kind: "ComponentDefinition", Name: "a"}}}})
		require.ErrorIs(t, err, errURBoom)
		assert.Contains(t, err.Error(), "mark ComponentDefinition a")
	})
}

// Every place an Application names a definition counts as a use, once per
// Application; built-in policy and step types and unresolvable types do not.
func TestDefinitionUsersReadsEverySpecPlace(t *testing.T) {
	raw := func(s string) *runtime.RawExtension { return &runtime.RawExtension{Raw: []byte(s)} }
	step := func(typ string, sub ...string) wfv1alpha1.WorkflowStep {
		s := wfv1alpha1.WorkflowStep{WorkflowStepBase: wfv1alpha1.WorkflowStepBase{Name: typ, Type: typ}}
		for _, t := range sub {
			s.SubSteps = append(s.SubSteps, wfv1alpha1.WorkflowStepBase{Name: t, Type: t})
		}
		return s
	}
	crateBacked := &v1beta1.ComponentDefinition{ObjectMeta: metav1.ObjectMeta{Name: "crated", Namespace: "vela-system"},
		Spec: v1beta1.ComponentDefinitionSpec{Crate: "aws"}}
	app := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "shop", Namespace: "team-a"}, Spec: v1beta1.ApplicationSpec{
		Components: []common.ApplicationComponent{
			{Name: "a", Type: "web", Traits: []common.ApplicationTrait{{Type: "scaler"}}},
			{Name: "b", Type: "web"},
			{Name: "c", Type: "crated"},
		},
		Policies: []v1beta1.AppPolicy{
			{Name: "o", Type: "override", Properties: raw(`{"components":[{"type":"worker","traits":[{"type":"gateway"}]}]}`)},
			{Name: "g", Type: "garbage-collect"},
			{Name: "q", Type: "quota"},
		},
		Workflow: &v1beta1.Workflow{Steps: []wfv1alpha1.WorkflowStep{
			step("notify"), step("step-group", "deploy-x", "suspend"),
		}},
		Sources: []v1beta1.ApplicationSource{{Name: "s", Type: "git"}},
	}}
	cli := urClient(interceptor.Funcs{}, app, crateBacked)
	users, err := definitionUsers(context.Background(), cli)
	require.NoError(t, err)
	shop := []types.NamespacedName{{Namespace: "team-a", Name: "shop"}}
	assert.Equal(t, map[string][]types.NamespacedName{
		"ComponentDefinition/web":         shop,
		"ComponentDefinition/worker":      shop,
		"TraitDefinition/scaler":          shop,
		"TraitDefinition/gateway":         shop,
		"PolicyDefinition/quota":          shop,
		"WorkflowStepDefinition/notify":   shop,
		"WorkflowStepDefinition/deploy-x": shop,
		"SourceDefinition/git":            shop,
	}, users)
}

func TestDeprecatedDefinitionsOfErrors(t *testing.T) {
	t.Run("listing definitions fails", func(t *testing.T) {
		cli := urClient(interceptor.Funcs{List: func(context.Context, client.WithWatch, client.ObjectList, ...client.ListOption) error {
			return errURBoom
		}})
		_, err := DeprecatedDefinitionsOf(context.Background(), cli, "addon-x")
		require.ErrorIs(t, err, errURBoom)
		assert.Contains(t, err.Error(), "list ComponentDefinitions")
	})
	t.Run("listing applications fails", func(t *testing.T) {
		cli := urClient(interceptor.Funcs{List: urFailApplicationList},
			urOwnedDef("a", nil, map[string]string{oam.AnnotationDefinitionDeprecatedBy: "addon:x@1"}))
		_, err := DeprecatedDefinitionsOf(context.Background(), cli, "addon-x")
		require.ErrorIs(t, err, errURBoom)
	})
}

func TestDeprecatedInUse(t *testing.T) {
	ctx := context.Background()
	rendered := []*unstructured.Unstructured{renderedDef("ComponentDefinition", "used"), renderedDef("ComponentDefinition", "idle"),
		renderedDef("ComponentDefinition", "fresh")}
	plan := &Plan{Definitions: map[string]bool{"used": false, "idle": false}}

	t.Run("no plan keeps nothing", func(t *testing.T) {
		got, err := DeprecatedInUse(ctx, urClient(interceptor.Funcs{}), "addon-x", "addon:x@2", nil, rendered)
		require.NoError(t, err)
		assert.Nil(t, got)
	})
	t.Run("reading fails", func(t *testing.T) {
		cli := urClient(interceptor.Funcs{Get: func(context.Context, client.WithWatch, client.ObjectKey, client.Object, ...client.GetOption) error {
			return errURBoom
		}})
		_, err := DeprecatedInUse(ctx, cli, "addon-x", "addon:x@2", plan, rendered)
		require.ErrorIs(t, err, errURBoom)
	})
	t.Run("only used definitions are kept, with the version that first deprecated them", func(t *testing.T) {
		cli := urClient(interceptor.Funcs{},
			urOwnedDef("used", nil, map[string]string{oam.AnnotationDefinitionDeprecatedBy: "addon:x@1.5.0"}),
			urOwnedDef("idle", nil, map[string]string{oam.AnnotationDefinitionDeprecatedBy: "addon:x@1.5.0"}),
			&v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "shop", Namespace: "team-a"}, Spec: v1beta1.ApplicationSpec{
				Components: []common.ApplicationComponent{{Name: "c", Type: "used"}}}},
		)
		got, err := DeprecatedInUse(ctx, cli, "addon-x", "addon:x@2.0.0", plan, rendered)
		require.NoError(t, err)
		require.Len(t, got, 1)
		assert.Equal(t, "used", got[0].GetName())
		assert.Equal(t, "true", got[0].GetLabels()[oam.LabelDefinitionDeprecated])
		assert.Equal(t, "addon:x@1.5.0", got[0].GetAnnotations()[oam.AnnotationDefinitionDeprecatedBy])
		assert.Empty(t, rendered[0].GetAnnotations(), "the rendered object is not changed")
	})
}
