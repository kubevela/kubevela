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
// credentialProvider configFrom refers to. Every ConfigMap on the hub is watched, as
// metadata only.
const configMapRefIndex = "spec.credential.credentialProvider.configFrom.configMapRef"

// configSecretRefIndex indexes SpokeClusters by the "namespace/name" of every Secret their
// credentialProvider configFrom refers to.
//
// The Secret watch sees only the gateway namespace: the manager caches Secrets there and
// nowhere else (RBAC-01), and watching tenant namespaces would need list and watch on
// their Secrets. So a change to a referenced Secret requeues its SpokeClusters at once
// when they live in the gateway namespace. In any other namespace the Secret is read
// uncached on every pass, and a change is picked up at the next probe interval.
const configSecretRefIndex = "spec.credential.credentialProvider.configFrom.secretRef"

func configMapRefIndexKeys(obj client.Object) []string {
	return configFromIndexKeys(obj, func(src v1beta1.ConfigSource) *v1beta1.ConfigKeyRef { return src.ConfigMapRef })
}

func configSecretRefIndexKeys(obj client.Object) []string {
	return configFromIndexKeys(obj, func(src v1beta1.ConfigSource) *v1beta1.ConfigKeyRef { return src.SecretRef })
}

// configFromIndexKeys returns "namespace/name" for every configFrom item of a provider spoke
// that ref picks. A configFrom item always refers to the SpokeCluster's own namespace.
func configFromIndexKeys(obj client.Object, ref func(v1beta1.ConfigSource) *v1beta1.ConfigKeyRef) []string {
	sc, ok := obj.(*v1beta1.SpokeCluster)
	if !ok || sc.Spec.Credential.Type != v1beta1.CredentialTypeCredentialProvider || sc.Spec.Credential.CredentialProvider == nil {
		return nil
	}
	var keys []string
	for _, src := range sc.Spec.Credential.CredentialProvider.ConfigFrom {
		if r := ref(src); r != nil {
			keys = append(keys, sc.Namespace+"/"+r.Name)
		}
	}
	return keys
}

// mapConfigMap enqueues every SpokeCluster whose configFrom refers to the ConfigMap.
func (r *Reconciler) mapConfigMap(ctx context.Context, obj client.Object) []reconcile.Request {
	return r.mapConfigFrom(ctx, configMapRefIndex, obj)
}

// mapConfigFromSecret enqueues every SpokeCluster whose configFrom refers to the Secret.
func (r *Reconciler) mapConfigFromSecret(ctx context.Context, obj client.Object) []reconcile.Request {
	return r.mapConfigFrom(ctx, configSecretRefIndex, obj)
}

func (r *Reconciler) mapConfigFrom(ctx context.Context, index string, obj client.Object) []reconcile.Request {
	list := &v1beta1.SpokeClusterList{}
	if err := r.List(ctx, list, client.MatchingFields{index: obj.GetNamespace() + "/" + obj.GetName()}); err != nil {
		klog.ErrorS(err, "failed to list SpokeClusters for a configFrom object", "index", index, "object", klog.KObj(obj))
		return nil
	}
	reqs := make([]reconcile.Request, 0, len(list.Items))
	for i := range list.Items {
		reqs = append(reqs, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(&list.Items[i])})
	}
	return reqs
}

// mapSourceSecret enqueues the SpokeClusters that read the Secret: as their kubeconfig
// source, or through a configFrom secretRef. Each SpokeCluster is enqueued once.
func (r *Reconciler) mapSourceSecret(ctx context.Context, obj client.Object) []reconcile.Request {
	reqs := r.mapKubeconfigSecret(ctx, obj)
	seen := make(map[reconcile.Request]bool, len(reqs))
	for _, req := range reqs {
		seen[req] = true
	}
	for _, req := range r.mapConfigFromSecret(ctx, obj) {
		if !seen[req] {
			seen[req] = true
			reqs = append(reqs, req)
		}
	}
	return reqs
}
