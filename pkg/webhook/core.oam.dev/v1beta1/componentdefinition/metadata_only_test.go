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

package componentdefinition

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
	admissionv1 "k8s.io/api/admission/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	featuregatetesting "k8s.io/component-base/featuregate/testing"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/features"
	"github.com/oam-dev/kubevela/pkg/oam"
)

func updateHandler(t *testing.T, objs ...client.Object) *ValidatingHandler {
	t.Helper()
	sc := runtime.NewScheme()
	require.NoError(t, clientgoscheme.AddToScheme(sc))
	require.NoError(t, v1beta1.SchemeBuilder.AddToScheme(sc))
	return &ValidatingHandler{Decoder: admission.NewDecoder(sc), Client: fake.NewClientBuilder().WithScheme(sc).WithObjects(objs...).Build()}
}

func updateRequest(t *testing.T, old, updated *v1beta1.ComponentDefinition) admission.Request {
	t.Helper()
	oldRaw, err := json.Marshal(old)
	require.NoError(t, err)
	raw, err := json.Marshal(updated)
	require.NoError(t, err)
	return admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{
		UID: "test-uid", Operation: admissionv1.Update, Resource: metav1.GroupVersionResource(componentDefGVR),
		Object: runtime.RawExtension{Raw: raw}, OldObject: runtime.RawExtension{Raw: oldRaw},
	}}
}

// A stored child declaring a workload its root does not render: refused by the inherited checks
// (which compile the root), so a request those checks run on is denied.
func mismatchedChild(t *testing.T) (*v1beta1.ComponentDefinition, *v1beta1.ComponentDefinition) {
	t.Helper()
	featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultFeatureGate, features.EnableDefinitionInheritance, true)
	root := &v1beta1.ComponentDefinition{
		TypeMeta:   metav1.TypeMeta{Kind: "ComponentDefinition", APIVersion: "core.oam.dev/v1beta1"},
		ObjectMeta: metav1.ObjectMeta{Name: "root", Namespace: "vela-system"},
		Spec: v1beta1.ComponentDefinitionSpec{
			Schematic: &common.Schematic{CUE: &common.CUE{Template: "output: {apiVersion: \"apps/v1\", kind: \"Deployment\"}\nparameter: {}\n"}},
		},
	}
	child := &v1beta1.ComponentDefinition{
		TypeMeta:   metav1.TypeMeta{Kind: "ComponentDefinition", APIVersion: "core.oam.dev/v1beta1"},
		ObjectMeta: metav1.ObjectMeta{Name: "child", Namespace: "vela-system", Labels: map[string]string{"keep": "1"}},
		Spec: v1beta1.ComponentDefinitionSpec{
			Workload:  common.WorkloadTypeDescriptor{Definition: common.WorkloadGVK{APIVersion: "apps/v1", Kind: "StatefulSet"}},
			Extends:   "root",
			Schematic: &common.Schematic{CUE: &common.CUE{Template: "$super: properties: {}\nparameter: {}\n"}},
		},
	}
	return root, child
}

// A relabel resolves the ancestors' names only: the root's template is not compiled (the check
// that would compile it refuses this child), so the update is admitted.
func TestMetadataOnlyUpdateCompilesNoAncestor(t *testing.T) {
	root, child := mismatchedChild(t)
	h := updateHandler(t, root)
	updated := child.DeepCopy()
	updated.Labels["keep"] = "2"
	resp := h.Handle(context.Background(), updateRequest(t, child, updated))
	require.True(t, resp.Allowed, "%v", resp.Result)

	// A missing parent is still refused.
	h = updateHandler(t)
	resp = h.Handle(context.Background(), updateRequest(t, child, updated))
	require.False(t, resp.Allowed)
	require.Contains(t, resp.Result.Message, "root")
}

// app.oam.dev/autoUpdate picks the parent revision the chain resolves to, so changing it is
// validated as a spec change.
func TestAutoUpdateChangeIsValidatedAsASpecChange(t *testing.T) {
	root, child := mismatchedChild(t)
	h := updateHandler(t, root)
	updated := child.DeepCopy()
	updated.Annotations = map[string]string{oam.AnnotationAutoUpdate: "true"}
	resp := h.Handle(context.Background(), updateRequest(t, child, updated))
	require.False(t, resp.Allowed, "the inherited checks did not run")
	require.Contains(t, resp.Result.Message, "StatefulSet")
}

// Removing the addon marker takes away the exemption from the output-resource check, so that
// update runs it; an ordinary relabel of the same definition does not.
func TestRemovingTheAddonMarkerChecksTheOutputResources(t *testing.T) {
	featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultFeatureGate, features.ValidateResourcesExist, true)
	def := &v1beta1.ComponentDefinition{
		TypeMeta: metav1.TypeMeta{Kind: "ComponentDefinition", APIVersion: "core.oam.dev/v1beta1"},
		ObjectMeta: metav1.ObjectMeta{Name: "addon-def", Namespace: "vela-system",
			Labels: map[string]string{oam.LabelAddonPending: "my-addon", "keep": "1"}},
		Spec: v1beta1.ComponentDefinitionSpec{
			Workload: common.WorkloadTypeDescriptor{Definition: common.WorkloadGVK{APIVersion: "apps/v1", Kind: "Deployment"}},
			Schematic: &common.Schematic{CUE: &common.CUE{Template: "output: {apiVersion: \"apps/v1\", kind: \"Deployment\"}\n" +
				"outputs: extra: {apiVersion: \"custom.io/v1alpha1\", kind: \"NonExistentResource\"}\nparameter: {}\n"}},
		},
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
	require.Contains(t, resp.Result.Message, "resource type not found on cluster")
}
