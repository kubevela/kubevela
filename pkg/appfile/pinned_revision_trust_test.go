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

package appfile

import (
	"context"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/legacy"
	"github.com/oam-dev/kubevela/pkg/oam"
)

func pinnedApp() *v1beta1.Application {
	return &v1beta1.Application{
		ObjectMeta: metav1.ObjectMeta{Name: "shop", Namespace: "team-a", UID: "app-uid",
			Annotations: map[string]string{oam.AnnotationPublishVersion: "v7"}},
		Status: common.AppStatus{LatestRevision: &common.Revision{Name: "shop-v3"}},
	}
}

// revisionFor is a revision as the controller writes it: controlled by the Application's UID and
// labelled with its name.
func revisionFor(app *v1beta1.Application) *v1beta1.ApplicationRevision {
	return &v1beta1.ApplicationRevision{ObjectMeta: metav1.ObjectMeta{
		Name: "shop-v3", Namespace: "team-a",
		Annotations:     map[string]string{oam.AnnotationPublishVersion: "v7"},
		Labels:          map[string]string{oam.LabelAppName: app.Name},
		OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(app, v1beta1.SchemeGroupVersion.WithKind(v1beta1.ApplicationKind))},
	}}
}

// A pinned Application renders from its latest revision only when the controller created that
// revision for it. The revision is selected by a status field the Application's users can write,
// so a hand-made revision would otherwise render content that never passed admission. Under
// --legacy-pinned-revision-owner=off, the default, anything else fails rather than falling back
// to the live spec, which would quietly move a pinned Application on; audit renders from it and
// reports the use; on renders from it silently.
func TestPinnedApplicationTrustsOnlyItsOwnRevision(t *testing.T) {
	require.Equal(t, legacy.Off, LegacyPinnedRevisionOwner, "off by default")
	prev := LegacyPinnedRevisionOwner
	t.Cleanup(func() { LegacyPinnedRevisionOwner = prev })
	app := pinnedApp()
	other := pinnedApp()
	other.UID = "other-uid"
	mutate := map[string]func(*v1beta1.ApplicationRevision){
		"no owner":                      func(r *v1beta1.ApplicationRevision) { r.OwnerReferences = nil },
		"owned by another UID":          func(r *v1beta1.ApplicationRevision) { r.OwnerReferences = revisionFor(other).OwnerReferences },
		"owner is not controller":       func(r *v1beta1.ApplicationRevision) { r.OwnerReferences[0].Controller = nil },
		"no app name label":             func(r *v1beta1.ApplicationRevision) { delete(r.Labels, oam.LabelAppName) },
		"another app's name label":      func(r *v1beta1.ApplicationRevision) { r.Labels[oam.LabelAppName] = "checkout" },
		"controller kind in lower case": func(r *v1beta1.ApplicationRevision) { r.OwnerReferences[0].Kind = "application" },
		"controller of another kind":    func(r *v1beta1.ApplicationRevision) { r.OwnerReferences[0].Kind = "Foo" },
		"controller of another group":   func(r *v1beta1.ApplicationRevision) { r.OwnerReferences[0].APIVersion = "example.com/v1beta1" },
	}
	scheme := runtime.NewScheme()
	require.NoError(t, v1beta1.AddToScheme(scheme))

	t.Run("controller-made revision", func(t *testing.T) {
		p := &Parser{client: fake.NewClientBuilder().WithScheme(scheme).WithObjects(revisionFor(app)).Build()}
		isLatest, rev, err := p.isLatestPublishVersion(context.Background(), app)
		require.NoError(t, err)
		require.True(t, isLatest)
		require.Equal(t, "shop-v3", rev.Name)
	})
	for name, m := range mutate {
		t.Run(name, func(t *testing.T) {
			rev := revisionFor(app)
			m(rev)
			p := &Parser{client: fake.NewClientBuilder().WithScheme(scheme).WithObjects(rev).Build()}
			LegacyPinnedRevisionOwner = legacy.Off
			isLatest, _, err := p.isLatestPublishVersion(context.Background(), app)
			require.False(t, isLatest)
			require.ErrorContains(t, err, "was not created by the controller for Application team-a/shop")
			require.ErrorContains(t, err, "--legacy-pinned-revision-owner")

			for _, mode := range []legacy.Mode{legacy.Audit, legacy.On} {
				LegacyPinnedRevisionOwner = mode
				before := testutil.ToFloat64(legacy.Uses.WithLabelValues(FlagPinnedRevisionOwner))
				isLatest, got, err := p.isLatestPublishVersion(context.Background(), app)
				require.NoError(t, err, "%s renders from it", mode)
				require.True(t, isLatest)
				require.Equal(t, rev.Name, got.Name)
				reported := testutil.ToFloat64(legacy.Uses.WithLabelValues(FlagPinnedRevisionOwner)) > before
				require.Equal(t, mode == legacy.Audit, reported, "only audit reports the use")
			}
		})
	}
	t.Run("a different publishVersion is not the pinned revision", func(t *testing.T) {
		rev := revisionFor(app)
		rev.Annotations[oam.AnnotationPublishVersion] = "v6"
		rev.OwnerReferences = nil
		p := &Parser{client: fake.NewClientBuilder().WithScheme(scheme).WithObjects(rev).Build()}
		isLatest, _, err := p.isLatestPublishVersion(context.Background(), app)
		require.NoError(t, err, "not the pin, so its origin does not matter: the live spec renders")
		require.False(t, isLatest)
	})
}

// The definitions a revision embeds are compiled from the revision, not from the cluster, so
// they get the nesting limit admission applies to definitions; an over-deep template is refused
// with an error instead of overflowing the controller's stack.
func TestRevisionDefinitionsAreDepthChecked(t *testing.T) {
	deep := "output: " + strings.Repeat("{a: ", 1200) + "1" + strings.Repeat("}", 1200)
	apprev := &v1beta1.ApplicationRevision{ObjectMeta: metav1.ObjectMeta{Name: "shop-v3", Namespace: "team-a"}}
	apprev.Spec.ComponentDefinitions = map[string]*v1beta1.ComponentDefinition{"web": {
		ObjectMeta: metav1.ObjectMeta{Name: "web"},
		Spec:       v1beta1.ComponentDefinitionSpec{Schematic: &common.Schematic{CUE: &common.CUE{Template: deep}}},
	}}
	apprev.Spec.TraitDefinitions = map[string]*v1beta1.TraitDefinition{"scaler": {
		ObjectMeta: metav1.ObjectMeta{Name: "scaler"},
		Spec: v1beta1.TraitDefinitionSpec{Schematic: &common.Schematic{CUE: &common.CUE{Template: "patch: {}"}},
			Status: &common.Status{CustomStatus: deep}},
	}}
	_, err := LoadTemplateFromRevision("web", types.TypeComponentDefinition, apprev, nil)
	require.ErrorContains(t, err, "nested deeper than")
	_, err = LoadTemplateFromRevision("scaler", types.TypeTrait, apprev, nil)
	require.ErrorContains(t, err, "nested deeper than")

	// every kind a revision embeds, not only components and traits
	cueOf := func(tmpl string) *common.Schematic { return &common.Schematic{CUE: &common.CUE{Template: tmpl}} }
	apprev.Spec.PolicyDefinitions = map[string]v1beta1.PolicyDefinition{"topo": {
		ObjectMeta: metav1.ObjectMeta{Name: "topo"}, Spec: v1beta1.PolicyDefinitionSpec{Schematic: cueOf(deep)}}}
	apprev.Spec.WorkflowStepDefinitions = map[string]*v1beta1.WorkflowStepDefinition{"step": {
		ObjectMeta: metav1.ObjectMeta{Name: "step"}, Spec: v1beta1.WorkflowStepDefinitionSpec{Schematic: cueOf(deep)}}}
	apprev.Spec.SourceDefinitions = map[string]*v1beta1.SourceDefinition{"src": {
		ObjectMeta: metav1.ObjectMeta{Name: "src"}, Spec: v1beta1.SourceDefinitionSpec{Schematic: cueOf(deep)}}}
	for name, capType := range map[string]types.CapType{"topo": types.TypePolicy, "step": types.TypeWorkflowStep, "src": types.TypeSource} {
		_, err = LoadTemplateFromRevision(name, capType, apprev, nil)
		require.ErrorContains(t, err, "nested deeper than", string(capType))
	}
}

// A revision's ancestors are compiled from the revision too, so a definition reached through
// spec.extends gets the same nesting limit as the one the component or trait names.
func TestRevisionAncestorsAreDepthChecked(t *testing.T) {
	withInheritance(t)
	deep := strings.Repeat("{a: ", 1200) + "1" + strings.Repeat("}", 1200)
	cueOf := func(tmpl string) *common.Schematic { return &common.Schematic{CUE: &common.CUE{Template: tmpl}} }
	apprev := &v1beta1.ApplicationRevision{ObjectMeta: metav1.ObjectMeta{Name: "shop-v3", Namespace: "team-a"}}
	apprev.Spec.ComponentDefinitions = map[string]*v1beta1.ComponentDefinition{
		"web": {ObjectMeta: metav1.ObjectMeta{Name: "web"}, Spec: v1beta1.ComponentDefinitionSpec{
			Extends: "base", Schematic: cueOf("output: {}")}},
		"base": {ObjectMeta: metav1.ObjectMeta{Name: "base"}, Spec: v1beta1.ComponentDefinitionSpec{
			Schematic: cueOf("output: {}"), Status: &common.Status{HealthPolicy: "isHealth: " + deep}}},
	}
	apprev.Spec.TraitDefinitions = map[string]*v1beta1.TraitDefinition{
		"scaler": {ObjectMeta: metav1.ObjectMeta{Name: "scaler"}, Spec: v1beta1.TraitDefinitionSpec{
			Extends: "base-scaler", Schematic: cueOf("patch: {}")}},
		"base-scaler": {ObjectMeta: metav1.ObjectMeta{Name: "base-scaler"}, Spec: v1beta1.TraitDefinitionSpec{
			Schematic: cueOf("patch: {}"), Status: &common.Status{CustomStatus: "message: " + deep}}},
	}
	_, err := LoadTemplateFromRevision("web", types.TypeComponentDefinition, apprev, nil)
	require.ErrorContains(t, err, "nested deeper than")
	_, err = LoadTemplateFromRevision("scaler", types.TypeTrait, apprev, nil)
	require.ErrorContains(t, err, "nested deeper than")
}
