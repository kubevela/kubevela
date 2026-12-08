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
		Phase:      v1beta1.SpokeCloudPhase(in.Phase),
		Version:    in.Version,
		ObservedAt: in.ObservedAt,
	}
	for i, issue := range in.Issues {
		if i == maxCloudIssues {
			break
		}
		out.Issues = append(out.Issues, v1beta1.SpokeClusterCloudIssue{
			Code: issue.Code, Message: issue.Message, Severity: issue.Severity,
		})
	}
	return out, nil
}

// syncCloud copies the cloud status of a provider spoke from its ClusterGateway object to
// status.cloud. It runs on every provider pass, whether the probe succeeded or not, because
// the cloud status is most useful when the spoke cannot be reached (an Updating control
// plane, for example). inventoryPass is true when this pass also read the inventory: the
// copy is then made in the same pass. Otherwise, as while the probe fails and no inventory
// pass runs, the reads are spaced by the inventory interval. The status write follows only
// when a value changed (statusNeedsWrite).
//
// A spec change may point the SpokeCluster at another cluster, so it drops the stored
// cloud status and reads it again at once. A failed read, or an object that shows no cloud
// status (a cluster-gateway that restarted and has not described the spoke yet), keeps
// what status holds: observedAt says how old it is.
func (r *Reconciler) syncCloud(ctx context.Context, sc *v1beta1.SpokeCluster, status *v1beta1.SpokeClusterStatus, inventoryPass bool) {
	key := client.ObjectKeyFromObject(sc)
	if sc.Status.ObservedGeneration != sc.Generation {
		status.Cloud = nil
	} else if last, ok := r.cloudReadAt.Load(key); !inventoryPass && ok && time.Since(last.(time.Time)) < r.inventoryInterval {
		return
	}
	r.cloudReadAt.Store(key, time.Now())
	cloud, err := getGatewayCloud(ctx, sc.Name, r.Config)
	if err != nil {
		klog.V(4).InfoS("Could not read the cloud status from the ClusterGateway object",
			"spokecluster", klog.KObj(sc), "err", err)
		return
	}
	if cloud != nil {
		status.Cloud = cloud
	}
}
