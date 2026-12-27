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

package resourcekeeper

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1alpha1"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/resourcetracker"
	"github.com/oam-dev/kubevela/pkg/utils/common"
)

// concurrentScaleInterceptClient simulates an external autoscaler (e.g. CronHPA) scaling
// a Deployment immediately after applyStrategies' Get and before APIApplicator.Apply's Get/Patch.
type concurrentScaleInterceptClient struct {
	client.Client
	targetKey      client.ObjectKey
	scaleTo        int32
	deploymentGets atomic.Int32
	triggerOnGet   int32
}

func (c *concurrentScaleInterceptClient) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if err := c.Client.Get(ctx, key, obj, opts...); err != nil {
		return err
	}
	if key == c.targetKey && obj.GetObjectKind().GroupVersionKind().Kind == "Deployment" {
		if c.deploymentGets.Add(1) == c.triggerOnGet {
			live := &appsv1.Deployment{}
			if err := c.Client.Get(ctx, key, live); err == nil {
				r := c.scaleTo
				live.Spec.Replicas = &r
				_ = c.Client.Update(ctx, live)
			}
		}
	}
	return nil
}

func TestStateKeepAndDispatch_ApplyOnceReplicasConcurrentScaleRace(t *testing.T) {
	ctx := context.Background()
	baseClient := fake.NewClientBuilder().WithScheme(common.Scheme).Build()
	targetKey := client.ObjectKey{Namespace: "default", Name: "demo-deploy"}

	ownerAt := func(gen int64) resourcetracker.Tracked {
		return resourcetracker.NewBase(resourcetracker.Owner{
			Kind:       "Application",
			Namespace:  "default",
			Name:       "demo-app",
			UID:        "demo-uid",
			Generation: gen,
		})
	}

	policy := Policies{
		ApplyOnce: &v1alpha1.ApplyOncePolicySpec{
			Enable: true,
			Rules: []v1alpha1.ApplyOncePolicyRule{{
				Selector: v1alpha1.ResourcePolicyRuleSelector{
					ResourceTypes: []string{"Deployment"},
				},
				Strategy: &v1alpha1.ApplyOnceStrategy{
					ApplyOnceAffectStrategy: "",
					Path:                    []string{"spec.replicas"},
				},
			}},
		},
	}

	makeDeployManifest := func(replicas int32, image string) *unstructured.Unstructured {
		r := replicas
		d := &appsv1.Deployment{
			TypeMeta: metav1.TypeMeta{APIVersion: "apps/v1", Kind: "Deployment"},
			ObjectMeta: metav1.ObjectMeta{
				Name:      targetKey.Name,
				Namespace: targetKey.Namespace,
				Labels: map[string]string{
					oam.LabelAppComponent:    "demo-comp",
					oam.LabelOAMResourceType: oam.ResourceTypeWorkload,
				},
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
		m, err := runtime.DefaultUnstructuredConverter.ToUnstructured(d)
		require.NoError(t, err)
		u := &unstructured.Unstructured{Object: m}
		u.SetAPIVersion("apps/v1")
		u.SetKind("Deployment")
		return u
	}

	// Step 1: Initial dispatch with replicas=5, then external controller scales up to 35
	rkInit, err := New(ctx, baseClient, ownerAt(1), policy, Options{})
	require.NoError(t, err)
	require.NoError(t, rkInit.Dispatch(ctx, []*unstructured.Unstructured{makeDeployManifest(5, "app:v1")}, nil))

	live := &appsv1.Deployment{}
	require.NoError(t, baseClient.Get(ctx, targetKey, live))
	require.EqualValues(t, 5, *live.Spec.Replicas)

	r35 := int32(35)
	live.Spec.Replicas = &r35
	require.NoError(t, baseClient.Update(ctx, live))
	// Run one calm StateKeep so last-applied records 35 (matching production pre-condition)
	rkCalm, err := New(ctx, baseClient, ownerAt(1), policy, Options{})
	require.NoError(t, err)
	require.NoError(t, rkCalm.StateKeep(ctx))

	// Step 2: Simulate CronHPA scaling 35 -> 10 right after applyStrategies' Get in StateKeep
	// Note: StateKeep calls cache.get first (Get #1), then applyStrategies calls Get #2, then Apply calls Get #3.
	raceClient := &concurrentScaleInterceptClient{
		Client:       baseClient,
		targetKey:    targetKey,
		scaleTo:      10,
		triggerOnGet: 2,
	}
	rkRace, err := New(ctx, raceClient, ownerAt(1), policy, Options{})
	require.NoError(t, err)
	require.NoError(t, rkRace.StateKeep(ctx))

	require.NoError(t, baseClient.Get(ctx, targetKey, live))
	require.EqualValues(t, 10, *live.Spec.Replicas, "StateKeep must not overwrite concurrent CronHPA scale-down back to 35")

	// Step 3: Simulate concurrent scale-down 10 -> 6 during Dispatch rollout (app:v1 -> app:v2)
	// Dispatch calls applyStrategies Get #1, then Apply calls Get #2.
	dispatchRaceClient := &concurrentScaleInterceptClient{
		Client:       baseClient,
		targetKey:    targetKey,
		scaleTo:      6,
		triggerOnGet: 1,
	}
	rkDispatchRace, err := New(ctx, dispatchRaceClient, ownerAt(2), policy, Options{})
	require.NoError(t, err)
	require.NoError(t, rkDispatchRace.Dispatch(ctx, []*unstructured.Unstructured{makeDeployManifest(5, "app:v2")}, nil))

	require.NoError(t, baseClient.Get(ctx, targetKey, live))
	require.EqualValues(t, 6, *live.Spec.Replicas, "Dispatch must not overwrite concurrent scale-down")
	require.Equal(t, "app:v2", live.Spec.Template.Spec.Containers[0].Image)
}
