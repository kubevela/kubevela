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
	"strings"
	"time"

	"github.com/oam-dev/cluster-gateway/pkg/generated/clientset/versioned"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
)

// maxCloudIssues is the most issues status.cloud holds, as the CRD allows.
const maxCloudIssues = 20

// getGatewayCloud is a test seam over gatewayCloud.
var getGatewayCloud = gatewayCloud

// gatewayCloudObject is the part of a ClusterGateway object that holds the cloud status.
// The cluster-gateway Go module pinned in go.mod predates status.cloud, so its typed
// client drops the field; the object is read raw and decoded here instead.
type gatewayCloudObject struct {
	Status struct {
		Cloud *struct {
			Phase      string       `json:"phase"`
			Version    string       `json:"version,omitempty"`
			ObservedAt *metav1.Time `json:"observedAt,omitempty"`
			Issues     []struct {
				Code     string `json:"code"`
				Message  string `json:"message"`
				Severity string `json:"severity"`
			} `json:"issues,omitempty"`
		} `json:"cloud,omitempty"`
	} `json:"status"`
}

// gatewayCloud reads the cloud status cluster-gateway shows on a spoke's ClusterGateway
// object. That is the last DescribeCluster answer the gateway holds; reading it calls no
// provider and no cloud API. It returns nil, not an error, when the object shows none.
func gatewayCloud(ctx context.Context, clusterName string, cfg *rest.Config) (*v1beta1.SpokeClusterCloudStatus, error) {
	// Own copy, as everywhere else in this package: the hub config is shared.
	clientset, err := versioned.NewForConfig(rest.CopyConfig(cfg))
	if err != nil {
		return nil, err
	}
	raw, err := clientset.ClusterV1alpha1().RESTClient().Get().
		Resource("clustergateways").Name(clusterName).Do(ctx).Raw()
	if err != nil {
		return nil, err
	}
	obj := &gatewayCloudObject{}
	if err := json.Unmarshal(raw, obj); err != nil {
		return nil, err
	}
	in := obj.Status.Cloud
	if in == nil {
		return nil, nil
	}
	out := &v1beta1.SpokeClusterCloudStatus{
		Phase:      cloudPhase(in.Phase),
		Version:    in.Version,
		ObservedAt: in.ObservedAt,
	}
	for i, issue := range in.Issues {
		if i == maxCloudIssues {
			break
		}
		out.Issues = append(out.Issues, v1beta1.SpokeClusterCloudIssue{
			Code: issue.Code, Message: issue.Message, Severity: cloudIssueSeverity(issue.Severity),
		})
	}
	return out, nil
}

// cloudPhase maps the phase the ClusterGateway object shows onto the values the CRD
// allows. Anything else becomes Unknown, so one unexpected value cannot fail the whole
// status write.
func cloudPhase(phase string) v1beta1.SpokeCloudPhase {
	switch p := v1beta1.SpokeCloudPhase(phase); p {
	case v1beta1.SpokeCloudPhaseReady, v1beta1.SpokeCloudPhaseUpdating, v1beta1.SpokeCloudPhaseDegraded,
		v1beta1.SpokeCloudPhaseUnavailable, v1beta1.SpokeCloudPhaseUnknown:
		return p
	}
	return v1beta1.SpokeCloudPhaseUnknown
}

// cloudIssueSeverity maps an issue severity onto Error or Warning, the values the CRD
// allows. The provider sets it as free text, so the match ignores case; any other value
// is left empty rather than failing the status write.
func cloudIssueSeverity(severity string) string {
	switch {
	case strings.EqualFold(severity, "Error"):
		return "Error"
	case strings.EqualFold(severity, "Warning"):
		return "Warning"
	}
	return ""
}

// syncCloud copies the cloud status of a provider spoke from its ClusterGateway object to
// status.cloud. It runs on every provider pass, whether the probe succeeded or not, because
// the cloud status is most useful when the spoke cannot be reached (an Updating control
// plane, for example). inventoryPass is true when this pass also read the inventory: the
// copy is then made in the same pass. Otherwise, as while the probe fails and no inventory
// pass runs, the reads are spaced by the inventory interval. The status write follows only
// when a value changed (statusNeedsWrite).
//
// A failed read, or an object that shows no cloud status (a cluster-gateway that
// restarted and has not described the spoke yet), keeps what status holds: observedAt
// says how old it is. A spec change is handled before this, by forgetCloudOnSpecChange.
func (r *Reconciler) syncCloud(ctx context.Context, sc *v1beta1.SpokeCluster, status *v1beta1.SpokeClusterStatus, inventoryPass bool) {
	key := client.ObjectKeyFromObject(sc)
	if last, ok := r.cloudReadAt.Load(key); !inventoryPass && ok && time.Since(last.(time.Time)) < r.inventoryInterval {
		return
	}
	r.cloudReadAt.Store(key, time.Now())
	// Bounded like every other read in this package, so a stalled hub API server or
	// cluster-gateway cannot hold the reconcile worker.
	readCtx, cancel := context.WithTimeout(ctx, probeTimeout(sc))
	defer cancel()
	cloud, err := getGatewayCloud(readCtx, sc.Name, r.Config)
	if err != nil {
		klog.V(4).InfoS("Could not read the cloud status from the ClusterGateway object",
			"spokecluster", klog.KObj(sc), "err", err)
		return
	}
	if cloud != nil {
		status.Cloud = cloud
	}
}

// forgetCloudOnSpecChange drops the stored cloud status when the spec changed, since the
// SpokeCluster may now point at another cluster, and forgets the last read time so the
// next syncCloud reads at once. It runs at the top of reconcileConnect: a pass that stops
// before syncCloud (a configFrom that cannot be built, a failed registration) still writes
// the new observedGeneration, and the old cloud status must not survive under it.
func (r *Reconciler) forgetCloudOnSpecChange(sc *v1beta1.SpokeCluster, status *v1beta1.SpokeClusterStatus) {
	if sc.Status.ObservedGeneration != sc.Generation {
		status.Cloud = nil
		r.cloudReadAt.Delete(client.ObjectKeyFromObject(sc))
	}
}
