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

package sourcedefinition

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
	admissionv1 "k8s.io/api/admission/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	oamcommon "github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/crate/naming"
)

func replacesDefinition(name string, labels, annotations map[string]string) *v1beta1.SourceDefinition {
	return &v1beta1.SourceDefinition{
		TypeMeta:   metav1.TypeMeta{Kind: "SourceDefinition", APIVersion: "core.oam.dev/v1beta1"},
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "vela-system", Labels: labels, Annotations: annotations},
		Spec:       v1beta1.SourceDefinitionSpec{Schematic: &oamcommon.Schematic{CUE: &oamcommon.CUE{Template: "$internal: {key: \"" + name + "\", keyInputs: []}\nschema: {host: string}\noutput: {host: \"example.com\"}\n"}}},
	}
}

// The handler refuses replaces labels and an annotation that disagree, and a
// claim on a name a definition of its kind has.
func TestHandleValidatesReplaces(t *testing.T) {
	sc := runtime.NewScheme()
	require.NoError(t, v1beta1.SchemeBuilder.AddToScheme(sc))
	labels, value, err := naming.ReplacesStamp([]string{"old"})
	require.NoError(t, err)
	annotations := map[string]string{naming.AnnoReplacesKey: value}
	handle := func(def *v1beta1.SourceDefinition, cluster ...client.Object) admission.Response {
		h := &ValidatingHandler{
			Decoder: admission.NewDecoder(sc),
			Client:  fake.NewClientBuilder().WithScheme(sc).WithObjects(cluster...).Build(),
		}
		raw, err := json.Marshal(def)
		require.NoError(t, err)
		return h.Handle(context.Background(), admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{
			UID:       "test-uid",
			Operation: admissionv1.Create,
			Resource:  metav1.GroupVersionResource{Group: sourceDefGVR.Group, Version: sourceDefGVR.Version, Resource: sourceDefGVR.Resource},
			Object:    runtime.RawExtension{Raw: raw},
		}})
	}

	resp := handle(replacesDefinition("next", labels, annotations))
	require.True(t, resp.Allowed, "%v", resp.Result)

	resp = handle(replacesDefinition("next", labels, nil))
	require.False(t, resp.Allowed)
	require.Contains(t, resp.Result.Message, "annotation definition.oam.dev/replaces is missing")

	resp = handle(replacesDefinition("next", labels, annotations), replacesDefinition("old", nil, nil))
	require.False(t, resp.Allowed)
	require.Contains(t, resp.Result.Message, `SourceDefinition next replaces "old", which SourceDefinition vela-system/old is`)
}
