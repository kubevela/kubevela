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

	wfv1alpha1 "github.com/kubevela/pkg/apis/oam/v1alpha1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	velatypes "github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/crate/naming"
	httpoption "github.com/oam-dev/kubevela/pkg/utils/common"
)

// kitDefinition is definition name of line v1 of crate kit as the crate
// Application installs it.
func kitDefinition(kind, name string) *unstructured.Unstructured {
	u := &unstructured.Unstructured{Object: map[string]interface{}{"spec": map[string]interface{}{"crate": "kit", "apiVersion": "v1"}}}
	u.SetAPIVersion(v1beta1.SchemeGroupVersion.String())
	u.SetKind(kind)
	u.SetName(naming.DefinitionName("kit", "v1", name))
	u.SetNamespace(velatypes.DefaultKubeVelaNS)
	u.SetLabels(naming.IdentityLabels("kit", "v1", name))
	u.SetAnnotations(map[string]string{velatypes.AnnoDefinitionCrateFullName: naming.FullName("kit", "v1", name)})
	return u
}

// kitDefinitions are crate kit's definitions of each kind.
func kitDefinitions() []client.Object {
	return []client.Object{
		kitDefinition(v1beta1.ComponentDefinitionKind, "web"),
		kitDefinition(v1beta1.TraitDefinitionKind, "scaler"),
		kitDefinition(v1beta1.PolicyDefinitionKind, "guard"),
		kitDefinition(v1beta1.WorkflowStepDefinitionKind, "notify"),
		kitDefinition(v1beta1.SourceDefinitionKind, "git"),
	}
}

// Applications that reference an addon's crate definitions as they write
// them, Form 3 and pinned, keep the addon in use, whether the addon lists the
// definitions itself or its crate Application installs them.
func TestCheckAddonHasBeenUsedByCrateReferences(t *testing.T) {
	uses := map[string]v1beta1.ApplicationSpec{
		"component": {Components: []common.ApplicationComponent{{Name: "c", Type: "kit/v1/web"}}},
		"pinned":    {Components: []common.ApplicationComponent{{Name: "c", Type: "kit/v1/web@v2"}}},
		"trait": {Components: []common.ApplicationComponent{{Name: "c", Type: "plain",
			Traits: []common.ApplicationTrait{{Type: "kit/v1/scaler"}}}}},
		"policy": {Policies: []v1beta1.AppPolicy{{Name: "p", Type: "kit/v1/guard"}}},
		"step": {Workflow: &v1beta1.Workflow{Steps: []wfv1alpha1.WorkflowStep{
			{WorkflowStepBase: wfv1alpha1.WorkflowStepBase{Name: "s", Type: "kit/v1/notify"}}}}},
		"sub-step": {Workflow: &v1beta1.Workflow{Steps: []wfv1alpha1.WorkflowStep{
			{WorkflowStepBase: wfv1alpha1.WorkflowStepBase{Name: "g", Type: "step-group"},
				SubSteps: []wfv1alpha1.WorkflowStepBase{{Name: "s", Type: "kit/v1/notify"}}}}}},
		"source": {Sources: []v1beta1.ApplicationSource{{Name: "cfg", Type: "kit/v1/git"}}},
	}
	unrelated := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "unrelated", Namespace: "team-b"}, Spec: v1beta1.ApplicationSpec{
		Components: []common.ApplicationComponent{{Name: "c", Type: "kit/v2/web"}, {Name: "d", Type: "other/v1/web"}}}}

	listed := v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "addon-kit", Namespace: velatypes.DefaultKubeVelaNS,
		Annotations: map[string]string{
			compDefAnnotation:         "kit-v1-web",
			traitDefAnnotation:        "kit-v1-scaler",
			policyDefAnnotation:       "kit-v1-guard",
			workflowStepDefAnnotation: "kit-v1-notify",
			sourceDefAnnotation:       "kit-v1-git",
		}}}
	crateApp := func(imported bool) v1beta1.Application {
		props := `{"objects":[{"apiVersion":"core.oam.dev/v1beta1","kind":"Application","metadata":{"name":"kit","labels":{"` + velatypes.LabelDefinitionCrate + `":"kit"}}}]}`
		typ := "k8s-objects"
		if imported {
			props, typ = `{"crate":"kit"}`, "crate"
		}
		return v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "addon-kit", Namespace: velatypes.DefaultKubeVelaNS,
			Annotations: map[string]string{compDefAnnotation: "kit-own"}},
			Spec: v1beta1.ApplicationSpec{Components: []common.ApplicationComponent{{Name: "crate-kit", Type: typ,
				Properties: &runtime.RawExtension{Raw: []byte(props)}}}}}
	}
	setups := map[string]struct {
		addonApp v1beta1.Application
		objs     []client.Object
	}{
		"listed by the addon":          {addonApp: listed},
		"installed by an inline crate": {addonApp: crateApp(false), objs: kitDefinitions()},
		"installed by an import":       {addonApp: crateApp(true), objs: kitDefinitions()},
	}
	for setup, s := range setups {
		t.Run(setup+"/the addon's own Applications", func(t *testing.T) {
			own := s.addonApp.DeepCopy()
			own.Spec.Workflow = uses["step"].Workflow
			objs := append([]client.Object{own, unrelated}, s.objs...)
			if len(crateComponentsOf(own)) > 0 {
				objs = append(objs, &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "crate-kit", Namespace: velatypes.DefaultKubeVelaNS,
					Labels: map[string]string{velatypes.LabelDefinitionCrate: "kit"}}, Spec: uses["component"]})
			}
			cli := fake.NewClientBuilder().WithScheme(httpoption.Scheme).WithObjects(objs...).Build()
			used, err := checkAddonHasBeenUsed(context.Background(), cli, "kit", *own, nil)
			require.NoError(t, err)
			assert.Empty(t, used, "an addon's own Application and its crate Applications are not users of it")
		})
		for kind, spec := range uses {
			t.Run(setup+"/"+kind, func(t *testing.T) {
				user := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "user", Namespace: "team-a"}, Spec: spec}
				cli := fake.NewClientBuilder().WithScheme(httpoption.Scheme).WithObjects(append(s.objs, user, unrelated)...).Build()
				used, err := checkAddonHasBeenUsed(context.Background(), cli, "kit", s.addonApp, nil)
				require.NoError(t, err)
				require.Len(t, used, 1)
				assert.Equal(t, "user", used[0].Name)
			})
		}
	}
}
