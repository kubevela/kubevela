/*
Copyright 2022 The KubeVela Authors.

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

package common

import (
	"context"
	"fmt"
	"testing"
	"time"

	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/envtest"

	apicommon "github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	appv1beta1 "github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/utils/common"

	"github.com/stretchr/testify/assert"
	v1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/rest"
	"k8s.io/metrics/pkg/apis/metrics/v1beta1"
)

func TestToPercentageStr(t *testing.T) {
	var v1, v2 int64
	v1, v2 = 10, 100
	assert.Equal(t, ToPercentageStr(v1, v2), "10%")
	v1, v2 = 10, 0
	assert.Equal(t, ToPercentageStr(v1, v2), "N/A")
}

func TestGetPodResourceSpecAndUsage(t *testing.T) {
	testEnv := &envtest.Environment{
		ControlPlaneStartTimeout: time.Minute * 3,
		ControlPlaneStopTimeout:  time.Minute,
		UseExistingCluster:       ptr.To(false),
	}
	cfg, err := testEnv.Start()
	assert.NoError(t, err)

	k8sClient, err := client.New(cfg, client.Options{Scheme: common.Scheme})
	assert.NoError(t, err)

	quantityLimitsCPU, _ := resource.ParseQuantity("10m")
	quantityLimitsMemory, _ := resource.ParseQuantity("10Mi")
	quantityRequestsCPU, _ := resource.ParseQuantity("100m")
	quantityRequestsMemory, _ := resource.ParseQuantity("50Mi")
	quantityUsageCPU, _ := resource.ParseQuantity("8m")
	quantityUsageMemory, _ := resource.ParseQuantity("20Mi")

	pod := &v1.Pod{
		Spec: v1.PodSpec{
			Containers: []v1.Container{
				{
					Resources: v1.ResourceRequirements{
						Requests: map[v1.ResourceName]resource.Quantity{"memory": quantityRequestsMemory, "cpu": quantityRequestsCPU},
						Limits:   map[v1.ResourceName]resource.Quantity{"memory": quantityLimitsMemory, "cpu": quantityLimitsCPU},
					},
				},
			},
		},
	}
	podMetric := &v1beta1.PodMetrics{
		Containers: []v1beta1.ContainerMetrics{
			{
				Name: "",
				Usage: map[v1.ResourceName]resource.Quantity{
					"memory": quantityUsageMemory, "cpu": quantityUsageCPU,
				},
			},
		},
	}

	spec, usage := GetPodResourceSpecAndUsage(context.Background(), k8sClient, pod, podMetric)
	assert.Equal(t, usage.CPU, int64(8))
	assert.Equal(t, usage.Mem, int64(20971520))
	assert.Equal(t, spec.Lcpu, int64(10))
	assert.Equal(t, spec.Lmem, int64(10485760))
	assert.Equal(t, spec.Rcpu, int64(100))
	assert.Equal(t, spec.Rmem, int64(52428800))
}

func componentFixture(t *testing.T) (*appv1beta1.Application, []client.Object, *runtime.Scheme) {
	s := runtime.NewScheme()
	_ = v1.AddToScheme(s)
	_ = appv1beta1.AddToScheme(s)

	app := &appv1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "test-app", Namespace: "default"}}
	pod := &v1.Pod{
		TypeMeta:   metav1.TypeMeta{Kind: "Pod", APIVersion: "v1"},
		ObjectMeta: metav1.ObjectMeta{Name: "web-pod-x", Namespace: "default"},
		Spec:       v1.PodSpec{NodeName: "node-1", Containers: []v1.Container{{Name: "main"}}},
	}
	podU, err := runtime.DefaultUnstructuredConverter.ToUnstructured(pod)
	assert.NoError(t, err)
	svc := &v1.Service{
		TypeMeta:   metav1.TypeMeta{Kind: "Service", APIVersion: "v1"},
		ObjectMeta: metav1.ObjectMeta{Name: "web-svc", Namespace: "default"},
	}
	svcU, err := runtime.DefaultUnstructuredConverter.ToUnstructured(svc)
	assert.NoError(t, err)

	managed := func(kind, name string) appv1beta1.ManagedResource {
		return appv1beta1.ManagedResource{
			ClusterObjectReference: apicommon.ClusterObjectReference{
				ObjectReference: v1.ObjectReference{Kind: kind, APIVersion: "v1", Name: name, Namespace: "default"},
			},
			OAMObjectReference: apicommon.OAMObjectReference{Component: "web"},
		}
	}
	rt := &appv1beta1.ResourceTracker{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-app-v1",
			Namespace: "default",
			Labels:    map[string]string{"app.oam.dev/name": "test-app", "app.oam.dev/namespace": "default"},
		},
		Spec: appv1beta1.ResourceTrackerSpec{
			Type:             appv1beta1.ResourceTrackerTypeRoot,
			ManagedResources: []appv1beta1.ManagedResource{managed("Pod", "web-pod-x"), managed("Service", "web-svc")},
		},
	}
	return app, []client.Object{app, rt, &unstructured.Unstructured{Object: podU}, &unstructured.Unstructured{Object: svcU}}, s
}

// GetApplicationMetrics must look pods up by component name (not by the name
// of each managed resource), and count each component's pods once even when
// the component owns several resources.
func TestGetApplicationMetrics_CountsPodsPerComponent(t *testing.T) {
	app, objs, s := componentFixture(t)
	c := fake.NewClientBuilder().WithScheme(s).WithObjects(objs...).Build()

	m, err := GetApplicationMetrics(context.Background(), c, &rest.Config{Host: "http://127.0.0.1:1"}, app)
	assert.NoError(t, err)
	assert.Equal(t, 2, m.ResourceNum.Subresource)
	assert.Equal(t, 1, m.ResourceNum.Pod, "a directly managed pod is counted once")
	assert.Len(t, GetPodOfManagedResource(context.Background(), c, app, "web"), 1)
}

// Applications deployed by older KubeVela versions list their resources
// from status, where the local cluster is "". That must still mean the
// local cluster, not "any cluster", when looking up the component's pods.
func TestGetApplicationMetrics_LegacyLocalClusterStaysLocal(t *testing.T) {
	app, objs, s := componentFixture(t)
	app.Annotations = map[string]string{oam.AnnotationKubeVelaVersion: "v1.0.0"}
	app.Status.AppliedResources = []apicommon.ClusterObjectReference{{
		ObjectReference: v1.ObjectReference{Kind: "Service", APIVersion: "v1", Name: "web-svc", Namespace: "default"},
	}}
	// the same component also has a pod in a managed cluster
	rt := objs[1].(*appv1beta1.ResourceTracker)
	rt.Spec.ManagedResources = append(rt.Spec.ManagedResources, appv1beta1.ManagedResource{
		ClusterObjectReference: apicommon.ClusterObjectReference{
			Cluster:         "remote",
			ObjectReference: v1.ObjectReference{Kind: "Pod", APIVersion: "v1", Name: "web-pod-remote", Namespace: "default"},
		},
		OAMObjectReference: apicommon.OAMObjectReference{Component: "web"},
	})
	svc := objs[3].(*unstructured.Unstructured)
	svc.SetLabels(map[string]string{oam.LabelAppComponent: "web"})
	remote := &v1.Pod{
		TypeMeta:   metav1.TypeMeta{Kind: "Pod", APIVersion: "v1"},
		ObjectMeta: metav1.ObjectMeta{Name: "web-pod-remote", Namespace: "default"},
		Spec:       v1.PodSpec{NodeName: "node-2", Containers: []v1.Container{{Name: "main"}}},
	}
	c := fake.NewClientBuilder().WithScheme(s).WithObjects(append(objs, remote)...).WithStatusSubresource(app).Build()
	assert.NoError(t, c.Status().Update(context.Background(), app))

	m, err := GetApplicationMetrics(context.Background(), c, &rest.Config{Host: "http://127.0.0.1:1"}, app)
	assert.NoError(t, err)
	assert.Equal(t, 1, m.ResourceNum.Subresource)
	assert.Equal(t, 1, m.ResourceNum.Cluster)
	assert.Equal(t, 1, m.ResourceNum.Pod, "only the local cluster's pod belongs to the local service")
}

// GetApplicationMetrics runs under the topology view's fetch context (a
// timeout, cancelled when the view stops) and must pass it on.
func TestGetApplicationMetrics_HonoursContext(t *testing.T) {
	app, objs, s := componentFixture(t)
	c := interceptor.NewClient(fake.NewClientBuilder().WithScheme(s).WithObjects(objs...).Build(), interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			return c.Get(ctx, key, obj, opts...)
		},
		List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			return c.List(ctx, list, opts...)
		},
	})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := GetApplicationMetrics(ctx, c, &rest.Config{Host: "http://127.0.0.1:1"}, app)
	assert.ErrorIs(t, err, context.Canceled)
	assert.Empty(t, GetPodOfManagedResource(ctx, c, app, "web"))
}

type ctxMarker struct{}

// Every read GetApplicationMetrics makes (application, trackers, pods,
// PVCs), not just the first, must use the caller's context.
func TestGetApplicationMetrics_PassesContextToEveryRead(t *testing.T) {
	app, objs, s := componentFixture(t)
	var dropped []string
	check := func(ctx context.Context, what string) {
		if ctx.Value(ctxMarker{}) == nil {
			dropped = append(dropped, what)
		}
	}
	c := interceptor.NewClient(fake.NewClientBuilder().WithScheme(s).WithObjects(objs...).Build(), interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			check(ctx, fmt.Sprintf("get %T %s", obj, key))
			return c.Get(ctx, key, obj, opts...)
		},
		List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			check(ctx, fmt.Sprintf("list %T", list))
			return c.List(ctx, list, opts...)
		},
	})
	ctx := context.WithValue(context.Background(), ctxMarker{}, true)
	m, err := GetApplicationMetrics(ctx, c, &rest.Config{Host: "http://127.0.0.1:1"}, app)
	assert.NoError(t, err)
	assert.Equal(t, 1, m.ResourceNum.Pod, "the fixture's pod lookups ran")
	assert.Empty(t, dropped, "reads made without the caller's context")
}
