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

package model

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	v1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clienttesting "k8s.io/client-go/testing"
	metricsv1beta1 "k8s.io/metrics/pkg/apis/metrics/v1beta1"
	metricsfake "k8s.io/metrics/pkg/client/clientset/versioned/fake"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	velacommon "github.com/oam-dev/kubevela/pkg/utils/common"
	clicommon "github.com/oam-dev/kubevela/references/common"
)

func corePod(name string) *v1.Pod {
	res := v1.ResourceRequirements{
		Requests: v1.ResourceList{v1.ResourceCPU: resource.MustParse("100m"), v1.ResourceMemory: resource.MustParse("100Mi")},
		Limits:   v1.ResourceList{v1.ResourceCPU: resource.MustParse("400m"), v1.ResourceMemory: resource.MustParse("400Mi")},
	}
	return &v1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: VelaSystemNS, Labels: map[string]string{"app.kubernetes.io/name": "vela-core"}},
		Spec:       v1.PodSpec{Containers: []v1.Container{{Name: "core", Resources: res}}},
	}
}

func corePodMetrics(name string) *metricsv1beta1.PodMetrics {
	return &metricsv1beta1.PodMetrics{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: VelaSystemNS, Labels: map[string]string{"app.kubernetes.io/name": "vela-core"}},
		Containers: []metricsv1beta1.ContainerMetrics{{Name: "core", Usage: v1.ResourceList{
			v1.ResourceCPU: resource.MustParse("100m"), v1.ResourceMemory: resource.MustParse("100Mi"),
		}}},
	}
}

// metricsFor returns a fake metrics client that lists the given pod
// metrics. The generated fake stores PodMetrics under "podmetricses" but
// the client lists "pods", so its tracker never returns them.
func metricsFor(items ...*metricsv1beta1.PodMetrics) *metricsfake.Clientset {
	m := metricsfake.NewSimpleClientset()
	m.PrependReactor("list", "pods", func(clienttesting.Action) (bool, runtime.Object, error) {
		list := &metricsv1beta1.PodMetricsList{}
		for _, item := range items {
			list.Items = append(list.Items, *item)
		}
		return true, list, nil
	})
	return m
}

// With more than one vela-core replica (HA installs) the board used to
// show N/A everywhere. Usage is now summed across the replicas.
func TestComponentRatios_SumsReplicas(t *testing.T) {
	c := fake.NewClientBuilder().WithScheme(velacommon.Scheme).WithObjects(corePod("core-a"), corePod("core-b")).Build()
	m := metricsFor(corePodMetrics("core-a"), corePodMetrics("core-b"))

	got := componentRatios(context.Background(), c, m, VelaCoreAppName)
	assert.Equal(t, ResourceRatios{CPURequest: "100%", CPULimit: "25%", MemRequest: "100%", MemLimit: "25%"}, got)
}

func TestComponentRatios_NoPods(t *testing.T) {
	c := fake.NewClientBuilder().WithScheme(velacommon.Scheme).Build()
	got := componentRatios(context.Background(), c, metricsfake.NewSimpleClientset(), ClusterGatewayAppName)
	assert.Equal(t, naRatios, got)
}

// Metrics for a pod that is not in the pod list must not be summed into the
// ratios: with nothing matched the board shows N/A, via the matched == 0 path
// (the empty-fake test above returns before it).
func TestComponentRatios_MetricsWithoutMatchingPod(t *testing.T) {
	c := fake.NewClientBuilder().WithScheme(velacommon.Scheme).WithObjects(corePod("core-a")).Build()
	m := metricsFor(corePodMetrics("core-gone"))

	got := componentRatios(context.Background(), c, m, VelaCoreAppName)
	assert.Equal(t, naRatios, got)
}

func TestApplicationRunningNum(t *testing.T) {
	app := func(name string, phase common.ApplicationPhase) *v1beta1.Application {
		a := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default"}}
		a.Status.Phase = phase
		return a
	}
	c := fake.NewClientBuilder().WithScheme(velacommon.Scheme).
		WithObjects(app("a", common.ApplicationRunning), app("b", common.ApplicationRendering), app("c", common.ApplicationRunning)).Build()
	assert.Equal(t, "2/3", ApplicationRunningNum(context.Background(), c))
}

// A hung API server must not stall the info board: each collection is
// bounded by the collector's timeout.
func TestInfoCollector_Timeout(t *testing.T) {
	block := func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }
	c := fake.NewClientBuilder().WithScheme(velacommon.Scheme).WithInterceptorFuncs(interceptor.Funcs{
		List: func(ctx context.Context, _ client.WithWatch, _ client.ObjectList, _ ...client.ListOption) error {
			return block(ctx)
		},
	}).Build()
	ic := &InfoCollector{client: c, metrics: metricsfake.NewSimpleClientset(), timeout: 200 * time.Millisecond,
		k8sVersion: "1.31", velaCoreVersion: "v1.12.0"}

	start := time.Now()
	info := ic.Collect(context.Background())
	assert.Less(t, time.Since(start), 2*time.Second)
	assert.Equal(t, clicommon.MetricsNA, info.RunningApps)
	assert.Equal(t, naRatios, info.VelaCore)
	assert.Equal(t, "1.31", info.K8SVersion, "known versions are cached")
	assert.Equal(t, "v1.12.0", info.VelaCoreVersion)
}

// The vela-core version comes from a Helm lookup that takes no context. A
// hung lookup must not stall the board, and must not be started again on
// every refresh while it is still running.
func TestInfoCollector_CoreVersionLookupIsBounded(t *testing.T) {
	release := make(chan struct{})
	var calls atomic.Int32
	c := fake.NewClientBuilder().WithScheme(velacommon.Scheme).Build()
	ic := &InfoCollector{client: c, metrics: metricsfake.NewSimpleClientset(), timeout: 100 * time.Millisecond,
		k8sVersion: "1.31", lookupCoreVersion: func() string {
			calls.Add(1)
			<-release
			return "v1.12.0"
		}}

	start := time.Now()
	info := ic.Collect(context.Background())
	assert.Less(t, time.Since(start), 2*time.Second)
	assert.Equal(t, Unknown, info.VelaCoreVersion)
	assert.Equal(t, "0/0", info.RunningApps, "the rest of the board is still collected")

	_ = ic.Collect(context.Background())
	close(release)
	assert.Eventually(t, func() bool {
		return ic.Collect(context.Background()).VelaCoreVersion == "v1.12.0"
	}, 2*time.Second, 10*time.Millisecond)
	assert.Equal(t, int32(1), calls.Load())
}
