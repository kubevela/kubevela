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

	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
)

// configMapRefIndex indexes SpokeClusters by the "namespace/name" of every ConfigMap their
// credentialProvider configFrom refers to.
//
// Only ConfigMaps are watched, and only their metadata. Referenced Secrets are not
// watched: the manager caches Secrets in the gateway namespace only, and a cluster-wide
// Secret watch would undo that. A referenced Secret is read uncached on every pass, so a
// change to it is picked up at the next probe interval.
const configMapRefIndex = "spec.credential.credentialProvider.configFrom.configMapRef"

func configMapRefIndexKeys(obj client.Object) []string {
	sc, ok := obj.(*v1beta1.SpokeCluster)
	if !ok || sc.Spec.Credential.Type != v1beta1.CredentialTypeCredentialProvider || sc.Spec.Credential.CredentialProvider == nil {
		return nil
	}
	var keys []string
	for _, src := range sc.Spec.Credential.CredentialProvider.ConfigFrom {
		if src.ConfigMapRef != nil {
			keys = append(keys, sc.Namespace+"/"+src.ConfigMapRef.Name)
		}
	}
	return keys
}

// mapConfigMap enqueues every SpokeCluster whose configFrom refers to the ConfigMap.
func (r *Reconciler) mapConfigMap(ctx context.Context, obj client.Object) []reconcile.Request {
	list := &v1beta1.SpokeClusterList{}
	if err := r.List(ctx, list, client.MatchingFields{configMapRefIndex: obj.GetNamespace() + "/" + obj.GetName()}); err != nil {
		klog.ErrorS(err, "failed to list SpokeClusters for configFrom ConfigMap", "configMap", klog.KObj(obj))
		return nil
	}
	reqs := make([]reconcile.Request, 0, len(list.Items))
	for i := range list.Items {
		reqs = append(reqs, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(&list.Items[i])})
	}
	return reqs
}
