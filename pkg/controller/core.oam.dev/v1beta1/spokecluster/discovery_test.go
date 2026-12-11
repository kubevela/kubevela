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

package spokecluster

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	. "github.com/onsi/ginkgo/v2"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/rest"
	metricsv1beta1 "k8s.io/metrics/pkg/apis/metrics/v1beta1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/spokecluster/credential"
)

var _ = It("InferPlatform", func() {
	t := GinkgoT()
	tests := []struct {
		name  string
		nodes *corev1.NodeList
		want  string
	}{
		{
			name: "eks label prefix",
			nodes: nodeList(corev1.Node{ObjectMeta: objectMeta("worker-0", map[string]string{
				"eks.amazonaws.com/nodegroup": "workers",
			})}),
			want: "eks",
		},
		{
			name: "gke label prefix",
			nodes: nodeList(corev1.Node{ObjectMeta: objectMeta("worker-0", map[string]string{
				"cloud.google.com/gke-nodepool": "default-pool",
			})}),
			want: "gke",
		},
		{
			name: "aks label prefix",
			nodes: nodeList(corev1.Node{ObjectMeta: objectMeta("worker-0", map[string]string{
				"kubernetes.azure.com/agentpool": "nodepool1",
			})}),
			want: "aks",
		},
		{
			name: "k3s instance type",
			nodes: nodeList(corev1.Node{ObjectMeta: objectMeta("worker-0", map[string]string{
				corev1.LabelInstanceTypeStable: "k3s",
			})}),
			want: "k3s",
		},
		{
			name: "k3s operating system image",
			nodes: nodeList(corev1.Node{
				ObjectMeta: objectMeta("worker-0", nil),
				Status: corev1.NodeStatus{NodeInfo: corev1.NodeSystemInfo{
					OSImage: "K3s v1.31.5+k3s1",
				}},
			}),
			want: "k3s",
		},
		{
			name: "kind provider ID",
			nodes: nodeList(corev1.Node{
				ObjectMeta: objectMeta("example-control-plane", nil),
				Spec:       corev1.NodeSpec{ProviderID: "kind://docker/example/example-control-plane"},
			}),
			want: "kind",
		},
		{
			name:  "a node name that contains kind is not a signal",
			nodes: nodeList(corev1.Node{ObjectMeta: objectMeta("mankind-worker", nil)}),
			want:  "",
		},
		{
			name: "provider label wins within one node",
			nodes: nodeList(corev1.Node{ObjectMeta: objectMeta("kind-worker", map[string]string{
				"eks.amazonaws.com/nodegroup":  "workers",
				corev1.LabelInstanceTypeStable: "k3s",
			})}),
			want: "eks",
		},
		{
			name: "first matching node wins",
			nodes: nodeList(
				corev1.Node{
					ObjectMeta: objectMeta("local-kind-worker", nil),
					Spec:       corev1.NodeSpec{ProviderID: "kind://docker/local/local-kind-worker"},
				},
				corev1.Node{ObjectMeta: objectMeta("cloud-worker", map[string]string{
					"eks.amazonaws.com/nodegroup": "workers",
				})},
			),
			want: "kind",
		},
		{name: "nil node list", nodes: nil, want: ""},
		{
			name:  "unknown platform",
			nodes: nodeList(corev1.Node{ObjectMeta: objectMeta("bare-metal-worker", nil)}),
			want:  "",
		},
	}

	for _, tt := range tests {
		By(tt.name, func() {
			if got := inferPlatform(tt.nodes); got != tt.want {
				t.Errorf("inferPlatform() = %q, want %q", got, tt.want)
			}
		})
	}
})

var _ = It("InferRegion", func() {
	t := GinkgoT()
	tests := []struct {
		name  string
		nodes *corev1.NodeList
		want  string
	}{
		{name: "nil node list", nodes: nil, want: ""},
		{
			name:  "no region label",
			nodes: nodeList(corev1.Node{ObjectMeta: objectMeta("worker-0", nil)}),
			want:  "",
		},
		{
			name: "first non-empty region wins",
			nodes: nodeList(
				corev1.Node{ObjectMeta: objectMeta("worker-0", map[string]string{corev1.LabelTopologyRegion: ""})},
				corev1.Node{ObjectMeta: objectMeta("worker-1", map[string]string{corev1.LabelTopologyRegion: "eu-west-1"})},
				corev1.Node{ObjectMeta: objectMeta("worker-2", map[string]string{corev1.LabelTopologyRegion: "us-east-1"})},
			),
			want: "eu-west-1",
		},
	}

	for _, tt := range tests {
		By(tt.name, func() {
			if got := inferRegion(tt.nodes); got != tt.want {
				t.Errorf("inferRegion() = %q, want %q", got, tt.want)
			}
		})
	}
})

var _ = It("DiscoverBuildsClusterInfo", func() {
	t := GinkgoT()
	r := newTestReconciler(t)
	r.Config = &rest.Config{
		Host: "https://hub.example.com",
		ContentConfig: rest.ContentConfig{
			GroupVersion: &schema.GroupVersion{Group: "original.group", Version: "v1"},
		},
	}
	r.SpokeReader = spokeWith(t, kubeSystem("4f6c0d1e"),
		inventoryNode("ip-10-0-0-1", "us-west-2a", true, "2", "1930m", "8Gi", "7Gi"),
		inventoryNode("ip-10-0-0-2", "us-west-2b", true, "2", "1930m", "8Gi", "7Gi"),
		inventoryNode("ip-10-0-0-3", "us-west-2b", false, "2", "1930m", "8Gi", "7Gi"),
		nodeUsage("ip-10-0-0-1", "200m", "1Gi"),
		nodeUsage("ip-10-0-0-2", "212345678n", "2Gi"),
	)
	sc := spoke("spoke-inventory", v1beta1.SpokeDeletionPolicyDetach)
	m := &credential.Materialized{Endpoint: "https://spoke.example.com:6443"}

	stubVersion(t, "v1.31.5-eks-cfb47f5")
	stubRunningPods(41, nil)
	countRunningPods = func(_ context.Context, clusterName string, cfg *rest.Config) (int, error) {
		if clusterName != sc.Name {
			t.Errorf("pod count cluster name = %q, want %q", clusterName, sc.Name)
		}
		if cfg == r.Config {
			t.Error("pod count received the shared rest.Config, want a copy")
		}
		return 41, nil
	}

	got, err := r.discover(context.Background(), sc, m, 123*time.Millisecond)
	if err != nil {
		t.Fatalf("discover returned an unexpected error: %v", err)
	}
	want := &v1beta1.SpokeClusterInfo{
		ClusterID:         "4f6c0d1e",
		KubernetesVersion: "v1.31.5-eks-cfb47f5",
		Platform:          "eks",
		Region:            "us-west-2",
		Nodes: &v1beta1.SpokeNodesInfo{
			Total:             3,
			Ready:             2,
			ByZone:            map[string]int{"us-west-2a": 1, "us-west-2b": 2},
			ByOSArch:          map[string]int{"linux/amd64": 3},
			KubeletVersions:   map[string]int{"v1.31.5-eks-cfb47f5": 3},
			ContainerRuntimes: map[string]int{"containerd://2.1.4": 3},
		},
		CPU:               &v1beta1.SpokeResourceInfo{Capacity: "6", Allocatable: "5790m", Usage: "413m", UsagePercent: ptr.To(7)},
		Memory:            &v1beta1.SpokeResourceInfo{Capacity: "24Gi", Allocatable: "21Gi", Usage: "3Gi", UsagePercent: ptr.To(14)},
		Pods:              &v1beta1.SpokePodsInfo{Running: 41, Allocatable: 330},
		APIServerEndpoint: "https://spoke.example.com:6443",
		LatencyMillis:     123,
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("discover() = %s, want %s", toJSON(got), toJSON(want))
	}
	if got := r.Config.GroupVersion; got == nil || got.Group != "original.group" || got.Version != "v1" {
		t.Errorf("shared rest.Config GroupVersion was mutated: %+v", got)
	}
})

var _ = It("DiscoverTakesRegionFromNodes", func() {
	t := GinkgoT()
	r := newTestReconciler(t)
	r.Config = &rest.Config{}
	r.SpokeReader = spokeWith(t, kubeSystem(testClusterID),
		&corev1.Node{ObjectMeta: objectMeta("worker-0", map[string]string{corev1.LabelTopologyRegion: "ap-southeast-2"})})
	sc := spoke("spoke-region", v1beta1.SpokeDeletionPolicyDetach)
	stubVersion(t, "v1.31.5")
	stubRunningPods(0, nil)

	got, err := r.discover(context.Background(), sc, &credential.Materialized{}, time.Millisecond)
	if err != nil {
		t.Fatalf("discover returned an unexpected error: %v", err)
	}
	if got.Region != "ap-southeast-2" {
		t.Errorf("discover region = %q, want the node label %q", got.Region, "ap-southeast-2")
	}
})

// metrics-server is required on every spoke, but its absence must not hide the rest of the
// inventory: the nodes and pods are still reported, with MetricsUnavailable.
var _ = It("DiscoverWithoutMetricsKeepsTheRest", func() {
	t := GinkgoT()
	r := newTestReconciler(t)
	r.Config = &rest.Config{}
	r.SpokeReader = interceptor.NewClient(spokeWith(t, kubeSystem(testClusterID),
		inventoryNode("worker-0", "", true, "2", "2", "4Gi", "4Gi")), interceptor.Funcs{
		List: func(ctx context.Context, cli client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			if _, ok := list.(*metricsv1beta1.NodeMetricsList); ok {
				return apierrors.NewNotFound(schema.GroupResource{Group: "metrics.k8s.io", Resource: "nodes"}, "")
			}
			return cli.List(ctx, list, opts...)
		},
	})
	sc := spoke("spoke-no-metrics", v1beta1.SpokeDeletionPolicyDetach)
	stubVersion(t, "v1.31.5")
	stubRunningPods(3, nil)

	got, err := r.discover(context.Background(), sc, &credential.Materialized{}, time.Millisecond)
	var invErr *inventoryError
	if !errors.As(err, &invErr) || invErr.reason != reasonMetricsUnavailable {
		t.Fatalf("discover error = %v, want MetricsUnavailable", err)
	}
	if got == nil || got.Nodes == nil || got.Nodes.Total != 1 || got.Pods.Running != 3 || got.ClusterID != testClusterID {
		t.Fatalf("discover info = %s, want nodes, pods and cluster ID filled", toJSON(got))
	}
	if got.CPU.Allocatable != "2" || got.CPU.Usage != "" || got.CPU.UsagePercent != nil || got.Memory.UsagePercent != nil {
		t.Errorf("cpu = %+v, memory = %+v: want allocatable without usage", got.CPU, got.Memory)
	}
})

// A read the spoke refuses names the resource and reports InventoryForbidden; any other
// failure reports DiscoveryFailed. Neither returns partial info.
var _ = It("DiscoverClassifiesReadFailures", func() {
	t := GinkgoT()
	forbidden := func(resource string) error {
		return apierrors.NewForbidden(schema.GroupResource{Resource: resource}, "", errors.New("RBAC: access denied"))
	}
	unreachable := errors.New("connection reset by peer")

	tests := []struct {
		name       string
		versionErr error
		getErr     error
		listErr    error
		podsErr    error
		wantReason string
		wantText   string
		wantErr    error
	}{
		{name: "version forbidden", versionErr: forbidden("version"), wantReason: reasonInventoryForbidden, wantText: "/version"},
		{name: "kube-system forbidden", getErr: forbidden("namespaces"), wantReason: reasonInventoryForbidden, wantText: "namespace kube-system"},
		{name: "nodes forbidden", listErr: forbidden("nodes"), wantReason: reasonInventoryForbidden, wantText: "nodes"},
		{name: "pods forbidden", podsErr: forbidden("pods"), wantReason: reasonInventoryForbidden, wantText: "pods"},
		{name: "version unreachable", versionErr: unreachable, wantReason: reasonDiscoveryFailed, wantErr: unreachable},
		{name: "pods unreachable", podsErr: unreachable, wantReason: reasonDiscoveryFailed, wantErr: unreachable},
	}

	for _, tt := range tests {
		By(tt.name, func() {
			r := newTestReconciler(t)
			r.Config = &rest.Config{}
			r.SpokeReader = interceptor.NewClient(spokeWith(t, kubeSystem(testClusterID)), interceptor.Funcs{
				Get: func(ctx context.Context, cli client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
					if tt.getErr != nil {
						return tt.getErr
					}
					return cli.Get(ctx, key, obj, opts...)
				},
				List: func(ctx context.Context, cli client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
					if _, ok := list.(*corev1.NodeList); ok && tt.listErr != nil {
						return tt.listErr
					}
					return cli.List(ctx, list, opts...)
				},
			})
			sc := spoke("spoke-error", v1beta1.SpokeDeletionPolicyDetach)
			stubVersion(t, "v1.31.5")
			getVersionInfoFromCluster = func(context.Context, string, *rest.Config) (types.ClusterVersion, error) {
				return types.ClusterVersion{GitVersion: "v1.31.5"}, tt.versionErr
			}
			stubRunningPods(0, tt.podsErr)

			got, err := r.discover(context.Background(), sc, &credential.Materialized{}, time.Millisecond)
			if got != nil {
				t.Errorf("discover returned partial info %s after an error, want nil", toJSON(got))
			}
			reason := reasonDiscoveryFailed
			var invErr *inventoryError
			if errors.As(err, &invErr) {
				reason = invErr.reason
			}
			if reason != tt.wantReason {
				t.Errorf("reason = %q, want %q (err: %v)", reason, tt.wantReason, err)
			}
			if tt.wantText != "" && (err == nil || !strings.Contains(err.Error(), tt.wantText)) {
				t.Errorf("error %v must name %q", err, tt.wantText)
			}
			if tt.wantErr != nil && !errors.Is(err, tt.wantErr) {
				t.Errorf("discover error = %v, want it to wrap %v", err, tt.wantErr)
			}
		})
	}
})

// TestDiscoverReportsUnknownRegion covers the local-cluster case: k3d and kind nodes carry
// no topology label, so the field reports N/A rather
// than staying empty.
var _ = It("DiscoverReportsUnknownRegion", func() {
	t := GinkgoT()
	tests := []struct {
		name  string
		nodes []client.Object
	}{
		{name: "no nodes at all"},
		{name: "nodes without a region label", nodes: []client.Object{
			&corev1.Node{ObjectMeta: objectMeta("k3d-spoke-server-0", map[string]string{
				corev1.LabelInstanceTypeStable: "k3s",
			})},
		}},
		{name: "node region label present but empty", nodes: []client.Object{
			&corev1.Node{ObjectMeta: objectMeta("worker-0", map[string]string{
				corev1.LabelTopologyRegion: "",
			})},
		}},
	}

	for _, tt := range tests {
		By(tt.name, func() {
			r := newTestReconciler(t)
			r.Config = &rest.Config{}
			r.SpokeReader = spokeWith(t, append(tt.nodes, kubeSystem(testClusterID))...)
			sc := spoke("spoke-no-region", v1beta1.SpokeDeletionPolicyDetach)
			stubVersion(t, "v1.31.5+k3s1")
			stubRunningPods(0, nil)

			got, err := r.discover(context.Background(), sc, &credential.Materialized{}, time.Millisecond)
			if err != nil {
				t.Fatalf("discover returned an unexpected error: %v", err)
			}
			if got.Region != regionUnknown {
				t.Errorf("discover region = %q, want %q", got.Region, regionUnknown)
			}
		})
	}
})

// The running-pod count is metadata only, paged, and through the cluster-gateway proxy.
var _ = It("RunningPodCountPagesMetadataThroughTheGateway", func() {
	t := GinkgoT()
	var pages atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		pages.Add(1)
		if !strings.HasSuffix(req.URL.Path, "/clustergateways/spoke-a/proxy/api/v1/pods") {
			t.Errorf("unexpected path %s", req.URL.Path)
		}
		if got := req.Header.Get("Accept"); !strings.Contains(got, "as=PartialObjectMetadataList") {
			t.Errorf("Accept = %q, want a metadata-only list", got)
		}
		q := req.URL.Query()
		if q.Get("fieldSelector") != "status.phase=Running" || q.Get("limit") != strconv.FormatInt(inventoryPageSize, 10) {
			t.Errorf("query = %s", req.URL.RawQuery)
		}
		page := metav1.PartialObjectMetadataList{Items: make([]metav1.PartialObjectMetadata, 2)}
		if q.Get("continue") == "" {
			page.Items = make([]metav1.PartialObjectMetadata, 3)
			page.Continue = "next"
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(page)
	}))
	defer server.Close()

	got, err := runningPodCount(context.Background(), "spoke-a", &rest.Config{Host: server.URL})
	if err != nil {
		t.Fatalf("runningPodCount: %v", err)
	}
	if got != 5 || pages.Load() != 2 {
		t.Errorf("count = %d over %d pages, want 5 over 2", got, pages.Load())
	}
})

var _ = It("RunningPodCountReportsForbidden", func() {
	t := GinkgoT()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_ = json.NewEncoder(w).Encode(metav1.Status{
			TypeMeta: metav1.TypeMeta{Kind: "Status", APIVersion: "v1"},
			Status:   metav1.StatusFailure,
			Code:     http.StatusForbidden,
			Reason:   metav1.StatusReasonForbidden,
			Message:  `pods is forbidden: User "hub" cannot list resource "pods"`,
		})
	}))
	defer server.Close()

	_, err := runningPodCount(context.Background(), "spoke-a", &rest.Config{Host: server.URL})
	if !apierrors.IsForbidden(err) {
		t.Errorf("err = %v, want a Forbidden status", err)
	}
})

// The inventory is read once per inventory interval, not on every probe pass.
var _ = It("ReconcileReadsInventoryOncePerInterval", func() {
	t := GinkgoT()
	sc := connectableSpoke("spoke-interval")
	r := connectedReconciler(t, sc)
	r.inventoryInterval = 5 * time.Minute
	reads := 0
	r.discoverFn = func(_ context.Context, _ *v1beta1.SpokeCluster, _ *credential.Materialized, _ time.Duration) (*v1beta1.SpokeClusterInfo, error) {
		reads++
		return &v1beta1.SpokeClusterInfo{ClusterID: testClusterID, KubernetesVersion: "v1.31.5"}, nil
	}

	for pass := 1; pass <= 3; pass++ {
		if _, err := reconcileOnce(t, r, sc); err != nil {
			t.Fatalf("pass %d: %v", pass, err)
		}
	}
	if reads != 1 {
		t.Errorf("inventory read %d times in three passes, want 1", reads)
	}

	latest := readSpoke(t, r, sc)
	latest.Status.ClusterInfo.LastSyncedTime = &metav1.Time{Time: time.Now().Add(-6 * time.Minute)}
	if err := r.Status().Update(context.Background(), latest); err != nil {
		t.Fatalf("age the inventory: %v", err)
	}
	if _, err := reconcileOnce(t, r, sc); err != nil {
		t.Fatalf("pass after the interval: %v", err)
	}
	if reads != 2 {
		t.Errorf("inventory read %d times, want a second read once the interval passed", reads)
	}
})

// The InfoSynced reasons a discovery failure reports, and what is kept of clusterInfo.
var _ = It("ReconcileReportsInventoryReasons", func() {
	t := GinkgoT()
	tests := []struct {
		name       string
		info       *v1beta1.SpokeClusterInfo
		err        error
		wantReason string
		wantNodes  int
	}{
		{
			name:       "metrics unavailable keeps the new inventory",
			info:       &v1beta1.SpokeClusterInfo{ClusterID: testClusterID, Nodes: &v1beta1.SpokeNodesInfo{Total: 4}},
			err:        &inventoryError{reason: reasonMetricsUnavailable, err: errors.New("metrics.k8s.io did not answer")},
			wantReason: reasonMetricsUnavailable,
			wantNodes:  4,
		},
		{
			name:       "forbidden keeps the previous inventory",
			err:        &inventoryError{reason: reasonInventoryForbidden, err: errors.New("failed to read nodes: forbidden")},
			wantReason: reasonInventoryForbidden,
			wantNodes:  2,
		},
	}
	for _, tt := range tests {
		By(tt.name, func() {
			sc := connectableSpoke("spoke-reasons")
			sc.Status.ClusterInfo = &v1beta1.SpokeClusterInfo{ClusterID: testClusterID, Nodes: &v1beta1.SpokeNodesInfo{Total: 2}}
			r := connectedReconciler(t, sc)
			r.discoverFn = func(context.Context, *v1beta1.SpokeCluster, *credential.Materialized, time.Duration) (*v1beta1.SpokeClusterInfo, error) {
				return tt.info, tt.err
			}
			if _, err := reconcileOnce(t, r, sc); err != nil {
				t.Fatalf("an inventory failure must not fail the pass: %v", err)
			}
			latest := readSpoke(t, r, sc)
			wantCondition(t, latest, v1beta1.SpokeClusterConditionInfoSynced, metav1.ConditionFalse, tt.wantReason)
			wantCondition(t, latest, v1beta1.SpokeClusterConditionConnected, metav1.ConditionTrue, reasonProbeSucceeded)
			if got := latest.Status.ClusterInfo.Nodes.Total; got != tt.wantNodes {
				t.Errorf("nodes = %d, want %d", got, tt.wantNodes)
			}
		})
	}
})

// A spoke that answers as another cluster is reported ClusterIDChanged until the spec
// changes, and the reference cluster ID is kept meanwhile.
var _ = It("ReconcileReportsClusterIDChanged", func() {
	t := GinkgoT()
	sc := connectableSpoke("spoke-moved")
	r := connectedReconciler(t, sc)
	r.inventoryInterval = 0 // read the inventory on every pass until the change is seen
	clusterID := "cluster-a"
	r.discoverFn = func(context.Context, *v1beta1.SpokeCluster, *credential.Materialized, time.Duration) (*v1beta1.SpokeClusterInfo, error) {
		return &v1beta1.SpokeClusterInfo{ClusterID: clusterID}, nil
	}
	if _, err := reconcileOnce(t, r, sc); err != nil {
		t.Fatalf("first pass: %v", err)
	}

	clusterID = "cluster-b"
	var changedAt metav1.Time
	for pass := 1; pass <= 2; pass++ {
		if pass == 2 {
			// The interval has not passed, yet the next successful probe must not clear the
			// report.
			r.inventoryInterval = 5 * time.Minute
		}
		if _, err := reconcileOnce(t, r, sc); err != nil {
			t.Fatalf("pass %d: %v", pass, err)
		}
		latest := readSpoke(t, r, sc)
		wantCondition(t, latest, v1beta1.SpokeClusterConditionConnected, metav1.ConditionFalse, reasonClusterIDChanged)
		if latest.Status.Connection != v1beta1.ConnectionStateDisconnected {
			t.Errorf("pass %d: connection = %q, want Disconnected", pass, latest.Status.Connection)
		}
		if latest.Status.ClusterInfo.ClusterID != "cluster-a" {
			t.Errorf("pass %d: clusterID = %q, want the reference kept", pass, latest.Status.ClusterInfo.ClusterID)
		}
		cond := meta.FindStatusCondition(latest.Status.Conditions, v1beta1.SpokeClusterConditionConnected)
		if !strings.Contains(cond.Message, "cluster-a") || !strings.Contains(cond.Message, "cluster-b") {
			t.Errorf("message %q must name both cluster IDs", cond.Message)
		}
		if pass == 1 {
			changedAt = cond.LastTransitionTime
		} else if !cond.LastTransitionTime.Equal(&changedAt) {
			t.Errorf("re-reporting moved lastTransitionTime from %v to %v", changedAt, cond.LastTransitionTime)
		}
	}

	latest := readSpoke(t, r, sc)
	latest.Spec.ProbeIntervalSeconds = 60
	latest.Generation++
	if err := r.Update(context.Background(), latest); err != nil {
		t.Fatalf("change the spec: %v", err)
	}
	if _, err := reconcileOnce(t, r, sc); err != nil {
		t.Fatalf("pass after the spec change: %v", err)
	}
	latest = readSpoke(t, r, sc)
	wantCondition(t, latest, v1beta1.SpokeClusterConditionConnected, metav1.ConditionTrue, reasonProbeSucceeded)
	if latest.Status.ClusterInfo.ClusterID != "cluster-b" {
		t.Errorf("clusterID = %q, want the new cluster accepted after a spec change", latest.Status.ClusterInfo.ClusterID)
	}
})

// spokeWith is a SpokeReader holding objs.
func spokeWith(t GinkgoTInterface, objs ...client.Object) client.WithWatch {
	return fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(objs...).Build()
}

func stubVersion(t GinkgoTInterface, gitVersion string) {
	original := getVersionInfoFromCluster
	DeferCleanup(func() { getVersionInfoFromCluster = original })
	getVersionInfoFromCluster = func(_ context.Context, _ string, cfg *rest.Config) (types.ClusterVersion, error) {
		// Match the real helper's assignments and deferred cleanup. Neither may leak to
		// the Reconciler's shared config.
		cfg.GroupVersion = &schema.GroupVersion{Group: "", Version: "v1"}
		cfg.GroupVersion = nil
		return types.ClusterVersion{GitVersion: gitVersion}, nil
	}
}

func stubRunningPods(running int, err error) {
	original := countRunningPods
	DeferCleanup(func() { countRunningPods = original })
	countRunningPods = func(context.Context, string, *rest.Config) (int, error) {
		return running, err
	}
}

// inventoryNode is an EKS node with the node info and resources discovery reads.
func inventoryNode(name, zone string, ready bool, cpuCapacity, cpuAllocatable, memCapacity, memAllocatable string) *corev1.Node {
	labels := map[string]string{"eks.amazonaws.com/nodegroup": "workers", corev1.LabelTopologyRegion: "us-west-2"}
	if zone != "" {
		labels[corev1.LabelTopologyZone] = zone
	}
	readyStatus := corev1.ConditionFalse
	if ready {
		readyStatus = corev1.ConditionTrue
	}
	return &corev1.Node{
		ObjectMeta: objectMeta(name, labels),
		Status: corev1.NodeStatus{
			Capacity: corev1.ResourceList{
				corev1.ResourceCPU:    resource.MustParse(cpuCapacity),
				corev1.ResourceMemory: resource.MustParse(memCapacity),
				corev1.ResourcePods:   resource.MustParse("110"),
			},
			Allocatable: corev1.ResourceList{
				corev1.ResourceCPU:    resource.MustParse(cpuAllocatable),
				corev1.ResourceMemory: resource.MustParse(memAllocatable),
				corev1.ResourcePods:   resource.MustParse("110"),
			},
			Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: readyStatus}},
			NodeInfo: corev1.NodeSystemInfo{
				OperatingSystem:         "linux",
				Architecture:            "amd64",
				KubeletVersion:          "v1.31.5-eks-cfb47f5",
				ContainerRuntimeVersion: "containerd://2.1.4",
			},
		},
	}
}

func nodeUsage(name, cpu, memory string) *metricsv1beta1.NodeMetrics {
	return &metricsv1beta1.NodeMetrics{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Usage: corev1.ResourceList{
			corev1.ResourceCPU:    resource.MustParse(cpu),
			corev1.ResourceMemory: resource.MustParse(memory),
		},
	}
}

func toJSON(v any) string {
	out, _ := json.Marshal(v)
	return string(out)
}

func nodeList(nodes ...corev1.Node) *corev1.NodeList {
	return &corev1.NodeList{Items: nodes}
}

func objectMeta(name string, labels map[string]string) metav1.ObjectMeta {
	return metav1.ObjectMeta{Name: name, Labels: labels}
}

// Every read discovery makes on the spoke carries a deadline, the probe timeout, and every
// list is paged.
var _ = It("DiscoverBoundsEveryRead", func() {
	t := GinkgoT()
	r := newTestReconciler(t)
	r.Config = &rest.Config{}
	sc := spoke("spoke-deadline", v1beta1.SpokeDeletionPolicyDetach)
	sc.Spec.ProbeTimeoutSeconds = 7
	want := 7 * time.Second
	withinTimeout := func(what string, ctx context.Context) {
		deadline, ok := ctx.Deadline()
		if !ok || time.Until(deadline) > want {
			t.Errorf("%s: deadline %v (set %v), want at most the probe timeout %s", what, deadline, ok, want)
		}
	}
	r.SpokeReader = interceptor.NewClient(spokeWith(t, kubeSystem(testClusterID)), interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			withinTimeout("get "+key.Name, ctx)
			return c.Get(ctx, key, obj, opts...)
		},
		List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			withinTimeout("list", ctx)
			if got := (&client.ListOptions{}).ApplyOptions(opts).Limit; got != inventoryPageSize {
				t.Errorf("list limit = %d, want %d", got, inventoryPageSize)
			}
			return c.List(ctx, list, opts...)
		},
	})
	stubVersion(t, "v1.31.5")
	version := getVersionInfoFromCluster
	getVersionInfoFromCluster = func(ctx context.Context, name string, cfg *rest.Config) (types.ClusterVersion, error) {
		withinTimeout("/version", ctx)
		return version(ctx, name, cfg)
	}
	stubRunningPods(0, nil)
	countRunningPods = func(_ context.Context, _ string, cfg *rest.Config) (int, error) {
		if cfg.Timeout != want {
			t.Errorf("pod count request timeout = %s, want the probe timeout %s", cfg.Timeout, want)
		}
		return 0, nil
	}

	if _, err := r.discover(context.Background(), sc, &credential.Materialized{}, time.Millisecond); err != nil {
		t.Fatalf("discover: %v", err)
	}
})

// A list that keeps handing out continue tokens stops at the page bound.
var _ = It("DiscoverStopsAtThePageBound", func() {
	t := GinkgoT()
	r := newTestReconciler(t)
	r.Config = &rest.Config{}
	sc := spoke("spoke-pages", v1beta1.SpokeDeletionPolicyDetach)
	pages := 0
	r.SpokeReader = interceptor.NewClient(spokeWith(t, kubeSystem(testClusterID)), interceptor.Funcs{
		List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			pages++
			if err := c.List(ctx, list, opts...); err != nil {
				return err
			}
			list.SetContinue("more")
			return nil
		},
	})
	stubVersion(t, "v1.31.5")
	stubRunningPods(0, nil)

	_, err := r.discover(context.Background(), sc, &credential.Materialized{}, time.Millisecond)
	var invErr *inventoryError
	if !errors.As(err, &invErr) || invErr.reason != reasonInventoryTooLarge || !strings.Contains(err.Error(), "more than 100000 nodes") {
		t.Fatalf("err = %v, want InventoryTooLarge naming the bound", err)
	}
	if pages != maxInventoryPages {
		t.Errorf("listed %d pages, want %d", pages, maxInventoryPages)
	}
})

var _ = It("RunningPodCountStopsAtThePageBound", func() {
	t := GinkgoT()
	var pages atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		pages.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(metav1.PartialObjectMetadataList{ListMeta: metav1.ListMeta{Continue: "more"}})
	}))
	defer server.Close()

	// QPS -1 switches client-go's rate limiter off; at its default this test takes 40 s.
	_, err := runningPodCount(context.Background(), "spoke-a", &rest.Config{Host: server.URL, QPS: -1})
	if err == nil || !strings.Contains(err.Error(), "pages") {
		t.Fatalf("err = %v, want the page bound named", err)
	}
	if pages.Load() != maxInventoryPages {
		t.Errorf("requested %d pages, want %d", pages.Load(), maxInventoryPages)
	}
})

// A standing InventoryForbidden is retried once per inventory interval, not on every probe.
var _ = It("ReconcileRetriesForbiddenInventoryOncePerInterval", func() {
	t := GinkgoT()
	sc := connectableSpoke("spoke-forbidden")
	r := connectedReconciler(t, sc)
	reads := 0
	r.discoverFn = func(context.Context, *v1beta1.SpokeCluster, *credential.Materialized, time.Duration) (*v1beta1.SpokeClusterInfo, error) {
		reads++
		return nil, &inventoryError{reason: reasonInventoryForbidden, err: errors.New("failed to read pods: forbidden")}
	}

	for pass := 1; pass <= 3; pass++ {
		if _, err := reconcileOnce(t, r, sc); err != nil {
			t.Fatalf("pass %d: %v", pass, err)
		}
	}
	if reads != 1 {
		t.Errorf("forbidden inventory read %d times in three passes, want 1", reads)
	}
	wantCondition(t, readSpoke(t, r, sc), v1beta1.SpokeClusterConditionInfoSynced, metav1.ConditionFalse, reasonInventoryForbidden)

	r.inventoryReadAt.Store(client.ObjectKeyFromObject(sc), time.Now().Add(-6*time.Minute))
	if _, err := reconcileOnce(t, r, sc); err != nil {
		t.Fatalf("pass after the interval: %v", err)
	}
	if reads != 2 {
		t.Errorf("inventory read %d times, want a retry once the interval passed", reads)
	}
})

// A standing ClusterIDChanged is re-checked once per inventory interval, and neither a pass
// that does not read the inventory nor a read that fails clears it.
var _ = It("ReconcileKeepsClusterIDChangedBetweenReads", func() {
	t := GinkgoT()
	sc := connectableSpoke("spoke-moved-quiet")
	r := connectedReconciler(t, sc)
	reads := 0
	var discoverErr error
	clusterID := "cluster-a"
	r.discoverFn = func(context.Context, *v1beta1.SpokeCluster, *credential.Materialized, time.Duration) (*v1beta1.SpokeClusterInfo, error) {
		reads++
		if discoverErr != nil {
			return nil, discoverErr
		}
		return &v1beta1.SpokeClusterInfo{ClusterID: clusterID}, nil
	}
	if _, err := reconcileOnce(t, r, sc); err != nil {
		t.Fatalf("first pass: %v", err)
	}
	clusterID = "cluster-b"
	r.inventoryReadAt.Store(client.ObjectKeyFromObject(sc), time.Now().Add(-6*time.Minute))
	latest := readSpoke(t, r, sc)
	latest.Status.ClusterInfo.LastSyncedTime = &metav1.Time{Time: time.Now().Add(-6 * time.Minute)}
	if err := r.Status().Update(context.Background(), latest); err != nil {
		t.Fatalf("age the inventory: %v", err)
	}
	if _, err := reconcileOnce(t, r, sc); err != nil {
		t.Fatalf("pass that sees the change: %v", err)
	}
	wantCondition(t, readSpoke(t, r, sc), v1beta1.SpokeClusterConditionConnected, metav1.ConditionFalse, reasonClusterIDChanged)
	reads = 0

	By("not re-reading before the interval, and keeping the report", func() {
		for pass := 1; pass <= 3; pass++ {
			if _, err := reconcileOnce(t, r, sc); err != nil {
				t.Fatalf("pass %d: %v", pass, err)
			}
			latest := readSpoke(t, r, sc)
			wantCondition(t, latest, v1beta1.SpokeClusterConditionConnected, metav1.ConditionFalse, reasonClusterIDChanged)
			if latest.Status.Connection != v1beta1.ConnectionStateDisconnected {
				t.Errorf("pass %d: connection = %q, want Disconnected", pass, latest.Status.Connection)
			}
		}
		if reads != 0 {
			t.Errorf("inventory read %d times within the interval, want 0", reads)
		}
	})

	By("keeping the report when the next read fails", func() {
		discoverErr = errors.New("connection reset")
		r.inventoryReadAt.Store(client.ObjectKeyFromObject(sc), time.Now().Add(-6*time.Minute))
		if _, err := reconcileOnce(t, r, sc); err != nil {
			t.Fatalf("pass: %v", err)
		}
		if reads != 1 {
			t.Errorf("inventory read %d times, want 1 once the interval passed", reads)
		}
		wantCondition(t, readSpoke(t, r, sc), v1beta1.SpokeClusterConditionConnected, metav1.ConditionFalse, reasonClusterIDChanged)
	})

	By("clearing when the old cluster answers again", func() {
		discoverErr, clusterID = nil, "cluster-a"
		r.inventoryReadAt.Store(client.ObjectKeyFromObject(sc), time.Now().Add(-6*time.Minute))
		if _, err := reconcileOnce(t, r, sc); err != nil {
			t.Fatalf("pass: %v", err)
		}
		wantCondition(t, readSpoke(t, r, sc), v1beta1.SpokeClusterConditionConnected, metav1.ConditionTrue, reasonProbeSucceeded)
	})
})

// Each page is decoded into a fresh list. JSON decoding into a reused list reuses its items
// and the maps inside them, which would overwrite what earlier pages collected.
var _ = It("ListSpokePagesKeepsEarlierPages", func() {
	t := GinkgoT()
	pages := []string{
		`{"metadata":{"continue":"next"},"items":[{"metadata":{"name":"a"},"usage":{"cpu":"100m","memory":"1Gi"}}]}`,
		`{"metadata":{},"items":[{"metadata":{"name":"b"},"usage":{"cpu":"900m","memory":"9Gi"}}]}`,
	}
	served := 0
	r := newTestReconciler(t)
	r.SpokeReader = interceptor.NewClient(spokeWith(t), interceptor.Funcs{
		List: func(_ context.Context, _ client.WithWatch, list client.ObjectList, _ ...client.ListOption) error {
			defer func() { served++ }()
			return json.Unmarshal([]byte(pages[served]), list)
		},
	})
	var got []metricsv1beta1.NodeMetrics
	err := r.listSpokePages(context.Background(), time.Second,
		func() client.ObjectList { return &metricsv1beta1.NodeMetricsList{} },
		func(page client.ObjectList) { got = append(got, page.(*metricsv1beta1.NodeMetricsList).Items...) })
	if err != nil {
		t.Fatalf("listSpokePages: %v", err)
	}
	if len(got) != 2 || got[0].Name != "a" || got[0].Usage.Cpu().String() != "100m" {
		t.Fatalf("collected %s, want page one's item a with 100m kept", toJSON(got))
	}
})

// A spoke over the page bound reports InventoryTooLarge, naming the bound, and is not read
// again before the inventory interval; every inventory pass has one deadline.
var _ = It("ReconcileSpacesInventoryTooLarge", func() {
	t := GinkgoT()
	sc := connectableSpoke("spoke-huge")
	r := connectedReconciler(t, sc)
	reads := 0
	r.discoverFn = func(ctx context.Context, sc *v1beta1.SpokeCluster, _ *credential.Materialized, _ time.Duration) (*v1beta1.SpokeClusterInfo, error) {
		reads++
		if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > inventoryPassTimeout {
			t.Errorf("inventory pass deadline %v (set %v), want at most %s", deadline, ok, inventoryPassTimeout)
		}
		return nil, inventoryReadFailed(sc, "running pods", errTooManyPages)
	}

	for pass := 1; pass <= 3; pass++ {
		if _, err := reconcileOnce(t, r, sc); err != nil {
			t.Fatalf("pass %d: %v", pass, err)
		}
	}
	if reads != 1 {
		t.Errorf("inventory read %d times in three passes, want 1", reads)
	}
	latest := readSpoke(t, r, sc)
	wantCondition(t, latest, v1beta1.SpokeClusterConditionInfoSynced, metav1.ConditionFalse, reasonInventoryTooLarge)
	cond := meta.FindStatusCondition(latest.Status.Conditions, v1beta1.SpokeClusterConditionInfoSynced)
	if want := `spoke "spoke-huge" has more than 100000 running pods`; !strings.Contains(cond.Message, want) {
		t.Errorf("message = %q, want it to contain %q", cond.Message, want)
	}
})

// A failed probe does not end a ClusterIDChanged report: the next pass whose inventory read
// fails still reports it.
var _ = It("ReconcileKeepsClusterIDChangedAcrossAFailedProbe", func() {
	t := GinkgoT()
	sc := connectableSpoke("spoke-moved-flaky")
	r := connectedReconciler(t, sc)
	r.inventoryInterval = 0
	var discoverErr, probeErr error
	clusterID := "cluster-a"
	r.discoverFn = func(context.Context, *v1beta1.SpokeCluster, *credential.Materialized, time.Duration) (*v1beta1.SpokeClusterInfo, error) {
		if discoverErr != nil {
			return nil, discoverErr
		}
		return &v1beta1.SpokeClusterInfo{ClusterID: clusterID}, nil
	}
	r.probeFn = func(context.Context, *v1beta1.SpokeCluster) (time.Duration, error) {
		return time.Millisecond, probeErr
	}
	pass := func(what string) *v1beta1.SpokeCluster {
		if _, err := reconcileOnce(t, r, sc); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		return readSpoke(t, r, sc)
	}
	pass("first read")
	clusterID = "cluster-b"
	wantCondition(t, pass("read that sees the change"), v1beta1.SpokeClusterConditionConnected, metav1.ConditionFalse, reasonClusterIDChanged)

	probeErr = context.DeadlineExceeded
	wantCondition(t, pass("failed probe"), v1beta1.SpokeClusterConditionConnected, metav1.ConditionFalse, reasonProbeFailed)

	probeErr, discoverErr = nil, errors.New("connection reset")
	latest := pass("good probe, failed read")
	wantCondition(t, latest, v1beta1.SpokeClusterConditionConnected, metav1.ConditionFalse, reasonClusterIDChanged)
	if latest.Status.Connection != v1beta1.ConnectionStateDisconnected {
		t.Errorf("connection = %q, want Disconnected", latest.Status.Connection)
	}

	discoverErr, clusterID = nil, "cluster-a"
	latest = pass("read that shows the original cluster")
	wantCondition(t, latest, v1beta1.SpokeClusterConditionConnected, metav1.ConditionTrue, reasonProbeSucceeded)
	wantCondition(t, latest, v1beta1.SpokeClusterConditionInfoSynced, metav1.ConditionTrue, reasonDiscoveryOK)
})
