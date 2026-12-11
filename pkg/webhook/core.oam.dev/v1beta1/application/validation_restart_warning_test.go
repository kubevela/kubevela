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
	"encoding/json"
	"testing"

	"github.com/kubevela/pkg/controller/sharding"
	"github.com/stretchr/testify/require"
	admissionv1 "k8s.io/api/admission/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	featuregatetesting "k8s.io/component-base/featuregate/testing"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/features"
	"github.com/oam-dev/kubevela/pkg/oam"
)

// A malformed app.oam.dev/restart-workflow value is admitted and the warning reaches the admission
// response, on create and on an update that changes it; an interval below 10s is admitted with a
// warning on create and refused on an update that changes it, and exactly 10s is admitted without
// a warning.
func TestHandleRestartWorkflowAnnotationWarning(t *testing.T) {
	featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultMutableFeatureGate, features.ValidateDefinitionPermissions, false)
	oldSharding := sharding.EnableSharding
	sharding.EnableSharding = true
	t.Cleanup(func() { sharding.EnableSharding = oldSharding })
	scheme := runtime.NewScheme()
	require.NoError(t, v1beta1.AddToScheme(scheme))
	handler := &ValidatingHandler{
		Client:  fake.NewClientBuilder().WithScheme(scheme).Build(),
		Decoder: admission.NewDecoder(scheme),
	}
	app := func(value string) []byte {
		raw, err := json.Marshal(&v1beta1.Application{
			TypeMeta: metav1.TypeMeta{APIVersion: v1beta1.SchemeGroupVersion.String(), Kind: v1beta1.ApplicationKind},
			ObjectMeta: metav1.ObjectMeta{Name: "shop", Namespace: "default",
				Annotations: map[string]string{oam.AnnotationWorkflowRestart: value}},
			Spec: v1beta1.ApplicationSpec{Components: []common.ApplicationComponent{{Name: "web", Type: "webservice"}}},
		})
		require.NoError(t, err)
		return raw
	}
	create := func(value string) admission.Response {
		return handler.Handle(context.Background(), admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{
			Operation: admissionv1.Create, Object: runtime.RawExtension{Raw: app(value)},
		}})
	}
	update := func(oldValue, value string) admission.Response {
		return handler.Handle(context.Background(), admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{
			Operation: admissionv1.Update, Object: runtime.RawExtension{Raw: app(value)}, OldObject: runtime.RawExtension{Raw: app(oldValue)},
		}})
	}

	resp := create("True")
	require.True(t, resp.Allowed, "%v", resp.Result)
	require.Len(t, resp.Warnings, 1)
	require.Contains(t, resp.Warnings[0], oam.AnnotationWorkflowRestart)

	resp = update("1h", "soon")
	require.True(t, resp.Allowed, "%v", resp.Result)
	require.Len(t, resp.Warnings, 1)

	resp = update("soon", "soon")
	require.True(t, resp.Allowed, "%v", resp.Result)
	require.Empty(t, resp.Warnings, "a malformed value carried forward warns nothing")

	// A create cannot tell a new value from a restored or replaced one (a backup restore, a
	// GitOps replace of an Application stored with 1s), so it is admitted as an unchanged stored
	// value is on update, with a warning that the controller raises it to the minimum.
	for _, short := range []string{"9.999s", "1s", "-5s"} {
		resp = create(short)
		require.True(t, resp.Allowed, "%s: %v", short, resp.Result)
		require.Len(t, resp.Warnings, 1, short)
		require.Contains(t, resp.Warnings[0], oam.AnnotationWorkflowRestart)
		require.Contains(t, resp.Warnings[0], "raises it to 10s")
	}

	resp = update("1h", "9.999s")
	require.False(t, resp.Allowed)
	require.Contains(t, resp.Result.Message, "at least 10s")

	resp = create("10s")
	require.True(t, resp.Allowed, "%v", resp.Result)
	require.Empty(t, resp.Warnings)
}
