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

package apply

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/oam-dev/kubevela/pkg/oam"
)

func testDeploymentObj(replicas int32, image string, lastApplied string) *appsv1.Deployment {
	r := replicas
	d := &appsv1.Deployment{
		TypeMeta: metav1.TypeMeta{APIVersion: "apps/v1", Kind: "Deployment"},
		ObjectMeta: metav1.ObjectMeta{
			Name:      "demo-app",
			Namespace: "default",
		},
		Spec: appsv1.DeploymentSpec{
			Replicas: &r,
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{{Name: "app", Image: image}},
				},
			},
		},
	}
	if lastApplied != "" {
		d.Annotations = map[string]string{
			oam.AnnotationLastAppliedConfig: lastApplied,
		}
	}
	return d
}

func TestThreeWayMergePatch_IgnorePathsPreventsReplicasOverwrite(t *testing.T) {
	orig := testDeploymentObj(35, "app:v1", "")
	origBytes, err := json.Marshal(orig)
	require.NoError(t, err)

	// Live Deployment was concurrently scaled down to 10 (e.g. by CronHPA)
	current := testDeploymentObj(10, "app:v1", string(origBytes))
	// Desired manifest still holds stale replicas=35 read before the scale-down
	desiredSameImage := testDeploymentObj(35, "app:v1", "")

	// 1. Without IgnorePaths, three-way merge generates {"spec":{"replicas":35}}
	patchWithoutIgnore, err := threeWayMergePatch(current, desiredSameImage.DeepCopy(), &applyAction{updateAnnotation: false})
	require.NoError(t, err)
	rawWithout, err := patchWithoutIgnore.Data(nil)
	require.NoError(t, err)
	require.Contains(t, string(rawWithout), `"replicas":35`)

	// 2. With IgnorePaths(["spec.replicas"]), pure StateKeep race produces an empty patch "{}"
	patchWithIgnore, err := threeWayMergePatch(current, desiredSameImage.DeepCopy(), &applyAction{
		updateAnnotation: false,
		ignorePaths:      []string{"spec.replicas"},
	})
	require.NoError(t, err)
	require.True(t, isEmptyPatch(patchWithIgnore))

	// 3. During rollout (image app:v1 -> app:v2) racing with scale-down, image update proceeds without replicas in patch
	desiredNewImage := testDeploymentObj(35, "app:v2", "")
	patchRollout, err := threeWayMergePatch(current, desiredNewImage, &applyAction{
		updateAnnotation: false,
		ignorePaths:      []string{"spec.replicas"},
	})
	require.NoError(t, err)
	require.False(t, isEmptyPatch(patchRollout))
	rawRollout, err := patchRollout.Data(nil)
	require.NoError(t, err)
	require.Contains(t, string(rawRollout), `"app:v2"`)
	require.NotContains(t, string(rawRollout), `"replicas"`)
}

func TestAPIApplicator_IgnorePathsPreservesInitialCreateAndConcurrentScale(t *testing.T) {
	ctx := context.Background()
	c := fake.NewClientBuilder().WithScheme(k8sScheme).Build()
	applicator := NewAPIApplicator(c)

	toUnstructured := func(d *appsv1.Deployment) *unstructured.Unstructured {
		m, err := runtime.DefaultUnstructuredConverter.ToUnstructured(d)
		require.NoError(t, err)
		u := &unstructured.Unstructured{Object: m}
		u.SetAPIVersion("apps/v1")
		u.SetKind("Deployment")
		return u
	}

	// 1. Initial creation still applies spec.replicas = 5
	initial := toUnstructured(testDeploymentObj(5, "app:v1", ""))
	require.NoError(t, applicator.Apply(ctx, initial, IgnorePaths([]string{"spec.replicas"})))

	live := &appsv1.Deployment{}
	require.NoError(t, c.Get(ctx, client.ObjectKey{Namespace: "default", Name: "demo-app"}, live))
	require.NotNil(t, live.Spec.Replicas)
	require.EqualValues(t, 5, *live.Spec.Replicas)

	// 2. External controller scales live Deployment to 10 right before Apply runs with stale 35 and new image v2
	scaled := int32(10)
	live.Spec.Replicas = &scaled
	require.NoError(t, c.Update(ctx, live))

	staleDesired := toUnstructured(testDeploymentObj(35, "app:v2", ""))
	require.NoError(t, applicator.Apply(ctx, staleDesired, NotUpdateRenderHashEqual(), IgnorePaths([]string{"spec.replicas"})))

	require.NoError(t, c.Get(ctx, client.ObjectKey{Namespace: "default", Name: "demo-app"}, live))
	require.EqualValues(t, 10, *live.Spec.Replicas)
	require.Equal(t, "app:v2", live.Spec.Template.Spec.Containers[0].Image)

	// 3. Re-applying unchanged desired state keeps render-hash idempotent and skips unnecessary updates
	rvBefore := live.ResourceVersion
	hashBefore := live.Labels[LabelRenderHash]
	unchangedDesired := toUnstructured(testDeploymentObj(10, "app:v2", ""))
	require.NoError(t, applicator.Apply(ctx, unchangedDesired, IgnorePaths([]string{"spec.replicas"}), NotUpdateRenderHashEqual()))

	require.NoError(t, c.Get(ctx, client.ObjectKey{Namespace: "default", Name: "demo-app"}, live))
	require.Equal(t, rvBefore, live.ResourceVersion)
	require.Equal(t, hashBefore, live.Labels[LabelRenderHash])

	// 4. Typed client.Object and missing path in existing object are also synchronized safely
	typedExisting := testDeploymentObj(10, "app:v2", "")
	typedExisting.Spec.Replicas = nil
	typedDesired := testDeploymentObj(35, "app:v3", "")
	require.NoError(t, syncIgnoredPathsFromExisting(typedExisting, typedDesired, []string{"spec.replicas"}))
	require.Nil(t, typedDesired.Spec.Replicas)

	// 5. Wildcard, empty, and indexed paths are skipped by stripIgnoredPathsFromPatch without error
	rawPatch := []byte(`{"spec":{"replicas":35,"template":{"spec":{"containers":[{"name":"app","image":"app:v2"}]}}}}`)
	unchanged, err := stripIgnoredPathsFromPatch(rawPatch, []string{"", "*", "spec.template.spec.containers[0].resources", "spec.missing"})
	require.NoError(t, err)
	require.Equal(t, string(rawPatch), string(unchanged))

	emptyRes, err := stripIgnoredPathsFromPatch([]byte("{}"), []string{"spec.replicas"})
	require.NoError(t, err)
	require.Equal(t, "{}", string(emptyRes))
}
