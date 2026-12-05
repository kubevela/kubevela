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
	"os"
	"testing"

	"github.com/kubevela/pkg/cue/cuex"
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

const budgetBaseTemplate = `
output: {
	apiVersion: "apps/v1"
	kind:       "Deployment"
	metadata: name: context.name
	spec: replicas: parameter.replicas
}
parameter: replicas: *1 | int
`

func budgetHandle(t *testing.T, name, template string) admission.Response {
	t.Helper()
	// The handler's in-process validation uses the default CUE compiler; this
	// one lists no external packages from a cluster.
	prev := cuex.DefaultCompiler.Get()
	t.Cleanup(func() { cuex.DefaultCompiler.Set(prev) })
	cuex.DefaultCompiler.Set(cuex.NewCompilerWithDefaultInternalPackages())
	sc := runtime.NewScheme()
	require.NoError(t, v1beta1.SchemeBuilder.AddToScheme(sc))
	h := &ValidatingHandler{Decoder: admission.NewDecoder(sc), Client: fake.NewClientBuilder().WithScheme(sc).Build()}
	def := &v1beta1.ComponentDefinition{
		TypeMeta:   metav1.TypeMeta{Kind: "ComponentDefinition", APIVersion: "core.oam.dev/v1beta1"},
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "vela-system"},
		Spec: v1beta1.ComponentDefinitionSpec{
			Workload:  common.WorkloadTypeDescriptor{Definition: common.WorkloadGVK{APIVersion: "apps/v1", Kind: "Deployment"}},
			Schematic: &common.Schematic{CUE: &common.CUE{Template: template}},
		},
	}
	raw, err := json.Marshal(def)
	require.NoError(t, err)
	return h.Handle(context.Background(), admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{
		UID:       "test-uid",
		Operation: admissionv1.Create,
		Resource:  metav1.GroupVersionResource(componentDefGVR),
		Object:    runtime.RawExtension{Raw: raw},
	}})
}

func TestHandleDeniesTemplatesOverTheEvaluationBudget(t *testing.T) {
	guardtest.Run(t, func(t *testing.T, template string) {
		resp := budgetHandle(t, "expensive", template)
		require.False(t, resp.Allowed)
		require.Contains(t, resp.Result.Message, guardtest.Denial)
	})
	t.Run("normal template is admitted", func(t *testing.T) {
		guardtest.Enable(t)
		resp := budgetHandle(t, "web", budgetBaseTemplate)
		require.True(t, resp.Allowed, "%v", resp.Result)
	})
}

// keep.sh and GitOps tools re-apply the built-in definitions with new labels
// or annotations all the time; a spec they leave as it is was judged when it
// was admitted, so its template is evaluated again neither in the child nor
// in-process, even when it is one stored before the guard existed.
func TestMetadataOnlyUpdateSkipsTheGuard(t *testing.T) {
	sc := runtime.NewScheme()
	require.NoError(t, v1beta1.SchemeBuilder.AddToScheme(sc))
	h := &ValidatingHandler{Decoder: admission.NewDecoder(sc), Client: fake.NewClientBuilder().WithScheme(sc).Build()}
	guardtest.CheckMetadataOnlyUpdate(t, h.Handle, metav1.GroupVersionResource(componentDefGVR),
		"output: {apiVersion: \"apps/v1\", kind: \"Deployment\", spec: replicas: parameter.replicas}\nparameter: replicas: *1 | int\n",
		func(template string) runtime.Object {
			return &v1beta1.ComponentDefinition{
				TypeMeta:   metav1.TypeMeta{Kind: "ComponentDefinition", APIVersion: "core.oam.dev/v1beta1"},
				ObjectMeta: metav1.ObjectMeta{Name: "builtin", Namespace: "vela-system"},
				Spec: v1beta1.ComponentDefinitionSpec{
					Workload:  common.WorkloadTypeDescriptor{Definition: common.WorkloadGVK{APIVersion: "apps/v1", Kind: "Deployment"}},
					Schematic: &common.Schematic{CUE: &common.CUE{Template: template}},
				},
			}
		})
}
