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
	"reflect"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/crate/naming"
	"github.com/oam-dev/kubevela/pkg/oam"
)

// kitMeta is the metadata the crate render service stamps on the kit crate's
// v1 definition name.
func kitMeta(name string) metav1.ObjectMeta {
	return metav1.ObjectMeta{
		Name:        naming.DefinitionName("kit", "v1", name),
		Namespace:   oam.SystemDefinitionNamespace,
		Labels:      naming.IdentityLabels("kit", "v1", name),
		Annotations: map[string]string{naming.AnnoFullNameKey: naming.FullName("kit", "v1", name)},
	}
}

func kitSchematic(template string) *common.Schematic {
	return &common.Schematic{CUE: &common.CUE{Template: template}}
}

func kitHandler(t *testing.T, objs ...client.Object) *ValidatingHandler {
	t.Helper()
	scheme := runtime.NewScheme()
	require.NoError(t, v1beta1.AddToScheme(scheme))
	return &ValidatingHandler{Client: fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).Build()}
}

// A read of a post-dispatch output is refused when the trait is named in Form 3.
func TestReadOfAForm3PostDispatchOutputIsRefused(t *testing.T) {
	late := &v1beta1.TraitDefinition{ObjectMeta: kitMeta("late"), Spec: v1beta1.TraitDefinitionSpec{
		Crate: "kit", APIVersion: "v1", Stage: v1beta1.PostDispatch,
		Schematic: kitSchematic(`outputs: svc: {apiVersion: "v1", kind: "Service"}`),
	}}
	app := &v1beta1.Application{
		ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: "default"},
		Spec: v1beta1.ApplicationSpec{Components: []common.ApplicationComponent{
			{Name: "db", Type: "webservice", Properties: rawJSON(`{"image":"postgres"}`),
				Traits: []common.ApplicationTrait{{Type: "kit/v1/late"}}},
			{Name: "api", Type: "webservice", Properties: rawJSON(`{"image":"$(component.db.outputs.svc.spec.clusterIP)"}`)},
		}},
	}
	errs := kitHandler(t, late).validatePostDispatchReads(context.Background(), app)
	require.Len(t, errs, 1)
	assert.Contains(t, errs[0].Error(), `post-dispatch trait "kit/v1/late"`)
}

// A policy named in Form 3 is classified by its definition's scope.
func TestAForm3PolicyIsClassifiedByItsScope(t *testing.T) {
	tagger := &v1beta1.PolicyDefinition{ObjectMeta: kitMeta("tagger"), Spec: v1beta1.PolicyDefinitionSpec{
		Crate: "kit", APIVersion: "v1", Scope: v1beta1.ApplicationScope, Schematic: kitSchematic(`parameter: {}`),
	}}
	app := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: "default"}}
	assert.True(t, kitHandler(t, tagger).policyIsAppScoped(context.Background(), app, "kit/v1/tagger"))
}

// The template an expression's target is typed against is found for every
// kind named in Form 3.
func TestDefinitionTemplateOfAForm3Reference(t *testing.T) {
	const template = "parameter: {n: int}\n"
	h := kitHandler(t,
		&v1beta1.ComponentDefinition{ObjectMeta: kitMeta("box"), Spec: v1beta1.ComponentDefinitionSpec{Crate: "kit", APIVersion: "v1", Schematic: kitSchematic(template)}},
		&v1beta1.TraitDefinition{ObjectMeta: kitMeta("tag"), Spec: v1beta1.TraitDefinitionSpec{Crate: "kit", APIVersion: "v1", Schematic: kitSchematic(template)}},
		&v1beta1.WorkflowStepDefinition{ObjectMeta: kitMeta("note"), Spec: v1beta1.WorkflowStepDefinitionSpec{Crate: "kit", APIVersion: "v1", Schematic: kitSchematic(template)}},
		&v1beta1.PolicyDefinition{ObjectMeta: kitMeta("quota"), Spec: v1beta1.PolicyDefinitionSpec{Crate: "kit", APIVersion: "v1", Schematic: kitSchematic(template)}},
	)
	for kind, ref := range map[string]string{"component": "kit/v1/box", "trait": "kit/v1/tag", "workflowstep": "kit/v1/note", "policy": "kit/v1/quota"} {
		t.Run(kind, func(t *testing.T) {
			got, ok := h.getDefinitionTemplate(context.Background(), "default", kind, ref, nil)
			require.True(t, ok)
			assert.Equal(t, template, got)
		})
	}
}

// Each definition kind resolves a crate reference as its own kind.
func TestEveryDefinitionKindHasItsCapType(t *testing.T) {
	for _, tc := range []struct {
		def  client.Object
		want types.CapType
	}{
		{&v1beta1.ComponentDefinition{}, types.TypeComponentDefinition},
		{&v1beta1.TraitDefinition{}, types.TypeTrait},
		{&v1beta1.PolicyDefinition{}, types.TypePolicy},
		{&v1beta1.WorkflowStepDefinition{}, types.TypeWorkflowStep},
		{&v1beta1.SourceDefinition{}, types.TypeSource},
	} {
		assert.Equal(t, tc.want, capTypeOf(tc.def))
		assert.Equal(t, tc.want, capTypeFromDefinitionType(reflect.TypeOf(tc.def).Elem()))
	}
}
