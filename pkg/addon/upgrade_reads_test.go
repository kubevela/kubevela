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
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	velatypes "github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/crate/naming"
	"github.com/oam-dev/kubevela/pkg/oam"
)

// failCrateLists fails every list selecting by label, which is how a crate's
// definitions are read, and passes every other list through.
var failCrateLists = interceptor.Funcs{List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
	for _, o := range opts {
		if _, ok := o.(client.MatchingLabels); ok {
			return errURBoom
		}
	}
	return c.List(ctx, list, opts...)
}}

// noSourceDefinitions serves no SourceDefinition kind, as a cluster without
// its CRD does.
var noSourceDefinitions = interceptor.Funcs{List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
	if u, ok := list.(*unstructured.UnstructuredList); ok && u.GetKind() == "SourceDefinitionList" {
		return &meta.NoKindMatchError{GroupKind: schema.GroupKind{Group: v1beta1.Group, Kind: "SourceDefinition"}}
	}
	return c.List(ctx, list, opts...)
}}

// A plan that keeps a crate line deprecated.
func keepsAWSS3V1() *Plan {
	return &Plan{Crates: map[string]CratePlan{"aws-s3": {DeprecatedLines: map[string]string{"v1": "addon:x@2.0.0"}}}}
}

func TestPlanUpgradeReads(t *testing.T) {
	ctx := context.Background()
	t.Run("a definition kind the cluster does not serve has none dropped", func(t *testing.T) {
		up, err := PlanUpgrade(ctx, urClient(noSourceDefinitions, dropTrait("gone", ownedBy("addon-x"), nil, nil)), "addon-x", nil, nil)
		require.NoError(t, err)
		assert.Equal(t, []DefinitionRef{{Kind: "TraitDefinition", Name: "gone"}}, up.Prune)
	})
	t.Run("the users of a dropped definition cannot be read", func(t *testing.T) {
		_, err := PlanUpgrade(ctx, urClient(interceptor.Funcs{List: urFailApplicationList}, dropTrait("gone", ownedBy("addon-x"), nil, nil)), "addon-x", nil, nil)
		require.ErrorIs(t, err, errURBoom)
	})
	t.Run("the crate definitions the plan keeps cannot be read", func(t *testing.T) {
		_, err := PlanUpgrade(ctx, urClient(failCrateLists), "addon-x", keepsAWSS3V1(), nil)
		require.ErrorIs(t, err, errURBoom)
	})
}

func TestDeprecatedDefinitionsShippedByReads(t *testing.T) {
	ctx := context.Background()
	deprecated := dropTrait("old", ownedBy("addon-x"), nil, map[string]string{oam.AnnotationDefinitionDeprecatedBy: "addon:x@2.0.0"})
	got, err := deprecatedDefinitionsShippedBy(ctx, urClient(noSourceDefinitions, deprecated), "addon-x")
	require.NoError(t, err, "a kind the cluster does not serve has none to list")
	assert.Equal(t, []DefinitionRef{{Kind: "TraitDefinition", Name: "old"}}, got)

	_, err = deprecatedDefinitionsShippedBy(ctx, urClient(failListOf("TraitDefinition")), "addon-x")
	require.ErrorIs(t, err, errURBoom)
	assert.Contains(t, err.Error(), "list TraitDefinitions")
}

// The crate definitions in the addon's status: a crate definition that is
// not deprecated is left out, and each read that fails fails the status.
func TestDeprecatedDefinitionsOfCrateReads(t *testing.T) {
	ctx := context.Background()
	member := crateMember("aws-s3-v1-bucket")
	got, err := DeprecatedDefinitionsOf(ctx, urClient(interceptor.Funcs{}, member, crateAddonApp("aws-s3", true)), "addon-storage")
	require.NoError(t, err)
	assert.Empty(t, got, "a crate definition still current is not listed")

	failApp := interceptor.Funcs{Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
		if _, ok := obj.(*v1beta1.Application); ok {
			return errURBoom
		}
		return c.Get(ctx, key, obj, opts...)
	}}
	_, err = DeprecatedDefinitionsOf(ctx, urClient(failApp), "addon-storage")
	require.ErrorIs(t, err, errURBoom, "reading the addon Application")

	_, err = DeprecatedDefinitionsOf(ctx, urClient(failCrateLists, crateAddonApp("aws-s3", true)), "addon-storage")
	require.ErrorIs(t, err, errURBoom, "listing the crate's definitions")

	member.Annotations = map[string]string{oam.AnnotationDefinitionDeprecatedBy: "addon:storage@2.0.0"}
	_, err = DeprecatedDefinitionsOf(ctx, urClient(interceptor.Funcs{List: urFailApplicationList}, member, crateAddonApp("aws-s3", true)), "addon-storage")
	require.ErrorIs(t, err, errURBoom, "listing the Applications using it")
}

func TestInstalledSchemasFailsWhenTheSchemasCannotBeListed(t *testing.T) {
	failCMs := interceptor.Funcs{List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
		if u, ok := list.(*unstructured.UnstructuredList); ok && u.GetKind() == "ConfigMapList" {
			return errURBoom
		}
		return c.List(ctx, list, opts...)
	}}
	_, err := InstalledSchemas(context.Background(), urClient(failCMs), "addon-x", []*unstructured.Unstructured{renderedDef("TraitDefinition", "t")})
	require.ErrorIs(t, err, errURBoom)
	assert.Contains(t, err.Error(), "list UI schemas")
}

// A type that cannot be resolved for a failed read fails the read of the
// definitions' users, so an upgrade never prunes a definition in use. A
// crate type not installed counts its user under the name it derives.
func TestDefinitionUsersFailsWhenATypeCannotBeResolved(t *testing.T) {
	ctx := context.Background()
	failDefinitionGet := interceptor.Funcs{Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
		if _, ok := obj.(*v1beta1.Application); !ok {
			return errURBoom
		}
		return c.Get(ctx, key, obj, opts...)
	}}
	_, err := definitionUsers(ctx, urClient(failDefinitionGet, appUsing("shop", "kit/v1/box")))
	require.ErrorIs(t, err, errURBoom)
	assert.Contains(t, err.Error(), `"kit/v1/box"`)

	users, err := definitionUsers(ctx, urClient(interceptor.Funcs{}, appUsing("shop", "kit/v1/box")))
	require.NoError(t, err)
	assert.Equal(t, map[string][]types.NamespacedName{"ComponentDefinition/kit-v1-box": shopUser()}, users)
}

// An Application writing a replaced type uses the replacing definition; only
// one pinned to a revision of the replaced definition uses it, which is what
// keeps it installed.
func TestDefinitionUsersCountsOnlyPinsAsUsersOfAReplacedDefinition(t *testing.T) {
	labels, replaces, err := naming.ReplacesStamp([]string{"box"})
	require.NoError(t, err)
	old := &v1beta1.ComponentDefinition{ObjectMeta: metav1.ObjectMeta{Name: "box", Namespace: velatypes.DefaultKubeVelaNS}}
	next := &v1beta1.ComponentDefinition{ObjectMeta: metav1.ObjectMeta{Name: "box-v2", Namespace: velatypes.DefaultKubeVelaNS,
		Labels: labels, Annotations: map[string]string{naming.AnnoReplacesKey: replaces}}}
	pinned := appUsing("cart", "box@v1")
	users, err := definitionUsers(context.Background(), urClient(interceptor.Funcs{}, old, next, appUsing("shop", "box"), pinned))
	require.NoError(t, err)
	assert.Equal(t, shopUser(), users["ComponentDefinition/box-v2"])
	assert.Equal(t, []types.NamespacedName{{Namespace: pinned.Namespace, Name: "cart"}}, users["ComponentDefinition/box"])
}
