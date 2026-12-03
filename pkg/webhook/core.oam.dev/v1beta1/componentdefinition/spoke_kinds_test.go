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
	"testing"

	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/oam/util"
)

func inferenceServiceDefinition(workloadType string) *v1beta1.ComponentDefinition {
	return &v1beta1.ComponentDefinition{
		ObjectMeta: metav1.ObjectMeta{Name: "kserve-v1alpha1-inference", Namespace: "vela-system"},
		Spec: v1beta1.ComponentDefinitionSpec{Workload: common.WorkloadTypeDescriptor{
			Type:       workloadType,
			Definition: common.WorkloadGVK{APIVersion: "serving.kserve.io/v1beta1", Kind: "InferenceService"},
		}},
	}
}

// Definitions live on the hub while the kinds they render may be served by
// spokes only, so a kind the hub does not serve is not a reason to refuse.
func TestAWorkloadKindTheHubDoesNotServeIsAdmitted(t *testing.T) {
	mapper := meta.NewDefaultRESTMapper(nil)
	require.NoError(t, ValidateWorkload(mapper, inferenceServiceDefinition("inferenceservices.serving.kserve.io")))
}

// Where the hub serves the kind, the type must still name it.
func TestAServedWorkloadKindMustMatchItsType(t *testing.T) {
	gv := schema.GroupVersion{Group: "serving.kserve.io", Version: "v1beta1"}
	mapper := meta.NewDefaultRESTMapper([]schema.GroupVersion{gv})
	mapper.Add(gv.WithKind("InferenceService"), meta.RESTScopeNamespace)

	require.NoError(t, ValidateWorkload(mapper, inferenceServiceDefinition("inferenceservices.serving.kserve.io")))
	require.Error(t, ValidateWorkload(mapper, inferenceServiceDefinition("other.serving.kserve.io")))
}

func spokeOnlyMutatingHandler(t *testing.T) (*MutatingHandler, client.Client) {
	t.Helper()
	sc := runtime.NewScheme()
	require.NoError(t, v1beta1.AddToScheme(sc))
	cli := fake.NewClientBuilder().WithScheme(sc).WithRESTMapper(meta.NewDefaultRESTMapper(nil)).Build()
	return &MutatingHandler{Client: cli, AutoGenWorkloadDef: true}, cli
}

func TestMutateKeepsATypeForAKindTheHubDoesNotServe(t *testing.T) {
	h, cli := spokeOnlyMutatingHandler(t)
	cd := inferenceServiceDefinition("inferenceservices.serving.kserve.io")
	require.NoError(t, h.Mutate(cd))
	require.Equal(t, "inferenceservices.serving.kserve.io", cd.Spec.Workload.Type)

	wd := &v1beta1.WorkloadDefinition{}
	require.NoError(t, cli.Get(context.Background(), client.ObjectKey{Name: "inferenceservices.serving.kserve.io", Namespace: "vela-system"}, wd))
	require.Equal(t, common.DefinitionReference{Name: "inferenceservices.serving.kserve.io", Version: "v1beta1"}, wd.Spec.Reference)
}

func TestMutateNamesTheTypeOfAKindTheHubDoesNotServe(t *testing.T) {
	h, _ := spokeOnlyMutatingHandler(t)
	cd := inferenceServiceDefinition("")
	require.NoError(t, h.Mutate(cd))
	require.Equal(t, "inferenceservices.serving.kserve.io", cd.Spec.Workload.Type)
}

func TestWorkloadReferenceGuessesOnlyForAnUnservedKind(t *testing.T) {
	_, err := workloadReference(meta.NewDefaultRESTMapper(nil), common.WorkloadGVK{APIVersion: "a/b/c", Kind: "X"}, "")
	require.Error(t, err, "an invalid apiVersion is still refused")
	_, err = workloadReference(meta.NewDefaultRESTMapper(nil), common.WorkloadGVK{Kind: "XBucket"}, "")
	require.Error(t, err, "an empty apiVersion is refused, not guessed into the core group")

	ref, err := util.ConvertWorkloadGVK2Definition(meta.NewDefaultRESTMapper(nil), common.WorkloadGVK{APIVersion: "serving.kserve.io/v1beta1", Kind: "InferenceService"})
	require.Error(t, err)
	require.True(t, meta.IsNoMatchError(err), "the hub reports an unserved kind as no match: %v", err)
	require.Empty(t, ref.Name)
}
