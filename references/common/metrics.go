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
	"errors"
	"math"
	"strconv"
	"sync"

	pkgmulticluster "github.com/kubevela/pkg/multicluster"
	v1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"
	"k8s.io/metrics/pkg/apis/metrics/v1beta1"
	metricsclientset "k8s.io/metrics/pkg/client/clientset/versioned"
	"sigs.k8s.io/controller-runtime/pkg/client"

	appv1beta1 "github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/multicluster"
	"github.com/oam-dev/kubevela/pkg/workflow/providers/legacy/query"
)

const (
	// MetricsNA is the value of metrics when it is not available
	MetricsNA = "N/A"
)

// PodMetricStatus is the status of pod metrics
type PodMetricStatus struct {
	Spec  MetricsLR
	Usage MetricsUsage
}

// ApplicationMetrics is the metrics of application
type ApplicationMetrics struct {
	Metrics     *ApplicationMetricsStatus
	ResourceNum *ApplicationResourceNum
}

// ApplicationMetricsStatus is the status of application metrics
type ApplicationMetricsStatus struct {
	CPUUsage      int64
	CPURequest    int64
	CPULimit      int64
	MemoryUsage   int64
	MemoryRequest int64
	MemoryLimit   int64
	Storage       int64
}

// ApplicationResourceNum is the resource number of application
type ApplicationResourceNum struct {
	Node        int
	Cluster     int
	Subresource int
	Pod         int
	Container   int
}

// MetricsLR is the metric of resource requests and limits
type MetricsLR struct {
	Rcpu, Rmem int64
	Lcpu, Lmem int64
}

// MetricsUsage is the metric of resource usage
type MetricsUsage struct {
	CPU, Mem, Storage int64
}

func podUsage(metrics *v1beta1.PodMetrics) (*resource.Quantity, *resource.Quantity) {
	cpu, mem := new(resource.Quantity), new(resource.Quantity)
	for _, co := range metrics.Containers {
		usage := co.Usage

		if len(usage) == 0 {
			continue
		}
		if usage.Cpu() != nil {
			cpu.Add(*usage.Cpu())
		}
		if co.Usage.Memory() != nil {
			mem.Add(*usage.Memory())
		}
	}
	return cpu, mem
}

func podLimits(spec v1.PodSpec) (*resource.Quantity, *resource.Quantity) {
	cpu, mem := new(resource.Quantity), new(resource.Quantity)
	for _, co := range spec.Containers {
		limits := co.Resources.Limits
		if len(limits) == 0 {
			continue
		}
		if limits.Cpu() != nil {
			cpu.Add(*limits.Cpu())
		}
		if limits.Memory() != nil {
			mem.Add(*limits.Memory())
		}
	}
	return cpu, mem
}

func podRequests(spec v1.PodSpec) (*resource.Quantity, *resource.Quantity) {
	cpu, mem := new(resource.Quantity), new(resource.Quantity)
	for _, co := range spec.Containers {
		req := co.Resources.Requests
		if len(req) == 0 {
			continue
		}
		if req.Cpu() != nil {
			cpu.Add(*req.Cpu())
		}
		if req.Memory() != nil {
			mem.Add(*req.Memory())
		}
	}
	return cpu, mem
}

// ToPercentage computes percentage as string otherwise n/aa.
func ToPercentage(v1, v2 int64) int {
	if v2 == 0 {
		return 0
	}
	return int(math.Floor((float64(v1) / float64(v2)) * 100))
}

// ToPercentageStr computes percentage, but if v2 is 0, it will return NAValue instead of 0.
func ToPercentageStr(v1, v2 int64) string {
	if v2 == 0 {
		return MetricsNA
	}
	return strconv.Itoa(ToPercentage(v1, v2)) + "%"
}

// metricsClients caches one multicluster-aware metrics client per caller
// rest.Config. A config with WrapTransport set bypasses client-go's
// transport cache, so building a client per call would open a new
// connection (and TLS handshake) for every pod on every refresh.
var metricsClients sync.Map // *rest.Config -> metricsclientset.Interface

func metricsClientFor(conf *rest.Config) (metricsclientset.Interface, error) {
	if c, ok := metricsClients.Load(conf); ok {
		return c.(metricsclientset.Interface), nil
	}
	// work on a copy: the caller's config is shared, and Wrap would
	// otherwise stack one more transport wrapper on it per call
	wrapped := rest.CopyConfig(conf)
	wrapped.Wrap(pkgmulticluster.NewTransportWrapper())
	c, err := metricsclientset.NewForConfig(wrapped)
	if err != nil {
		return nil, err
	}
	actual, _ := metricsClients.LoadOrStore(conf, c)
	return actual.(metricsclientset.Interface), nil
}

// GetPodMetrics get pod metrics object
func GetPodMetrics(ctx context.Context, conf *rest.Config, podName, namespace, cluster string) (*v1beta1.PodMetrics, error) {
	if conf == nil {
		return nil, errors.New("no rest.Config available")
	}
	ctx = multicluster.ContextWithClusterName(ctx, cluster)
	metricsClient, err := metricsClientFor(conf)
	if err != nil {
		return nil, err
	}
	m, err := metricsClient.MetricsV1beta1().PodMetricses(namespace).Get(ctx, podName, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	return m, nil
}

// GetPodResourceSpecAndUsage return the usage metrics of a pod and specified metric including requests and limits metrics.
// The pod's PVCs are read with ctx, which must carry the pod's cluster.
func GetPodResourceSpecAndUsage(ctx context.Context, c client.Client, pod *v1.Pod, metrics *v1beta1.PodMetrics) (MetricsLR, MetricsUsage) {
	metricsSpec, metricsUsage := GetPodCPUMemSpecAndUsage(pod, metrics)
	storage := int64(0)
	storages := GetPodStorage(ctx, c, pod)
	for _, s := range storages {
		storage += s.Status.Capacity.Storage().Value()
	}
	metricsUsage.Storage = storage
	return metricsSpec, metricsUsage
}

// GetPodCPUMemSpecAndUsage returns a pod's CPU and memory requests, limits
// and usage. It makes no API calls (storage is left at zero).
func GetPodCPUMemSpecAndUsage(pod *v1.Pod, metrics *v1beta1.PodMetrics) (MetricsLR, MetricsUsage) {
	var metricsSpec MetricsLR
	var metricsUsage MetricsUsage
	rcpu, rmem := podRequests(pod.Spec)
	lcpu, lmem := podLimits(pod.Spec)
	metricsSpec.Rcpu, metricsSpec.Lcpu, metricsSpec.Rmem, metricsSpec.Lmem = rcpu.MilliValue(), lcpu.MilliValue(), rmem.Value(), lmem.Value()

	if metrics != nil {
		ccpu, cmem := podUsage(metrics)
		metricsUsage.CPU, metricsUsage.Mem = ccpu.MilliValue(), cmem.Value()
	}
	return metricsSpec, metricsUsage
}

// GetPodStorage get pod storage
func GetPodStorage(ctx context.Context, client client.Client, pod *v1.Pod) (storages []v1.PersistentVolumeClaim) {
	for _, v := range pod.Spec.Volumes {
		if v.PersistentVolumeClaim != nil {
			storage := v1.PersistentVolumeClaim{}
			err := client.Get(ctx, types.NamespacedName{Name: v.PersistentVolumeClaim.ClaimName, Namespace: pod.Namespace}, &storage)
			if err != nil {
				continue
			}
			storages = append(storages, storage)
		}
	}
	return
}

// ListApplicationResource list application resource
func ListApplicationResource(ctx context.Context, c client.Client, name, namespace string) ([]query.Resource, error) {
	opt := query.Option{
		Name:      name,
		Namespace: namespace,
		Filter:    query.FilterOption{},
	}
	collector := query.NewAppCollector(c, opt)
	appResList, err := collector.CollectResourceFromApp(ctx)
	if err != nil {
		return []query.Resource{}, err
	}
	return appResList, err
}

// GetPodOfManagedResource get pod of managed resource
func GetPodOfManagedResource(ctx context.Context, c client.Client, app *appv1beta1.Application, components string) []*v1.Pod {
	return getPodsOfComponent(ctx, c, app, components, "")
}

// getPodsOfComponent returns the pods of a component, limited to one
// cluster when cluster is not empty.
func getPodsOfComponent(ctx context.Context, c client.Client, app *appv1beta1.Application, component, cluster string) []*v1.Pod {
	pods := make([]*v1.Pod, 0)
	opt := query.Option{
		Name:      app.Name,
		Namespace: app.Namespace,
		Filter: query.FilterOption{
			Cluster:    cluster,
			Components: []string{component},
			APIVersion: "v1",
			Kind:       "Pod",
		},
		WithTree: true,
	}
	objects, err := CollectApplicationResource(ctx, c, opt)
	if err != nil {
		return pods
	}
	for _, object := range objects {
		pod := &v1.Pod{}
		err = runtime.DefaultUnstructuredConverter.FromUnstructured(object.UnstructuredContent(), pod)
		if err != nil {
			continue
		}
		pods = append(pods, pod)
	}
	return pods
}

// GetPodMetricsStatus get pod metrics
func GetPodMetricsStatus(ctx context.Context, c client.Client, conf *rest.Config, pod *v1.Pod, cluster string) (*PodMetricStatus, error) {
	metricsStatus := &PodMetricStatus{}
	podMetrics, err := GetPodMetrics(ctx, conf, pod.Name, pod.Namespace, cluster)
	if err != nil {
		return nil, err
	}
	spec, usage := GetPodResourceSpecAndUsage(multicluster.ContextWithClusterName(ctx, cluster), c, pod, podMetrics)
	metricsStatus.Spec = spec
	metricsStatus.Usage = usage

	return metricsStatus, nil
}

// GetApplicationMetrics get application metrics
func GetApplicationMetrics(ctx context.Context, c client.Client, conf *rest.Config, app *appv1beta1.Application) (*ApplicationMetrics, error) {
	appResList, err := ListApplicationResource(ctx, c, app.Name, app.Namespace)
	if err != nil {
		return nil, err
	}
	clusters := make(map[string]struct{})
	nodes := make(map[string]struct{})
	podNum := 0
	containerNum := 0
	podMetricsArray := make([]*PodMetricStatus, 0)

	// Pods are looked up per component (the query filter matches component
	// names, not resource names), and each component is visited once: a
	// component usually owns several resources (e.g. a Deployment and a
	// Service), and visiting it per resource would count its pods repeatedly.
	type componentKey struct{ component, cluster string }
	visited := make(map[componentKey]struct{})
	for _, managedResource := range appResList {
		// resources listed from an old application's status use "" for the
		// local cluster, which as a query filter would match every cluster
		if managedResource.Cluster == "" {
			managedResource.Cluster = multicluster.ClusterLocalName
		}
		clusters[managedResource.Cluster] = struct{}{}
		key := componentKey{managedResource.Component, managedResource.Cluster}
		if _, done := visited[key]; done {
			continue
		}
		visited[key] = struct{}{}
		pods := getPodsOfComponent(ctx, c, app, managedResource.Component, managedResource.Cluster)
		podNum += len(pods)
		for _, pod := range pods {
			nodes[pod.Spec.NodeName] = struct{}{}
			containerNum += len(pod.Spec.Containers)
			status, err := GetPodMetricsStatus(ctx, c, conf, pod, managedResource.Cluster)
			if err != nil {
				continue
			}
			podMetricsArray = append(podMetricsArray, status)
		}
	}

	appResource := &ApplicationResourceNum{
		Cluster:     len(clusters),
		Node:        len(nodes),
		Subresource: len(appResList),
		Pod:         podNum,
		Container:   containerNum,
	}
	appMetrics := &ApplicationMetricsStatus{}
	for _, metrics := range podMetricsArray {
		appMetrics.CPUUsage += metrics.Usage.CPU
		appMetrics.CPULimit += metrics.Spec.Lcpu
		appMetrics.CPURequest += metrics.Spec.Rcpu
		appMetrics.MemoryUsage += metrics.Usage.Mem
		appMetrics.MemoryLimit += metrics.Spec.Lmem
		appMetrics.MemoryRequest += metrics.Spec.Rmem
		appMetrics.Storage += metrics.Usage.Storage
	}
	return &ApplicationMetrics{
		Metrics:     appMetrics,
		ResourceNum: appResource,
	}, nil
}
