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
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/oam-dev/cluster-gateway/pkg/generated/clientset/versioned"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"
	"k8s.io/klog/v2"
	metricsv1beta1 "k8s.io/metrics/pkg/apis/metrics/v1beta1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/multicluster"
	"github.com/oam-dev/kubevela/pkg/spokecluster/credential"
	"github.com/oam-dev/kubevela/pkg/utils"
)

// regionUnknown is what status.clusterInfo.region carries when no node names a region. Local distributions such as k3d and kind have no region at all,
// and an explicit N/A distinguishes "asked, there is none" from a field nobody populated.
const regionUnknown = "N/A"

// Reasons the inventory reports. MetricsUnavailable, InventoryForbidden and
// InventoryTooLarge are set on InfoSynced; ClusterIDChanged on Connected.
const (
	reasonMetricsUnavailable = "MetricsUnavailable"
	reasonInventoryForbidden = "InventoryForbidden"
	reasonInventoryTooLarge  = "InventoryTooLarge"
	reasonClusterIDChanged   = "ClusterIDChanged"
)

// Every list the inventory makes on a spoke is paged: inventoryPageSize items a page, at
// most maxInventoryPages pages, so one read of a very large spoke is bounded in requests and
// in memory.
const (
	inventoryPageSize = 500
	maxInventoryPages = 200
)

// inventoryPassTimeout bounds one whole inventory read, on top of the probe timeout that
// bounds each request in it.
const inventoryPassTimeout = time.Minute

// These package variables keep the gateway reads replaceable in unit tests. Production
// uses the multicluster implementations by default.
var (
	getVersionInfoFromCluster = multicluster.GetVersionInfoFromCluster
	countRunningPods          = runningPodCount
	getGatewayEndpoint        = gatewayEndpoint
)

// gatewayEndpoint reads the endpoint cluster-gateway holds for a spoke from its
// ClusterGateway object. It returns an empty string, not an error, when the object carries
// no constant endpoint.
func gatewayEndpoint(ctx context.Context, clusterName string, cfg *rest.Config) (string, error) {
	clientset, err := versioned.NewForConfig(cfg)
	if err != nil {
		return "", err
	}
	gateway, err := clientset.ClusterV1alpha1().ClusterGateways().Get(ctx, clusterName, metav1.GetOptions{})
	if err != nil {
		return "", err
	}
	if gateway.Spec.Access.Endpoint == nil || gateway.Spec.Access.Endpoint.Const == nil {
		return "", nil
	}
	return gateway.Spec.Access.Endpoint.Const.Address, nil
}

// lastKnownEndpoint is the endpoint already in status, but only when status was written
// for the spec the object has now. A SpokeCluster whose credential was just changed, from
// a kubeconfig to a provider or from one provider config to another, may now point at a
// different cluster, and the endpoint in status belongs to the old one. Reporting nothing
// is right until the new one is known.
//
// Any spec change moves metadata.generation, so comparing it with observedGeneration
// covers every such change without having to say which fields matter.
func lastKnownEndpoint(sc *v1beta1.SpokeCluster) string {
	if sc.Status.ClusterInfo == nil || sc.Status.ObservedGeneration != sc.Generation {
		return ""
	}
	return sc.Status.ClusterInfo.APIServerEndpoint
}

// discover collects the spoke's inventory for status.clusterInfo. It runs only after a
// successful probe, so every read uses the cluster-gateway path that was just verified, with
// the same hub identity.
//
// Every field but the endpoint is read from the spoke API server; no cloud API takes part.
// A failed read returns no info, so the caller keeps the previous clusterInfo rather than
// blanking it. The one exception is node metrics: without them the info is still returned,
// with an inventoryError that reports MetricsUnavailable, because metrics-server missing on
// a spoke must not hide its nodes.
func (r *Reconciler) discover(ctx context.Context, sc *v1beta1.SpokeCluster, m *credential.Materialized, latency time.Duration) (*v1beta1.SpokeClusterInfo, error) {
	info := &v1beta1.SpokeClusterInfo{
		LatencyMillis: latency.Milliseconds(),
	}

	// Own copy of the hub config, for the same reason the probe takes one: the raw-API
	// helper mutates what it is given and nils the fields afterwards.
	cfg := rest.CopyConfig(r.Config)

	if m != nil {
		info.APIServerEndpoint = m.Endpoint
	} else {
		// A provider spoke: nothing was materialized here, so the endpoint is not known
		// locally. cluster-gateway shows the endpoint it holds on the ClusterGateway
		// object once a request has gone through, which the probe just made happen.
		// Best effort: a gateway that does not show it, or a missing get permission,
		// does not fail discovery over a display field.
		endpoint, err := getGatewayEndpoint(ctx, sc.Name, rest.CopyConfig(r.Config))
		if err != nil {
			klog.V(4).InfoS("Could not read the spoke endpoint from the ClusterGateway object",
				"spokecluster", klog.KObj(sc), "err", err)
		}
		if endpoint == "" {
			endpoint = lastKnownEndpoint(sc)
		}
		info.APIServerEndpoint = endpoint
	}

	// Every spoke read below has the probe timeout as its deadline, so a spoke that stalls
	// after a good probe cannot hold a worker.
	timeout := probeTimeout(sc)
	versionCtx, cancel := context.WithTimeout(ctx, timeout)
	version, err := getVersionInfoFromCluster(versionCtx, sc.Name, cfg)
	cancel()
	if err != nil {
		return nil, inventoryReadFailed(sc, "/version", err)
	}
	info.KubernetesVersion = version.GitVersion

	// SpokeReader, not Client: see the field comment. Reading through the hub's cached
	// client returns the hub's own objects under a spoke's name.
	spokeCtx := multicluster.ContextWithClusterName(ctx, sc.Name)
	kubeSystem := &corev1.Namespace{}
	getCtx, cancel := context.WithTimeout(spokeCtx, timeout)
	err = r.SpokeReader.Get(getCtx, client.ObjectKey{Name: metav1.NamespaceSystem}, kubeSystem)
	cancel()
	if err != nil {
		return nil, inventoryReadFailed(sc, "namespace kube-system", err)
	}
	info.ClusterID = string(kubeSystem.UID)

	nodes := &corev1.NodeList{}
	if err := r.listSpokePages(spokeCtx, timeout, func() client.ObjectList { return &corev1.NodeList{} }, func(page client.ObjectList) {
		nodes.Items = append(nodes.Items, page.(*corev1.NodeList).Items...)
	}); err != nil {
		return nil, inventoryReadFailed(sc, "nodes", err)
	}
	// The pod count pages through the gateway's REST client; Timeout bounds each request.
	podCfg := rest.CopyConfig(r.Config)
	podCfg.Timeout = timeout
	running, err := countRunningPods(ctx, sc.Name, podCfg)
	if err != nil {
		return nil, inventoryReadFailed(sc, "running pods", err)
	}

	info.Platform = inferPlatform(nodes)
	info.Region = inferRegion(nodes)
	if info.Region == "" {
		info.Region = regionUnknown
	}
	cpuAllocatable, memoryAllocatable := summarizeNodes(info, nodes.Items)
	info.Pods.Running = running

	usage := &metricsv1beta1.NodeMetricsList{}
	if err := r.listSpokePages(spokeCtx, timeout, func() client.ObjectList { return &metricsv1beta1.NodeMetricsList{} }, func(page client.ObjectList) {
		usage.Items = append(usage.Items, page.(*metricsv1beta1.NodeMetricsList).Items...)
	}); err != nil {
		return info, &inventoryError{reason: reasonMetricsUnavailable, err: fmt.Errorf(
			"CPU and memory usage of spoke %q are not reported: metrics.k8s.io did not answer, and metrics-server is required on every spoke: %w",
			sc.Name, err)}
	}
	var cpuUsage, memoryUsage resource.Quantity
	for i := range usage.Items {
		cpuUsage.Add(*usage.Items[i].Usage.Cpu())
		memoryUsage.Add(*usage.Items[i].Usage.Memory())
	}
	info.CPU.Usage = resource.NewMilliQuantity(cpuUsage.MilliValue(), resource.DecimalSI).String()
	info.CPU.UsagePercent = percentOf(cpuUsage.MilliValue(), cpuAllocatable.MilliValue())
	info.Memory.Usage = utils.HumanizeMemory(memoryUsage)
	info.Memory.UsagePercent = percentOf(memoryUsage.Value(), memoryAllocatable.Value())

	return info, nil
}

// listSpokePages lists a spoke resource page by page into collect, with a deadline per
// page. newPage gives the list each page is decoded into.
func (r *Reconciler) listSpokePages(ctx context.Context, timeout time.Duration, newPage func() client.ObjectList, collect func(client.ObjectList)) error {
	next := ""
	for range maxInventoryPages {
		page := newPage()
		pageCtx, cancel := context.WithTimeout(ctx, timeout)
		err := r.SpokeReader.List(pageCtx, page, client.Limit(inventoryPageSize), client.Continue(next))
		cancel()
		if err != nil {
			return err
		}
		collect(page)
		if next = page.GetContinue(); next == "" {
			return nil
		}
	}
	return errTooManyPages
}

// errTooManyPages ends a list that did not finish within maxInventoryPages pages.
// inventoryReadFailed turns it into InventoryTooLarge.
var errTooManyPages = errors.New("too many pages")

// summarizeNodes fills the node, CPU, memory and pod-slot parts of info from the node list,
// and returns the allocatable CPU and memory that usage is measured against.
func summarizeNodes(info *v1beta1.SpokeClusterInfo, nodes []corev1.Node) (cpuAllocatable, memoryAllocatable resource.Quantity) {
	summary := &v1beta1.SpokeNodesInfo{Total: len(nodes)}
	var cpuCapacity, memoryCapacity, podAllocatable resource.Quantity
	for i := range nodes {
		node := &nodes[i]
		for _, cond := range node.Status.Conditions {
			if cond.Type == corev1.NodeReady && cond.Status == corev1.ConditionTrue {
				summary.Ready++
			}
		}
		if zone := node.Labels[corev1.LabelTopologyZone]; zone != "" {
			summary.ByZone = countInto(summary.ByZone, zone)
		}
		nodeInfo := node.Status.NodeInfo
		summary.ByOSArch = countInto(summary.ByOSArch, nodeInfo.OperatingSystem+"/"+nodeInfo.Architecture)
		summary.KubeletVersions = countInto(summary.KubeletVersions, nodeInfo.KubeletVersion)
		summary.ContainerRuntimes = countInto(summary.ContainerRuntimes, nodeInfo.ContainerRuntimeVersion)
		cpuCapacity.Add(*node.Status.Capacity.Cpu())
		memoryCapacity.Add(*node.Status.Capacity.Memory())
		cpuAllocatable.Add(*node.Status.Allocatable.Cpu())
		memoryAllocatable.Add(*node.Status.Allocatable.Memory())
		podAllocatable.Add(*node.Status.Allocatable.Pods())
	}
	info.Nodes = summary
	info.CPU = &v1beta1.SpokeResourceInfo{Capacity: cpuCapacity.String(), Allocatable: cpuAllocatable.String()}
	info.Memory = &v1beta1.SpokeResourceInfo{
		Capacity:    utils.HumanizeMemory(memoryCapacity),
		Allocatable: utils.HumanizeMemory(memoryAllocatable),
	}
	info.Pods = &v1beta1.SpokePodsInfo{Allocatable: int(podAllocatable.Value())}
	return cpuAllocatable, memoryAllocatable
}

func countInto(counts map[string]int, key string) map[string]int {
	if counts == nil {
		counts = map[string]int{}
	}
	counts[key]++
	return counts
}

// percentOf is usage as a whole percentage of allocatable, or nil when nothing is
// allocatable and the ratio means nothing.
func percentOf(usage, allocatable int64) *int {
	if allocatable <= 0 {
		return nil
	}
	return ptr.To(int(usage * 100 / allocatable))
}

// runningPodCount counts the spoke's pods in phase Running through the cluster-gateway
// proxy. It lists them as metadata only and in pages, at most maxInventoryPages of them: on
// a large spoke this is the most expensive read of the inventory, and it runs once per
// inventory interval. cfg.Timeout, when set, bounds each page.
func runningPodCount(ctx context.Context, clusterName string, cfg *rest.Config) (int, error) {
	clientset, err := versioned.NewForConfig(cfg)
	if err != nil {
		return 0, err
	}
	running, next := 0, ""
	for range maxInventoryPages {
		req := clientset.ClusterV1alpha1().ClusterGateways().RESTClient(clusterName).Get().
			AbsPath("/api/v1/pods").
			Param("fieldSelector", "status.phase=Running").
			Param("limit", strconv.Itoa(inventoryPageSize)).
			SetHeader("Accept", "application/json;as=PartialObjectMetadataList;g=meta.k8s.io;v=v1")
		if next != "" {
			req = req.Param("continue", next)
		}
		// Error before Raw, as in requestThroughGateway: only Error decodes a Status body, which
		// is what lets a 403 be reported as InventoryForbidden.
		result := req.Do(ctx)
		if err := result.Error(); err != nil {
			return 0, err
		}
		raw, err := result.Raw()
		if err != nil {
			return 0, err
		}
		page := &metav1.PartialObjectMetadataList{}
		if err := json.Unmarshal(raw, page); err != nil {
			return 0, fmt.Errorf("failed to decode the pod list: %w", err)
		}
		running += len(page.Items)
		if page.Continue == "" {
			return running, nil
		}
		next = page.Continue
	}
	return 0, errTooManyPages
}

// inventoryError is a discovery failure with its own InfoSynced reason. Any other error
// reports DiscoveryFailed.
type inventoryError struct {
	reason string
	err    error
}

func (e *inventoryError) Error() string { return e.err.Error() }

func (e *inventoryError) Unwrap() error { return e.err }

// inventoryReadFailed names the spoke and what could not be read. A read the spoke refused
// reports InventoryForbidden: the hub identity lacks RBAC on the spoke, which a retry does
// not fix.
func inventoryReadFailed(sc *v1beta1.SpokeCluster, what string, err error) error {
	if errors.Is(err, errTooManyPages) {
		return &inventoryError{reason: reasonInventoryTooLarge, err: fmt.Errorf(
			"spoke %q has more than %d %s; the inventory does not count past that",
			sc.Name, maxInventoryPages*inventoryPageSize, what)}
	}
	err = fmt.Errorf("failed to read %s on spoke %q: %w", what, sc.Name, err)
	if apierrors.IsForbidden(err) {
		return &inventoryError{reason: reasonInventoryForbidden, err: err}
	}
	return err
}

// syncInventory refreshes status.clusterInfo after a successful probe, at most once per
// inventory interval. It never fails the pass: inventory is not connectivity, so a spoke
// that answers the probe but refuses a node list is still connected.
//
// lastSyncedTime is what spaces the passes, so it is written with the rest of status each
// time the inventory is read. A failed read does not stamp it and is retried on the next
// probe pass.
//
// A ClusterIDChanged report outlives a pass that does not read the inventory and one whose
// read fails: the probe that just succeeded says nothing about which cluster answered.
func (r *Reconciler) syncInventory(ctx context.Context, sc *v1beta1.SpokeCluster, status *v1beta1.SpokeClusterStatus, m *credential.Materialized, latency time.Duration) {
	changed := clusterIDChangedReport(sc)
	keepChanged := func() {
		if changed != nil {
			setClusterIDChanged(status, changed.Message, changed.LastTransitionTime)
		}
	}
	if !r.inventoryDue(sc, status) {
		if status.ClusterInfo != nil {
			status.ClusterInfo.LatencyMillis = latency.Milliseconds()
		}
		keepChanged()
		return
	}
	r.inventoryReadAt.Store(client.ObjectKeyFromObject(sc), time.Now())
	passCtx, cancel := context.WithTimeout(ctx, inventoryPassTimeout)
	info, err := r.discoverSpoke(passCtx, sc, m, latency)
	cancel()
	if info == nil && changed != nil {
		// The read that failed says nothing about which cluster answers. InfoSynced keeps
		// the ClusterIDChanged report rather than the failure, so it is not lost.
		keepChanged()
		klog.InfoS("Inventory read failed while the cluster ID is reported changed", "spokecluster", klog.KObj(sc), "err", err)
		return
	}
	if info != nil {
		if prev := status.ClusterInfo; prev != nil && prev.ClusterID != "" && info.ClusterID != prev.ClusterID {
			markClusterIDChanged(sc, status, prev.ClusterID, info.ClusterID)
			return
		}
		syncedAt := metav1.Now()
		info.LastSyncedTime = &syncedAt
		status.ClusterInfo = info
		observeInventory(sc, info)
	}
	if err != nil {
		reason := reasonDiscoveryFailed
		var invErr *inventoryError
		if errors.As(err, &invErr) {
			reason = invErr.reason
		}
		setCondition(status, v1beta1.SpokeClusterConditionInfoSynced, metav1.ConditionFalse, reason, err.Error())
		// A 401 here means the credential was rejected after the probe succeeded. Drop the
		// cache so the next pass re-reads the source; leave 403 alone, because a re-read
		// cannot fix missing RBAC on the spoke.
		if apierrors.IsUnauthorized(err) {
			r.credentials.Invalidate(client.ObjectKeyFromObject(sc))
		}
		return
	}
	setCondition(status, v1beta1.SpokeClusterConditionInfoSynced, metav1.ConditionTrue, reasonDiscoveryOK,
		"cluster inventory refreshed")
}

// inventoryDue reports whether this pass reads the inventory. While ClusterIDChanged,
// InventoryForbidden or InventoryTooLarge stands for the current spec, reads are spaced by the last attempt,
// because lastSyncedTime does not move while they stand; neither clears on a retry sooner
// than that. Otherwise the inventory is read when there is none yet, when it has no cluster
// ID to compare against, and when the interval has passed since the last successful read.
func (r *Reconciler) inventoryDue(sc *v1beta1.SpokeCluster, status *v1beta1.SpokeClusterStatus) bool {
	if clusterIDChangedReport(sc) != nil ||
		standingCondition(sc, v1beta1.SpokeClusterConditionInfoSynced, reasonInventoryForbidden) != nil ||
		standingCondition(sc, v1beta1.SpokeClusterConditionInfoSynced, reasonInventoryTooLarge) != nil {
		last, ok := r.inventoryReadAt.Load(client.ObjectKeyFromObject(sc))
		return !ok || time.Since(last.(time.Time)) >= r.inventoryInterval
	}
	info := status.ClusterInfo
	if info == nil || info.ClusterID == "" || info.LastSyncedTime == nil {
		return true
	}
	return time.Since(info.LastSyncedTime.Time) >= r.inventoryInterval
}

// standingCondition is the condition of condType in the stored status when its reason is
// reason and the spec has not changed since it was written, nil otherwise. A spec change
// ends every such report.
func standingCondition(sc *v1beta1.SpokeCluster, condType, reason string) *metav1.Condition {
	if sc.Status.ObservedGeneration != sc.Generation {
		return nil
	}
	if cond := meta.FindStatusCondition(sc.Status.Conditions, condType); cond != nil && cond.Reason == reason {
		return cond
	}
	return nil
}

// markClusterIDChanged reports that the endpoint now reaches a different cluster, on
// Connected and on InfoSynced. The previous clusterInfo, and so the expected cluster ID, is
// kept: the report stays until the spec changes (see forgetClusterIDOnSpecChange) or a read
// shows the old cluster again. InfoSynced is what carries it across a pass whose probe
// fails, because that pass rewrites Connected and leaves InfoSynced alone. The transition
// time of an existing report is kept too, so re-reporting it is not a status write.
func markClusterIDChanged(sc *v1beta1.SpokeCluster, status *v1beta1.SpokeClusterStatus, want, got string) {
	var since metav1.Time
	if prev := clusterIDChangedReport(sc); prev != nil {
		since = prev.LastTransitionTime
	}
	setClusterIDChanged(status, fmt.Sprintf("spoke %q answered as cluster %s, not %s: its endpoint now reaches a different cluster. "+
		"Change the SpokeCluster spec to accept the new cluster", sc.Name, got, want), since)
	klog.InfoS("Spoke cluster ID changed", "spokecluster", klog.KObj(sc), "previous", want, "current", got)
}

// setClusterIDChanged writes the ClusterIDChanged report on Connected and InfoSynced. A
// zero since lets the condition take the current time.
func setClusterIDChanged(status *v1beta1.SpokeClusterStatus, message string, since metav1.Time) {
	for _, condType := range []string{v1beta1.SpokeClusterConditionConnected, v1beta1.SpokeClusterConditionInfoSynced} {
		meta.SetStatusCondition(&status.Conditions, metav1.Condition{
			Type: condType, Status: metav1.ConditionFalse, Reason: reasonClusterIDChanged,
			Message: message, LastTransitionTime: since,
		})
	}
	status.Connection = v1beta1.ConnectionStateDisconnected
}

// clusterIDChangedReport is the standing ClusterIDChanged report of the stored status:
// on InfoSynced, which a failed probe does not touch, or on Connected as written before
// InfoSynced carried it.
func clusterIDChangedReport(sc *v1beta1.SpokeCluster) *metav1.Condition {
	if cond := standingCondition(sc, v1beta1.SpokeClusterConditionInfoSynced, reasonClusterIDChanged); cond != nil {
		return cond
	}
	return standingCondition(sc, v1beta1.SpokeClusterConditionConnected, reasonClusterIDChanged)
}

// forgetClusterIDOnSpecChange drops the recorded cluster ID when the spec changed since
// status was written. A changed spec, such as a new credential, may point at another
// cluster on purpose, so the next inventory is taken as the new reference rather than
// reported as ClusterIDChanged. It runs on every pass, before anything can write status,
// because a pass that fails before discovery still records the new observedGeneration.
func forgetClusterIDOnSpecChange(sc *v1beta1.SpokeCluster, status *v1beta1.SpokeClusterStatus) {
	if status.ClusterInfo != nil && sc.Status.ObservedGeneration != sc.Generation {
		status.ClusterInfo.ClusterID = ""
	}
}

// inferPlatform checks nodes in order and returns the first platform signal. Provider
// labels take precedence over distribution metadata on the same node.
func inferPlatform(nodes *corev1.NodeList) string {
	if nodes == nil {
		return ""
	}
	for i := range nodes.Items {
		node := &nodes.Items[i]
		switch {
		case hasLabelPrefix(node.Labels, "eks.amazonaws.com/"):
			return "eks"
		case hasLabelPrefix(node.Labels, "cloud.google.com/gke-"):
			return "gke"
		case hasLabelPrefix(node.Labels, "kubernetes.azure.com/"):
			return "aks"
		case node.Labels[corev1.LabelInstanceTypeStable] == "k3s":
			return "k3s"
		case strings.HasPrefix(node.Status.NodeInfo.OSImage, "K3s"):
			return "k3s"
		// kind sets spec.providerID to kind://<provider>/<cluster>/<node>. The node name is
		// not a signal: any name can contain "kind".
		case strings.HasPrefix(node.Spec.ProviderID, "kind://"):
			return "kind"
		}
	}
	return ""
}

func hasLabelPrefix(labels map[string]string, prefix string) bool {
	for key := range labels {
		if strings.HasPrefix(key, prefix) {
			return true
		}
	}
	return false
}

// inferRegion returns the first non-empty stable region label in node order.
func inferRegion(nodes *corev1.NodeList) string {
	if nodes == nil {
		return ""
	}
	for i := range nodes.Items {
		if region := nodes.Items[i].Labels[corev1.LabelTopologyRegion]; region != "" {
			return region
		}
	}
	return ""
}
