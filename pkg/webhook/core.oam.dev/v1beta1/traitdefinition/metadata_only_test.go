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

package traitdefinition

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
	admissionv1 "k8s.io/api/admission/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	featuregatetesting "k8s.io/component-base/featuregate/testing"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/features"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/utils/subproc"
	"github.com/oam-dev/kubevela/pkg/webhook/utils/guardtest"
)

func updateHandler(t *testing.T, objs ...client.Object) *ValidatingHandler {
	t.Helper()
	sc := runtime.NewScheme()
	require.NoError(t, v1beta1.SchemeBuilder.AddToScheme(sc))
	return &ValidatingHandler{Decoder: admission.NewDecoder(sc), Client: fake.NewClientBuilder().WithScheme(sc).WithObjects(objs...).Build()}
}

func updateRequest(t *testing.T, old, updated *v1beta1.TraitDefinition) admission.Request {
	t.Helper()
	oldRaw, err := json.Marshal(old)
	require.NoError(t, err)
	raw, err := json.Marshal(updated)
	require.NoError(t, err)
	return admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{
		UID: "test-uid", Operation: admissionv1.Update, Resource: metav1.GroupVersionResource(traitDefGVR),
		Object: runtime.RawExtension{Raw: raw}, OldObject: runtime.RawExtension{Raw: oldRaw},
	}}
}

// app.oam.dev/autoUpdate picks the parent revision the chain resolves to, so changing it is
// validated as a spec change (the inherited template goes through the guard); a relabel is not.
func TestAutoUpdateChangeIsValidatedAsASpecChange(t *testing.T) {
	featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultFeatureGate, features.EnableDefinitionInheritance, true)
	guardtest.Enable(t)
	subproc.ForgetResultsForTest()
	base := &v1beta1.TraitDefinition{
		TypeMeta:   metav1.TypeMeta{Kind: "TraitDefinition", APIVersion: "core.oam.dev/v1beta1"},
		ObjectMeta: metav1.ObjectMeta{Name: "labels-base", Namespace: "vela-system"},
		Spec: v1beta1.TraitDefinitionSpec{Schematic: &common.Schematic{CUE: &common.CUE{
			Template: "patch: metadata: labels: app: parameter.app\nparameter: app: *\"web\" | string\n"}}},
	}
	child := &v1beta1.TraitDefinition{
		TypeMeta:   metav1.TypeMeta{Kind: "TraitDefinition", APIVersion: "core.oam.dev/v1beta1"},
		ObjectMeta: metav1.ObjectMeta{Name: "labels-child", Namespace: "vela-system", Labels: map[string]string{"keep": "1"}},
		Spec: v1beta1.TraitDefinitionSpec{Extends: "labels-base",
			Schematic: &common.Schematic{CUE: &common.CUE{Template: "$super: properties: {}\npatch: {}\nparameter: {}\n"}}},
	}
	h := updateHandler(t, base)

	relabel := child.DeepCopy()
	relabel.Labels["keep"] = "2"
	before := subproc.Spawns()
	resp := h.Handle(context.Background(), updateRequest(t, child, relabel))
	require.True(t, resp.Allowed, "%v", resp.Result)
	require.Equal(t, before, subproc.Spawns(), "a relabel evaluates nothing")

	flipped := child.DeepCopy()
	flipped.Annotations = map[string]string{oam.AnnotationAutoUpdate: "true"}
	before = subproc.Spawns()
	resp = h.Handle(context.Background(), updateRequest(t, child, flipped))
	require.True(t, resp.Allowed, "%v", resp.Result)
	require.Greater(t, subproc.Spawns(), before, "the inherited template was not validated")
}

// Removing the addon marker takes away the exemption from the output-resource check, so that
// update runs it; an ordinary relabel of the same definition does not.
func TestRemovingTheAddonMarkerChecksTheOutputResources(t *testing.T) {
	featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultFeatureGate, features.ValidateResourcesExist, true)
	def := &v1beta1.TraitDefinition{
		TypeMeta: metav1.TypeMeta{Kind: "TraitDefinition", APIVersion: "core.oam.dev/v1beta1"},
		ObjectMeta: metav1.ObjectMeta{Name: "addon-trait", Namespace: "vela-system",
			Labels: map[string]string{oam.LabelAddonPending: "my-addon", "keep": "1"}},
		Spec: v1beta1.TraitDefinitionSpec{Schematic: &common.Schematic{CUE: &common.CUE{
			Template: "outputs: extra: {apiVersion: \"custom.io/v1alpha1\", kind: \"NonExistentResource\"}\nparameter: {}\n"}}},
	}
	h := updateHandler(t)
	relabel := def.DeepCopy()
	relabel.Labels["keep"] = "2"
	resp := h.Handle(context.Background(), updateRequest(t, def, relabel))
	require.True(t, resp.Allowed, "%v", resp.Result)

	unmarked := def.DeepCopy()
	delete(unmarked.Labels, oam.LabelAddonPending)
	resp = h.Handle(context.Background(), updateRequest(t, def, unmarked))
	require.False(t, resp.Allowed)
	require.Contains(t, resp.Result.Message, "NonExistentResource")
}
