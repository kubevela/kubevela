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

package workflowstepdefinition

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"testing"

	"github.com/stretchr/testify/require"
	admissionv1 "k8s.io/api/admission/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/utils/subproc"
	"github.com/oam-dev/kubevela/pkg/webhook/utils/guardtest"
)

// TestMain lets the admission budget guard re-exec this test binary as its
// evaluation child.
func TestMain(m *testing.M) {
	subproc.MaybeRunChild()
	os.Exit(m.Run())
}

func budgetHandle(t *testing.T, template string) admission.Response {
	t.Helper()
	sc := runtime.NewScheme()
	require.NoError(t, v1beta1.SchemeBuilder.AddToScheme(sc))
	h := &ValidatingHandler{Decoder: admission.NewDecoder(sc), Client: fake.NewClientBuilder().WithScheme(sc).Build()}
	def := &v1beta1.WorkflowStepDefinition{
		TypeMeta:   metav1.TypeMeta{Kind: "WorkflowStepDefinition", APIVersion: "core.oam.dev/v1beta1"},
		ObjectMeta: metav1.ObjectMeta{Name: "budget", Namespace: "vela-system"},
		Spec: v1beta1.WorkflowStepDefinitionSpec{
			Schematic: &common.Schematic{CUE: &common.CUE{Template: template}},
		},
	}
	raw, err := json.Marshal(def)
	require.NoError(t, err)
	return h.Handle(context.Background(), admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{
		UID:       "test-uid",
		Operation: admissionv1.Create,
		Resource:  metav1.GroupVersionResource(workflowStepDefGVR),
		Object:    runtime.RawExtension{Raw: raw},
	}})
}

func TestHandleDeniesTemplatesOverTheEvaluationBudget(t *testing.T) {
	guardtest.Run(t, func(t *testing.T, template string) {
		resp := budgetHandle(t, template)
		require.False(t, resp.Allowed)
		require.Contains(t, resp.Result.Message, guardtest.Denial)
	})
	t.Run("normal template is admitted", func(t *testing.T) {
		guardtest.Enable(t)
		resp := budgetHandle(t, "parameter: message: *\"hi\" | string\n")
		require.True(t, resp.Allowed, "%v", resp.Result)
	})
}

// On an update that leaves the spec as it is, the handler only warns about the
// stored definition's problems; over the budget is one, and the in-process
// evaluation is skipped rather than run unbounded.
func TestHandleWarnsOnUnchangedSpecOverTheEvaluationBudget(t *testing.T) {
	guardtest.Enable(t)
	sc := runtime.NewScheme()
	require.NoError(t, v1beta1.SchemeBuilder.AddToScheme(sc))
	h := &ValidatingHandler{Decoder: admission.NewDecoder(sc), Client: fake.NewClientBuilder().WithScheme(sc).Build()}
	def := &v1beta1.WorkflowStepDefinition{
		TypeMeta:   metav1.TypeMeta{Kind: "WorkflowStepDefinition", APIVersion: "core.oam.dev/v1beta1"},
		ObjectMeta: metav1.ObjectMeta{Name: "budget", Namespace: "vela-system"},
		Spec: v1beta1.WorkflowStepDefinitionSpec{
			Schematic: &common.Schematic{CUE: &common.CUE{Template: guardtest.Cases[0].Template}},
		},
	}
	raw, err := json.Marshal(def)
	require.NoError(t, err)
	resp := h.Handle(context.Background(), admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{
		UID:       "test-uid",
		Operation: admissionv1.Update,
		Resource:  metav1.GroupVersionResource(workflowStepDefGVR),
		Object:    runtime.RawExtension{Raw: raw},
		OldObject: runtime.RawExtension{Raw: raw},
	}})
	require.True(t, resp.Allowed, "%v", resp.Result)
	require.NotEmpty(t, resp.Warnings)
	require.Contains(t, resp.Warnings[0], guardtest.Denial)
}

// keep.sh and GitOps tools re-apply the built-in definitions with new labels
// or annotations all the time. The guard still runs for an unchanged spec
// here (an error only warns, so it is what bounds the evaluation), but a
// template that passed once spawns nothing again.
func TestRepeatedMetadataOnlyUpdatesSpawnOnce(t *testing.T) {
	guardtest.Enable(t)
	subproc.ForgetResultsForTest()
	sc := runtime.NewScheme()
	require.NoError(t, v1beta1.SchemeBuilder.AddToScheme(sc))
	h := &ValidatingHandler{Decoder: admission.NewDecoder(sc), Client: fake.NewClientBuilder().WithScheme(sc).Build()}
	def := &v1beta1.WorkflowStepDefinition{
		TypeMeta:   metav1.TypeMeta{Kind: "WorkflowStepDefinition", APIVersion: "core.oam.dev/v1beta1"},
		ObjectMeta: metav1.ObjectMeta{Name: "builtin", Namespace: "vela-system"},
		Spec: v1beta1.WorkflowStepDefinitionSpec{
			Schematic: &common.Schematic{CUE: &common.CUE{Template: "parameter: name: *\"x\" | string\n"}},
		},
	}
	before := subproc.Spawns()
	for i := 0; i < 3; i++ {
		old := def.DeepCopy()
		def.Labels = map[string]string{"keep": fmt.Sprint(i)}
		oldRaw, err := json.Marshal(old)
		require.NoError(t, err)
		raw, err := json.Marshal(def)
		require.NoError(t, err)
		resp := h.Handle(context.Background(), admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{
			UID: "test-uid", Operation: admissionv1.Update, Resource: metav1.GroupVersionResource(workflowStepDefGVR),
			Object: runtime.RawExtension{Raw: raw}, OldObject: runtime.RawExtension{Raw: oldRaw},
		}})
		require.True(t, resp.Allowed, "%v", resp.Result)
	}
	require.Equal(t, before+1, subproc.Spawns())
}
