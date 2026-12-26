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

package resourcekeeper

import (
	"context"
	"slices"

	pkgmulticluster "github.com/kubevela/pkg/multicluster"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1alpha1"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/resourcetracker"
	"github.com/oam-dev/kubevela/pkg/utils/apply"
)

// ContainsResources check if resources all exist
func (h *resourceKeeper) ContainsResources(resources []*unstructured.Unstructured) bool {
	h.ClearNamespaceForClusterScopedResources(resources)
	for _, rsc := range resources {
		if rsc == nil {
			continue
		}
		if (h._currentRT != nil && h._currentRT.ContainsManagedResource(rsc)) ||
			(h._rootRT != nil && h._rootRT.ContainsManagedResource(rsc)) {
			continue
		}
		return false
	}
	return true
}

// ComponentResources is every resource the tracked Application has applied for a
// component and not since deleted. Only trackers already loaded are read: a
// tracker that does not exist yet holds nothing applied.
//
// Held under the keeper's lock, since a deploy step records into the trackers
// from parallel tasks; the entries are copied out, without the stored manifest.
func (h *resourceKeeper) ComponentResources(component string) []v1beta1.ManagedResource {
	h.mu.Lock()
	defer h.mu.Unlock()
	return componentResourcesIn(component, h._currentRT, h._rootRT)
}

// RecordedComponentResources is ComponentResources together with what the
// tracked Application's earlier revisions recorded for the component. A new
// revision's tracker holds nothing until the revision first dispatches, so on the
// first render after an edit the component's live objects are recorded only in a
// history tracker. A history tracker already marked for deletion is being garbage
// collected: what only it records is going away, so it is left out.
func (h *resourceKeeper) RecordedComponentResources(component string) []v1beta1.ManagedResource {
	h.mu.Lock()
	defer h.mu.Unlock()
	rts := []*v1beta1.ResourceTracker{h._currentRT, h._rootRT}
	for _, rt := range h._historyRTs {
		if rt != nil && rt.GetDeletionTimestamp() == nil {
			rts = append(rts, rt)
		}
	}
	return componentResourcesIn(component, rts...)
}

// componentResourcesIn is what rts record, not since deleted, for component. The
// caller holds the keeper's lock.
func componentResourcesIn(component string, rts ...*v1beta1.ResourceTracker) []v1beta1.ManagedResource {
	var out []v1beta1.ManagedResource
	for _, rt := range rts {
		if rt == nil {
			continue
		}
		for _, mr := range rt.Spec.ManagedResources {
			if !mr.Deleted && mr.Component == component {
				// The stored manifest is shared with the tracker, and not needed to
				// find the resource.
				mr.Data = nil
				out = append(out, mr)
			}
		}
	}
	return out
}

// MetadataRemoval names labels and annotations to take off resources: a key and the value it
// must still have, so a key someone has changed since is left alone.
type MetadataRemoval struct {
	Labels      map[string]string
	Annotations map[string]string
}

// Empty reports whether there is nothing to remove.
func (r MetadataRemoval) Empty() bool { return len(r.Labels) == 0 && len(r.Annotations) == 0 }

// removeCarried deletes from metadata the keys to remove that still hold their value, and reports
// whether any was deleted.
func removeCarried(remove, metadata map[string]string) bool {
	changed := false
	for k, v := range remove {
		if got, ok := metadata[k]; ok && got == v {
			delete(metadata, k)
			changed = true
		}
	}
	return changed
}

// ManifestMetadataChanged reports whether any resource renders a label or annotation that its
// recorded manifest lacks or holds with another value, including metadata a component inherits
// from its Application (such as labels set by a global policy), which no property change
// reports. Only rendered keys are compared: dispatch stamps more (owner labels, the render hash)
// onto what it records. Resources recorded without their manifest (meta only) or not recorded at
// all report no change.
func (h *resourceKeeper) ManifestMetadataChanged(resources []*unstructured.Unstructured) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.ClearNamespaceForClusterScopedResources(resources)
	for _, rsc := range resources {
		if rsc == nil {
			continue
		}
		recorded := h.recordedManifest(rsc)
		if recorded == nil {
			continue
		}
		if !subsetOf(rsc.GetLabels(), recorded.GetLabels()) || !subsetOf(rsc.GetAnnotations(), recorded.GetAnnotations()) {
			return true
		}
	}
	return false
}

// subsetOf reports whether every key in rendered is in recorded with the same value.
func subsetOf(rendered, recorded map[string]string) bool {
	for k, v := range rendered {
		if got, ok := recorded[k]; !ok || got != v {
			return false
		}
	}
	return true
}

// recordedManifest returns the manifest the trackers hold for rsc, or nil when none is stored.
func (h *resourceKeeper) recordedManifest(rsc *unstructured.Unstructured) *unstructured.Unstructured {
	for _, rt := range []*v1beta1.ResourceTracker{h._currentRT, h._rootRT} {
		if rt == nil {
			continue
		}
		for i := range rt.Spec.ManagedResources {
			mr := &rt.Spec.ManagedResources[i]
			if mr.Deleted || mr.Data == nil || !sameResource(mr, rsc) {
				continue
			}
			// A manifest recorded in this reconcile is still the object; one read back from the
			// API is raw JSON.
			if obj, ok := mr.Data.Object.(*unstructured.Unstructured); ok {
				return obj
			}
			if obj, err := mr.ToUnstructuredWithData(); err == nil {
				return obj
			}
			return nil
		}
	}
	return nil
}

func sameResource(mr *v1beta1.ManagedResource, rsc *unstructured.Unstructured) bool {
	gvk := rsc.GroupVersionKind()
	return mr.Name == rsc.GetName() && mr.Namespace == rsc.GetNamespace() &&
		mr.GroupVersionKind().Group == gvk.Group && mr.Kind == gvk.Kind && mr.Cluster == oam.GetCluster(rsc)
}

// RefreshRecordedMetadata sets labels and annotations on the manifests recorded for the
// application's component resources, for keys those manifests already carry, removes the keys in
// removed that still hold their value, and saves the trackers it changed. StateKeep then applies
// them. It is how a changed value of metadata the application passes down (such as a label from a
// policy reading cluster data) reaches resources without a new revision. Keys a manifest does not
// carry are left out: inheritance may have filtered them, and they arrive at the next revision.
// Resources recorded without their manifest, or not rendered from a component, are left alone.
func (h *resourceKeeper) RefreshRecordedMetadata(ctx context.Context, labels, annotations map[string]string, removed MetadataRemoval) (bool, error) {
	if len(labels) == 0 && len(annotations) == 0 && removed.Empty() {
		return false, nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	changed := false
	for _, live := range []*v1beta1.ResourceTracker{h._currentRT, h._rootRT} {
		if live == nil || live.GetDeletionTimestamp() != nil {
			continue
		}
		// The change is made on a copy, and the keeper's tracker replaced by it only once it is
		// written: a write refused (resourcetracker.Update refuses one grown past the decode
		// ceiling before writing it) leaves the tracker as the API server has it, and the
		// caller, which goes on after the error, never acts on records that were not saved.
		rt := live.DeepCopy()
		updated := false
		for i := range rt.Spec.ManagedResources {
			mr := &rt.Spec.ManagedResources[i]
			if mr.Deleted || mr.Component == "" || mr.Data == nil {
				continue
			}
			obj, ok := mr.Data.Object.(*unstructured.Unstructured)
			if !ok {
				var err error
				if obj, err = mr.ToUnstructuredWithData(); err != nil {
					continue
				}
			}
			newLabels, labelsChanged := overwriteKeys(obj.GetLabels(), labels)
			newAnnotations, annotationsChanged := overwriteKeys(obj.GetAnnotations(), annotations)
			if newLabels != nil && removeCarried(removed.Labels, newLabels) {
				labelsChanged = true
			}
			if newAnnotations != nil && removeCarried(removed.Annotations, newAnnotations) {
				annotationsChanged = true
			}
			if !labelsChanged && !annotationsChanged {
				continue
			}
			obj.SetLabels(newLabels)
			obj.SetAnnotations(newAnnotations)
			raw, err := obj.MarshalJSON()
			if err != nil {
				return changed, err
			}
			mr.Data = &runtime.RawExtension{Raw: raw}
			updated = true
		}
		if updated {
			if err := resourcetracker.Update(localCluster(ctx), h.Client, rt); err != nil {
				return changed, err
			}
			*live = *rt
			changed = true
		}
	}
	return changed, nil
}

// overwriteKeys returns current with the values of the keys it already has replaced from values,
// and whether any value changed.
func overwriteKeys(current, values map[string]string) (map[string]string, bool) {
	changed := false
	for k, v := range values {
		if got, ok := current[k]; ok && got != v {
			current[k] = v
			changed = true
		}
	}
	return current, changed
}

// PolicyContextHash returns the policy context hash recorded on the current ResourceTracker, and
// whether one is recorded.
func (h *resourceKeeper) PolicyContextHash() (string, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h._currentRT == nil {
		return "", false
	}
	hash, ok := h._currentRT.GetAnnotations()[oam.AnnotationPolicyContextHash]
	return hash, ok
}

// SetPolicyContextHash records hash on the current ResourceTracker with a merge patch of the
// annotation alone, since the tracker carries every stored manifest. Without a current tracker,
// or when hash is already recorded, it does nothing.
func (h *resourceKeeper) SetPolicyContextHash(ctx context.Context, hash string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h._currentRT == nil {
		return nil
	}
	if got, ok := h._currentRT.GetAnnotations()[oam.AnnotationPolicyContextHash]; ok && got == hash {
		return nil
	}
	rt := h._currentRT.DeepCopy()
	metav1.SetMetaDataAnnotation(&rt.ObjectMeta, oam.AnnotationPolicyContextHash, hash)
	if err := resourcetracker.Patch(localCluster(ctx), h.Client, rt, client.MergeFrom(h._currentRT)); err != nil {
		return err
	}
	h._currentRT = rt
	return nil
}

// RenderHashChanged reports whether any resource in resources renders to a
// different oam.dev/render-hash than the live object in the cluster, or is
// absent from the cluster. It mirrors Dispatch's owner stamping and
// apply-once strategy step on copies of resources so the caller's manifests
// are left untouched. Read-only, shared and generateName resources are left
// alone because Dispatch never rewrites them by render hash, and so are live
// objects an apply-once policy keeps whole.
func (h *resourceKeeper) RenderHashChanged(ctx context.Context, resources []*unstructured.Unstructured) bool {
	if h.Client == nil {
		return true
	}
	for _, rsc := range resources {
		if rsc == nil || rsc.GetName() == "" {
			continue
		}
		if h.isReadOnly(rsc) || h.isShared(rsc) {
			continue
		}
		desired := rsc.DeepCopy()
		h.ClearNamespaceForClusterScopedResources([]*unstructured.Unstructured{desired})
		if h.owner != nil {
			h.owner.Stamp(desired)
		}
		applyCtx := pkgmulticluster.WithCluster(ctx, oam.GetCluster(desired))
		applyCtx = h.asRequester(applyCtx)
		existing := &unstructured.Unstructured{}
		existing.SetGroupVersionKind(desired.GroupVersionKind())
		if err := h.Client.Get(applyCtx, client.ObjectKeyFromObject(desired), existing); err != nil {
			return true
		}
		if h.keepsLiveObject(desired) {
			continue
		}
		var err error
		desired, err = applyStrategies(applyCtx, h, desired, v1alpha1.ApplyOnceStrategyOnAppUpdate)
		if err != nil {
			return true
		}
		if desired == nil {
			continue
		}
		if h.owner != nil {
			h.owner.Stamp(desired)
		}
		desiredHash, err := apply.ComputeSpecHash(desired)
		if err != nil {
			return true
		}
		if existing.GetLabels()[apply.LabelRenderHash] != desiredHash {
			return true
		}
	}
	return false
}

// keepsLiveObject reports whether an apply-once policy makes a dispatch on app
// update apply the live object in place of manifest. None of the render is
// applied then, and the live object carries the hash of its last write, so
// hashing it again never matches.
func (h *resourceKeeper) keepsLiveObject(manifest *unstructured.Unstructured) bool {
	if h.policies.ApplyOnce == nil {
		return false
	}
	strategy := h.policies.ApplyOnce.FindStrategy(manifest)
	return strategy != nil &&
		shouldMerge(strategy.ApplyOnceAffectStrategy, v1alpha1.ApplyOnceStrategyOnAppUpdate) &&
		slices.Contains(strategy.Path, "*")
}
