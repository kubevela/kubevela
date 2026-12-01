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
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	velatypes "github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/oam"
)

// dropTrait is a TraitDefinition in vela-system with labels and annotations.
func dropTrait(name string, owners []metav1.OwnerReference, labels, annotations map[string]string) *v1beta1.TraitDefinition {
	return &v1beta1.TraitDefinition{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: velatypes.DefaultKubeVelaNS,
		OwnerReferences: owners, Labels: labels, Annotations: annotations}}
}

// appliedBy are the labels the addon Application's workflow puts on what
// its component applies.
func appliedBy(app, component string) map[string]string {
	return map[string]string{oam.LabelAppName: app, oam.LabelAppNamespace: velatypes.DefaultKubeVelaNS, oam.LabelAppComponent: component}
}

func appUsingTrait(name, trait string) *v1beta1.Application {
	return &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "team-a"}, Spec: v1beta1.ApplicationSpec{
		Components: []common.ApplicationComponent{{Name: "c", Type: "webservice", Traits: []common.ApplicationTrait{{Type: trait}}}}}}
}

func getTrait(t *testing.T, cli client.Client, name string) (*v1beta1.TraitDefinition, error) {
	t.Helper()
	def := &v1beta1.TraitDefinition{}
	err := cli.Get(context.Background(), client.ObjectKey{Namespace: velatypes.DefaultKubeVelaNS, Name: name}, def)
	return def, err
}

// A definition the addon installed that the new version no longer ships
// follows the rule for one its plan leaves out: pruned when unused, kept and
// deprecated while Applications use it or once an upgrade deprecated it.
func TestPlanUpgradeFindsDefinitionsTheAddonNoLongerShips(t *testing.T) {
	ctx := context.Background()
	cli := urClient(interceptor.Funcs{},
		dropTrait("gone-used", ownedBy("addon-x"), nil, nil),
		dropTrait("gone-idle", ownedBy("addon-x"), nil, nil),
		dropTrait("gone-deprecated", ownedBy("addon-x"), map[string]string{oam.LabelDefinitionDeprecated: "true"},
			map[string]string{oam.AnnotationDefinitionDeprecatedBy: "addon:x@1.5.0"}),
		dropTrait("gone-from-component", nil, appliedBy("addon-x", "addon-definitions"), nil),
		dropTrait("gone-step-from-component", nil, appliedBy("addon-x", "addon-step-definitions"), nil),
		dropTrait("from-resources", nil, appliedBy("addon-x", "resources"), nil),
		dropTrait("crate-member", ownedBy("addon-x"), map[string]string{velatypes.LabelDefinitionCrate: "aws-s3"}, nil),
		dropTrait("other-addons", ownedBy("addon-y"), nil, nil),
		dropTrait("someone-elses", nil, nil, nil),
		dropTrait("kept", ownedBy("addon-x"), nil, nil),
		appUsingTrait("shop", "gone-used"),
		appUsingTrait("tea", "from-resources"),
	)
	rendered := []*unstructured.Unstructured{renderedDef("TraitDefinition", "kept")}

	for name, plan := range map[string]*Plan{"without a plan": nil, "with a plan": {Addon: "x", Version: "2.0.0"}} {
		t.Run(name, func(t *testing.T) {
			up, err := PlanUpgrade(ctx, cli, "addon-x", plan, rendered)
			require.NoError(t, err)
			assert.Equal(t, []DefinitionRef{{Kind: "TraitDefinition", Name: "kept"}}, up.Kept)
			assert.Equal(t, []DefinitionRef{
				{Kind: "TraitDefinition", Name: "gone-from-component"},
				{Kind: "TraitDefinition", Name: "gone-idle"},
				{Kind: "TraitDefinition", Name: "gone-step-from-component"},
			}, up.Prune)
			assert.Equal(t, []DeprecatedDefinition{
				{DefinitionRef: DefinitionRef{Kind: "TraitDefinition", Name: "gone-deprecated"}, By: "addon:x@1.5.0"},
				{DefinitionRef: DefinitionRef{Kind: "TraitDefinition", Name: "gone-used"}, UsedBy: []types.NamespacedName{{Namespace: "team-a", Name: "shop"}}},
			}, up.Deprecate)
		})
	}

	up, err := PlanUpgrade(ctx, cli, "addon-x", nil, rendered)
	require.NoError(t, err)
	require.NoError(t, applyUpgrade(ctx, cli, "addon:x@2.0.0", up))
	for _, name := range []string{"gone-idle", "gone-from-component", "gone-step-from-component"} {
		_, err := getTrait(t, cli, name)
		assert.True(t, apierrors.IsNotFound(err), "%s is pruned", name)
	}
	used, err := getTrait(t, cli, "gone-used")
	require.NoError(t, err)
	assert.Equal(t, "true", used.Labels[oam.LabelDefinitionDeprecated])
	assert.Equal(t, "addon:x@2.0.0", used.Annotations[oam.AnnotationDefinitionDeprecatedBy])
	deprecated, err := getTrait(t, cli, "gone-deprecated")
	require.NoError(t, err)
	assert.Equal(t, "addon:x@1.5.0", deprecated.Annotations[oam.AnnotationDefinitionDeprecatedBy], "the version that first deprecated it")
	for _, name := range []string{"from-resources", "crate-member", "other-addons", "someone-elses", "kept"} {
		def, err := getTrait(t, cli, name)
		require.NoError(t, err, "%s is left alone", name)
		assert.Empty(t, def.Annotations[oam.AnnotationDefinitionDeprecatedBy], "%s is left alone", name)
	}

	listed, err := DeprecatedDefinitionsOf(ctx, cli, "addon-x")
	require.NoError(t, err)
	assert.Equal(t, []DeprecatedDefinition{
		{DefinitionRef: DefinitionRef{Kind: "TraitDefinition", Name: "gone-deprecated"}, By: "addon:x@1.5.0"},
		{DefinitionRef: DefinitionRef{Kind: "TraitDefinition", Name: "gone-used"}, By: "addon:x@2.0.0", UsedBy: []types.NamespacedName{{Namespace: "team-a", Name: "shop"}}},
	}, listed, "vela addon status lists it")
}

// Listing the installed definitions fails the plan.
func TestPlanUpgradeFailsWhenTheInstalledDefinitionsCannotBeListed(t *testing.T) {
	cli := urClient(interceptor.Funcs{List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
		if _, ok := list.(*unstructured.UnstructuredList); ok {
			return errURBoom
		}
		return c.List(ctx, list, opts...)
	}})
	_, err := PlanUpgrade(context.Background(), cli, "addon-x", nil, nil)
	require.ErrorIs(t, err, errURBoom)
}

// The addon component applies the definitions it renders, so one the addon
// no longer ships is rendered from the cluster while Applications use it.
func TestDeprecatedInUseKeepsDefinitionsTheAddonNoLongerShips(t *testing.T) {
	ctx := context.Background()
	used := dropTrait("gone-used", nil, appliedBy("addon-x", "addon-definitions"), map[string]string{"keep": "me"})
	used.UID = "uid-1"
	used.ManagedFields = []metav1.ManagedFieldsEntry{{Manager: "kubevela", Operation: metav1.ManagedFieldsOperationUpdate,
		APIVersion: "core.oam.dev/v1beta1", FieldsType: "FieldsV1", FieldsV1: &metav1.FieldsV1{Raw: []byte("{}")}}}
	used.Spec.Reference.Name = "deployments.apps"
	used.Status.ConfigMapRef = "schema-gone-used"
	cli := urClient(interceptor.Funcs{},
		used,
		dropTrait("gone-idle", nil, appliedBy("addon-x", "addon-definitions"), nil),
		appUsingTrait("shop", "gone-used"),
	)

	got, err := DeprecatedInUse(ctx, cli, "addon-x", "addon:x@2.0.0", nil, []*unstructured.Unstructured{renderedDef("TraitDefinition", "fresh")})
	require.NoError(t, err)
	require.Len(t, got, 1, "only the definition in use is kept")
	kept := got[0]
	assert.Equal(t, "TraitDefinition", kept.GetKind())
	assert.Equal(t, "gone-used", kept.GetName())
	assert.Equal(t, velatypes.DefaultKubeVelaNS, kept.GetNamespace())
	assert.Equal(t, "true", kept.GetLabels()[oam.LabelDefinitionDeprecated])
	assert.Equal(t, "addon:x@2.0.0", kept.GetAnnotations()[oam.AnnotationDefinitionDeprecatedBy])
	assert.Equal(t, "me", kept.GetAnnotations()["keep"])
	ref, _, _ := unstructured.NestedString(kept.Object, "spec", "definitionRef", "name")
	assert.Equal(t, "deployments.apps", ref, "the installed spec is kept")
	assert.Empty(t, kept.GetResourceVersion())
	assert.Empty(t, kept.GetUID())
	assert.Empty(t, kept.GetManagedFields())
	_, hasCreated, _ := unstructured.NestedString(kept.Object, "metadata", "creationTimestamp")
	assert.False(t, hasCreated)
	_, hasStatus := kept.Object["status"]
	assert.False(t, hasStatus)
}

// The CLI and VelaUX install path deprecates a definition the new version
// no longer ships while an Application uses it, and prunes an unused one,
// whether or not the addon has a plan.
func TestICDispatchDeprecatesADefinitionTheAddonNoLongerShips(t *testing.T) {
	for name, pkg := range map[string]*InstallPackage{
		"plain addon":       {Meta: Meta{Name: "x", Version: "2.0.0"}},
		"conditional addon": icUpgradingPackage(t),
	} {
		t.Run(name, func(t *testing.T) {
			cli := icClient(interceptor.Funcs{},
				dropTrait("gone-used", ownedBy("addon-x"), nil, nil),
				dropTrait("gone-idle", ownedBy("addon-x"), nil, nil),
				appUsingTrait("shop", "gone-used"),
			)
			h, err := icDispatch(cli, pkg)
			require.NoError(t, err)

			require.NotNil(t, h.upgrade)
			assert.Contains(t, h.upgrade.Prune, DefinitionRef{Kind: "TraitDefinition", Name: "gone-idle"})
			assert.Equal(t, []DeprecatedDefinition{{DefinitionRef: DefinitionRef{Kind: "TraitDefinition", Name: "gone-used"},
				UsedBy: []types.NamespacedName{{Namespace: "team-a", Name: "shop"}}}}, h.upgrade.Deprecate)
			_, err = getTrait(t, cli, "gone-idle")
			assert.True(t, apierrors.IsNotFound(err), "pruned")
			def, err := getTrait(t, cli, "gone-used")
			require.NoError(t, err)
			assert.Equal(t, "true", def.Labels[oam.LabelDefinitionDeprecated])
			assert.Equal(t, "addon:x@2.0.0", def.Annotations[oam.AnnotationDefinitionDeprecatedBy])
		})
	}
}

// An upgrade waiting on an acknowledgement names a definition the new
// version no longer ships among those it affects, and not one it still does.
func TestAffectedDefinitionsNameDefinitionsTheAddonNoLongerShips(t *testing.T) {
	cli := urClient(interceptor.Funcs{},
		dropTrait("gone-used", ownedBy("addon-x"), nil, nil),
		dropTrait("kept-used", ownedBy("addon-x"), nil, nil),
		appUsingTrait("shop", "gone-used"),
		appUsingTrait("tea", "kept-used"),
	)
	pkg := &InstallPackage{Meta: Meta{Name: "x", Version: "2.0.0"}, Plan: &Plan{Addon: "x", Version: "2.0.0"},
		Definitions: []ElementFile{{Name: "kept-used.yaml", Data: "apiVersion: core.oam.dev/v1beta1\nkind: TraitDefinition\nmetadata:\n  name: kept-used\n"}}}
	got, err := affectedDefinitions(context.Background(), cli, pkg)
	require.NoError(t, err)
	assert.Equal(t, []DeprecatedDefinition{{DefinitionRef: DefinitionRef{Kind: "TraitDefinition", Name: "gone-used"},
		UsedBy: []types.NamespacedName{{Namespace: "team-a", Name: "shop"}}}}, got)
}

// A deprecated definition the addon installed keeps the addon in use while
// an Application uses it, though its Application no longer lists it: kept
// from a version that dropped it, or one a scenario deselected.
func TestCheckAddonHasBeenUsedByDeprecatedDefinitions(t *testing.T) {
	deprecated := func(name string, owners []metav1.OwnerReference, labels map[string]string) *v1beta1.TraitDefinition {
		if labels == nil {
			labels = map[string]string{}
		}
		labels[oam.LabelDefinitionDeprecated] = "true"
		return dropTrait(name, owners, labels, map[string]string{oam.AnnotationDefinitionDeprecatedBy: "addon:x@2.0.0"})
	}
	addonApp := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "addon-x", Namespace: velatypes.DefaultKubeVelaNS,
		Annotations: map[string]string{traitDefAnnotation: "listed"}}}
	defs := []client.Object{
		addonApp,
		dropTrait("listed", ownedBy("addon-x"), nil, nil),
		deprecated("owned", ownedBy("addon-x"), nil),
		deprecated("from-component", nil, appliedBy("addon-x", DefinitionsComponent)),
		deprecated("other-addons", ownedBy("addon-y"), nil),
		dropTrait("undeprecated", ownedBy("addon-x"), nil, nil),
	}
	for _, trait := range []string{"owned", "from-component"} {
		t.Run(trait, func(t *testing.T) {
			cli := urClient(interceptor.Funcs{}, append(defs, appUsingTrait("shop", trait))...)
			used, err := checkAddonHasBeenUsed(context.Background(), cli, "x", *addonApp, nil)
			require.NoError(t, err)
			require.Len(t, used, 1)
			assert.Equal(t, "shop", used[0].Name)
			assert.ErrorContains(t, DisableAddon(context.Background(), cli, "x", nil, false), "team-a/shop", "disable is refused")
		})
	}
	for _, trait := range []string{"other-addons", "undeprecated"} {
		t.Run(trait, func(t *testing.T) {
			cli := urClient(interceptor.Funcs{}, append(defs, appUsingTrait("shop", trait))...)
			used, err := checkAddonHasBeenUsed(context.Background(), cli, "x", *addonApp, nil)
			require.NoError(t, err)
			assert.Empty(t, used)
		})
	}
}
