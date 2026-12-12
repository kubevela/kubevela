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

package resourcekeeper

import (
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/utils/apply"
)

// AppliesOver reports whether the apply-time ownership check would let the keeper apply mr
// over live, the object as read back from the cluster: live is controlled by the Application,
// or a policy that applies to it (take-over, read-only, shared-resource) lets it through, as in
// dispatch. With the pre-dispatch dry run on, this check keeps a refused manifest out of the
// trackers; with it off a manifest is recorded before it is applied, so being recorded does
// not show the Application manages the object. The policies are matched against the manifest
// recorded for mr, as dispatch matched them. When none is stored (apply-once records the
// metadata only), they are matched against rendered, the Application's own manifest for mr
// with the labels dispatch sets, or, when that is nil, against what the record itself says of
// the manifest. They are never matched against live, whose labels are not the Application's
// to vouch for.
func (h *resourceKeeper) AppliesOver(mr v1beta1.ManagedResource, rendered, live *unstructured.Unstructured) bool {
	desired := h.recordedManifestOf(mr)
	if desired == nil && rendered != nil {
		desired = rendered.DeepCopy()
	}
	if desired == nil {
		desired = recordedMetadataOf(mr)
	}
	opts := append(h.policyApplyOptions(desired), apply.MustBeControlledByApp(h.app))
	return apply.CheckApplyOptions(live, desired, opts...) == nil
}

// recordedMetadataOf is the manifest mr records, as far as a record with no stored manifest
// tells: its kind, name and namespace, the component and trait labels, and whether it is a
// workload or a trait.
func recordedMetadataOf(mr v1beta1.ManagedResource) *unstructured.Unstructured {
	obj := &unstructured.Unstructured{}
	obj.SetGroupVersionKind(mr.GroupVersionKind())
	obj.SetName(mr.Name)
	obj.SetNamespace(mr.Namespace)
	mr.OAMObjectReference.AddLabelsToObject(obj)
	resourceType := oam.ResourceTypeWorkload
	if mr.Trait != "" {
		resourceType = oam.ResourceTypeTrait
	}
	labels := obj.GetLabels()
	labels[oam.LabelOAMResourceType] = resourceType
	obj.SetLabels(labels)
	return obj
}

// recordedManifestOf returns a copy of the manifest the first tracker that records mr stores
// for it, or nil when that record stores none: an earlier revision's manifest is not the one
// the current record stands for.
func (h *resourceKeeper) recordedManifestOf(mr v1beta1.ManagedResource) *unstructured.Unstructured {
	h.mu.Lock()
	defer h.mu.Unlock()
	key := mr.ResourceKey()
	for _, rt := range append([]*v1beta1.ResourceTracker{h._currentRT, h._rootRT}, h._historyRTs...) {
		if rt == nil {
			continue
		}
		for i := range rt.Spec.ManagedResources {
			rec := &rt.Spec.ManagedResources[i]
			if rec.Deleted || rec.ResourceKey() != key {
				continue
			}
			if rec.Data == nil {
				return nil
			}
			if obj, ok := rec.Data.Object.(*unstructured.Unstructured); ok {
				return obj.DeepCopy()
			}
			if obj, err := rec.ToUnstructuredWithData(); err == nil {
				return obj
			}
		}
	}
	return nil
}

// policyApplyOptions are the options the Application's policies imply for this manifest, in
// the order dispatch runs them: sharing before the ownership check, because the ownership
// check reads whether the apply is a shared one.
func (h *resourceKeeper) policyApplyOptions(manifest *unstructured.Unstructured) []apply.ApplyOption {
	var opts []apply.ApplyOption
	if strategy := h.getUpdateStrategy(manifest); strategy != nil {
		opts = append(opts, apply.WithUpdateStrategy(*strategy))
	}
	if h.canTakeOver(manifest) {
		opts = append(opts, apply.TakeOver())
	}
	if h.isReadOnly(manifest) {
		opts = append(opts, apply.ReadOnly())
	}
	if h.isShared(manifest) {
		opts = append(opts, apply.SharedByApp(h.app))
	}
	return opts
}
