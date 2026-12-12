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

package renderscope

import (
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// TargetOf describes a get or write of obj on cluster. cli tells namespaced
// types from cluster-scoped ones; when it cannot (an unknown type, or no
// client), the target is marked Unmapped and the type counts as namespaced if
// obj names a namespace, so the namespace rule still applies to it.
func TargetOf(cli client.Client, cluster string, obj *unstructured.Unstructured) Target {
	if obj == nil {
		obj = &unstructured.Unstructured{}
	}
	ok, unmapped := namespaced(cli, obj, obj.GetNamespace())
	return Target{
		Cluster:    cluster,
		Namespace:  obj.GetNamespace(),
		Name:       obj.GetName(),
		GroupKind:  obj.GroupVersionKind().GroupKind(),
		Namespaced: ok,
		Unmapped:   unmapped,
	}
}

// ListTargetOf describes a list of the type of obj in namespace (empty for
// every namespace) on cluster.
func ListTargetOf(cli client.Client, cluster string, obj *unstructured.Unstructured, namespace string) Target {
	if obj == nil {
		obj = &unstructured.Unstructured{}
	}
	ok, unmapped := namespaced(cli, obj, namespace)
	return Target{
		Cluster:    cluster,
		Namespace:  namespace,
		GroupKind:  obj.GroupVersionKind().GroupKind(),
		Namespaced: ok,
		Unmapped:   unmapped,
		List:       true,
	}
}

// namespaced reports whether the type of obj is namespaced, and whether cli
// could not tell (no client, or a type it cannot map), in which case the
// answer is whether namespace is set.
func namespaced(cli client.Client, obj *unstructured.Unstructured, namespace string) (ok, unmapped bool) {
	if cli != nil {
		if ok, err := cli.IsObjectNamespaced(obj); err == nil {
			return ok, false
		}
	}
	return namespace != "", true
}
