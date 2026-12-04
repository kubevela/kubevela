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
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/features"
	"github.com/oam-dev/kubevela/pkg/oam"
)

// Removing the addon marker takes away the exemption from the output-resource check, so that
// update runs it; an ordinary relabel of the same definition does not.
func TestRemovingTheAddonMarkerChecksTheOutputResources(t *testing.T) {
	featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultFeatureGate, features.ValidateResourcesExist, true)
	def := &v1beta1.ComponentDefinition{
		TypeMeta: metav1.TypeMeta{Kind: "ComponentDefinition", APIVersion: "core.oam.dev/v1beta1"},
		// The addons.oam.dev/name annotation marks an addon's definition (IsAddonDefinition).
		ObjectMeta: metav1.ObjectMeta{Name: "addon-def", Namespace: "vela-system",
			Labels: map[string]string{"keep": "1"}, Annotations: map[string]string{oam.LabelAddonName: "my-addon"}},
		Spec: v1beta1.ComponentDefinitionSpec{
			Workload: common.WorkloadTypeDescriptor{Definition: common.WorkloadGVK{APIVersion: "apps/v1", Kind: "Deployment"}},
			Schematic: &common.Schematic{CUE: &common.CUE{
				Template: "output: {apiVersion: \"apps/v1\", kind: \"Deployment\"}\n" +
					"outputs: extra: {apiVersion: \"custom.io/v1alpha1\", kind: \"NonExistentResource\"}\nparameter: {}\n"}}},
	}
	sc := runtime.NewScheme()
	require.NoError(t, clientgoscheme.AddToScheme(sc))
	require.NoError(t, v1beta1.SchemeBuilder.AddToScheme(sc))
	h := &ValidatingHandler{Decoder: admission.NewDecoder(sc), Client: fake.NewClientBuilder().WithScheme(sc).Build()}
	update := func(updated *v1beta1.ComponentDefinition) admission.Response {
		oldRaw, err := json.Marshal(def)
		require.NoError(t, err)
		raw, err := json.Marshal(updated)
		require.NoError(t, err)
		return h.Handle(context.Background(), admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{
			UID: "test-uid", Operation: admissionv1.Update, Resource: metav1.GroupVersionResource(componentDefGVR),
			Object: runtime.RawExtension{Raw: raw}, OldObject: runtime.RawExtension{Raw: oldRaw},
		}})
	}
	relabel := def.DeepCopy()
	relabel.Labels["keep"] = "2"
	resp := update(relabel)
	require.True(t, resp.Allowed, "%v", resp.Result)

	unmarked := def.DeepCopy()
	delete(unmarked.Annotations, oam.LabelAddonName)
	resp = update(unmarked)
	require.False(t, resp.Allowed)
	require.Contains(t, resp.Result.Message, "resource type not found on cluster")
}
