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
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/oam"
	httpoption "github.com/oam-dev/kubevela/pkg/utils/common"
)

func ownedBy(app string) []metav1.OwnerReference {
	return []metav1.OwnerReference{{APIVersion: "core.oam.dev/v1beta1", Kind: "Application", Name: app, UID: "u"}}
}

func renderedDef(kind, name string) *unstructured.Unstructured {
	u := defObj(kind, name)
	u.SetAPIVersion("core.oam.dev/v1beta1")
	u.SetNamespace("vela-system")
	return u
}

// An upgrade that leaves out a definition the addon installed prunes it
// when nothing uses it, and keeps it, deprecated, while Applications do.
func TestPlanAndApplyUpgrade(t *testing.T) {
	meta := func(name string) metav1.ObjectMeta {
		return metav1.ObjectMeta{Name: name, Namespace: "vela-system", OwnerReferences: ownedBy("addon-x")}
	}
	cli := fake.NewClientBuilder().WithScheme(httpoption.Scheme).WithObjects(
		&v1beta1.ComponentDefinition{ObjectMeta: meta("issuer")},
		&v1beta1.TraitDefinition{ObjectMeta: meta("metrics")},
		&v1beta1.ComponentDefinition{ObjectMeta: meta("kept")},
		&v1beta1.TraitDefinition{ObjectMeta: metav1.ObjectMeta{Name: "someone-elses", Namespace: "vela-system"}},
		&v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "shop", Namespace: "team-a"}, Spec: v1beta1.ApplicationSpec{
			Components: []common.ApplicationComponent{{Name: "c", Type: "issuer"}, {Name: "d", Type: "kept"}}}},
		&v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "tea", Namespace: "team-b"}, Spec: v1beta1.ApplicationSpec{
			Components: []common.ApplicationComponent{{Name: "c", Type: "issuer@v1"}}}},
	).Build()
	rendered := []*unstructured.Unstructured{
		renderedDef("ComponentDefinition", "issuer"), renderedDef("TraitDefinition", "metrics"),
		renderedDef("ComponentDefinition", "kept"), renderedDef("ComponentDefinition", "fresh"),
		renderedDef("TraitDefinition", "someone-elses"),
	}
	plan := &Plan{Addon: "x", Version: "2.0.0", Definitions: map[string]bool{"issuer": false, "metrics": false, "someone-elses": false}}

	up, err := PlanUpgrade(context.Background(), cli, "addon-x", plan, rendered)
	require.NoError(t, err)
	assert.Equal(t, []DefinitionRef{{Kind: "ComponentDefinition", Name: "fresh"}}, up.Install)
	assert.Equal(t, []DefinitionRef{{Kind: "ComponentDefinition", Name: "kept"}}, up.Kept)
	assert.Equal(t, []DefinitionRef{{Kind: "TraitDefinition", Name: "metrics"}}, up.Prune)
	assert.Equal(t, []DeprecatedDefinition{{
		DefinitionRef: DefinitionRef{Kind: "ComponentDefinition", Name: "issuer"},
		UsedBy:        []types.NamespacedName{{Namespace: "team-a", Name: "shop"}, {Namespace: "team-b", Name: "tea"}},
	}}, up.Deprecate, "a pinned use is a use")
	assert.Empty(t, up.Restore)

	require.NoError(t, applyUpgrade(context.Background(), cli, "addon:x@2.0.0", up))
	err = cli.Get(context.Background(), client.ObjectKey{Namespace: "vela-system", Name: "metrics"}, &v1beta1.TraitDefinition{})
	assert.True(t, apierrors.IsNotFound(err), "pruned")
	issuer := &v1beta1.ComponentDefinition{}
	require.NoError(t, cli.Get(context.Background(), client.ObjectKey{Namespace: "vela-system", Name: "issuer"}, issuer))
	assert.Equal(t, "true", issuer.Labels[oam.LabelDefinitionDeprecated])
	assert.Equal(t, "addon:x@2.0.0", issuer.Annotations[oam.AnnotationDefinitionDeprecatedBy])
	require.NoError(t, cli.Get(context.Background(), client.ObjectKey{Namespace: "vela-system", Name: "someone-elses"}, &v1beta1.TraitDefinition{}),
		"a definition the addon never installed is left alone")

	// still left out and still used: it stays, marked by the version that
	// first deprecated it
	up, err = PlanUpgrade(context.Background(), cli, "addon-x", plan, rendered)
	require.NoError(t, err)
	require.NoError(t, applyUpgrade(context.Background(), cli, "addon:x@2.0.1", up))
	require.NoError(t, cli.Get(context.Background(), client.ObjectKey{Namespace: "vela-system", Name: "issuer"}, issuer))
	assert.Equal(t, "addon:x@2.0.0", issuer.Annotations[oam.AnnotationDefinitionDeprecatedBy], "the version that first deprecated it")

	// still left out, now unused: the next upgrade prunes it
	saved := []client.Object{}
	for _, key := range []client.ObjectKey{{Namespace: "team-a", Name: "shop"}, {Namespace: "team-b", Name: "tea"}} {
		app := &v1beta1.Application{}
		require.NoError(t, cli.Get(context.Background(), key, app))
		require.NoError(t, cli.Delete(context.Background(), app))
		app.ResourceVersion = ""
		saved = append(saved, app)
	}
	up, err = PlanUpgrade(context.Background(), cli, "addon-x", plan, rendered)
	require.NoError(t, err)
	assert.Equal(t, []DefinitionRef{{Kind: "ComponentDefinition", Name: "issuer"}}, up.Prune)
	assert.Empty(t, up.Deprecate)
	for _, app := range saved {
		require.NoError(t, cli.Create(context.Background(), app))
	}

	// selected again: the marks go
	plan.Definitions["issuer"] = true
	up, err = PlanUpgrade(context.Background(), cli, "addon-x", plan, rendered)
	require.NoError(t, err)
	assert.Equal(t, []DefinitionRef{{Kind: "ComponentDefinition", Name: "issuer"}}, up.Restore)
	require.NoError(t, applyUpgrade(context.Background(), cli, "addon:x@2.0.1", up))
	require.NoError(t, cli.Get(context.Background(), client.ObjectKey{Namespace: "vela-system", Name: "issuer"}, issuer))
	assert.Empty(t, issuer.Labels[oam.LabelDefinitionDeprecated])
	assert.Empty(t, issuer.Annotations[oam.AnnotationDefinitionDeprecatedBy])
}

func TestDeprecatedDefinitionsOf(t *testing.T) {
	cli := fake.NewClientBuilder().WithScheme(httpoption.Scheme).WithObjects(
		&v1beta1.ComponentDefinition{ObjectMeta: metav1.ObjectMeta{Name: "xbucket-v1", Namespace: "vela-system", OwnerReferences: ownedBy("addon-crossplane"),
			Annotations: map[string]string{oam.AnnotationDefinitionDeprecatedBy: "addon:crossplane@2.0.0"}}},
		&v1beta1.ComponentDefinition{ObjectMeta: metav1.ObjectMeta{Name: "xbucket-v2", Namespace: "vela-system", OwnerReferences: ownedBy("addon-crossplane")}},
		&v1beta1.TraitDefinition{ObjectMeta: metav1.ObjectMeta{Name: "other", Namespace: "vela-system", OwnerReferences: ownedBy("addon-other"),
			Annotations: map[string]string{oam.AnnotationDefinitionDeprecatedBy: "addon:other@1.0.0"}}},
		&v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "shop", Namespace: "team-a"}, Spec: v1beta1.ApplicationSpec{
			Components: []common.ApplicationComponent{{Name: "c", Type: "xbucket-v1"}}}},
	).Build()
	got, err := DeprecatedDefinitionsOf(context.Background(), cli, "addon-crossplane")
	require.NoError(t, err)
	assert.Equal(t, []DeprecatedDefinition{{
		DefinitionRef: DefinitionRef{Kind: "ComponentDefinition", Name: "xbucket-v1"},
		By:            "addon:crossplane@2.0.0",
		UsedBy:        []types.NamespacedName{{Namespace: "team-a", Name: "shop"}},
	}}, got)
}
