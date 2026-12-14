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

package appfile

import (
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/apis/types"
)

// ReadsReferredObjectsLive reports an Application that copies whatever its referred objects
// hold now rather than what they held at a revision: a config distribution. Its revisions
// record referred Secrets by name only, and replaying one reads every referred object again.
// Any other Application replays what its revision recorded, which is what rollback restores.
func ReadsReferredObjectsLive(app *v1beta1.Application) bool {
	return app != nil && app.GetLabels()[types.LabelConfigCatalog] == types.CatalogConfigDistribution
}

// ReferredObjectsForRevision returns what app's revision records of the objects it refers to:
// Secrets reduced to their kind, name and namespace when app reads them live, and every
// object as it is otherwise.
func ReferredObjectsForRevision(app *v1beta1.Application, objs []*unstructured.Unstructured) []*unstructured.Unstructured {
	if !ReadsReferredObjectsLive(app) {
		return objs
	}
	recorded := make([]*unstructured.Unstructured, 0, len(objs))
	for _, obj := range objs {
		if obj.GroupVersionKind() != corev1.SchemeGroupVersion.WithKind("Secret") {
			recorded = append(recorded, obj)
			continue
		}
		ref := &unstructured.Unstructured{}
		ref.SetGroupVersionKind(obj.GroupVersionKind())
		ref.SetNamespace(obj.GetNamespace())
		ref.SetName(obj.GetName())
		recorded = append(recorded, ref)
	}
	return recorded
}
