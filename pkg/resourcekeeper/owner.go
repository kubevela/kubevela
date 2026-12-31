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
	"context"

	"github.com/pkg/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1alpha1"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/resourcetracker"
	"github.com/oam-dev/kubevela/pkg/utils/apply"
)

// Policies are the apply-time policies a keeper honours. An Application carries them in
// spec.policies; other owners pass them in directly (Component.spec.apply).
type Policies struct {
	ApplyOnce      *v1alpha1.ApplyOncePolicySpec
	GarbageCollect *v1alpha1.GarbageCollectPolicySpec
	SharedResource *v1alpha1.SharedResourcePolicySpec
	TakeOver       *v1alpha1.TakeOverPolicySpec
	ReadOnly       *v1alpha1.ReadOnlyPolicySpec
	ResourceUpdate *v1alpha1.ResourceUpdatePolicySpec
	// AdoptFrom is the key of an owner whose resources this owner takes over in place, as a
	// Component does from the Application it replaces.
	AdoptFrom string
}

// New creates a keeper for an owner, given its Tracked (see resourcetracker.Tracked). What
// differs by kind comes from the Tracked and from Options (see pkg/appkeeper for Applications).
func New(ctx context.Context, cli client.Client, tracked resourcetracker.Tracked, policies Policies, opts Options) (_ ResourceKeeper, err error) {
	h := &resourceKeeper{
		Client:     cli,
		owner:      tracked,
		policies:   policies,
		opts:       opts,
		applicator: apply.NewAPIApplicator(cli),
		cache:      newResourceCache(cli, tracked),
	}
	if err = h.loadResourceTrackers(ctx); err != nil {
		return nil, errors.Wrapf(err, "failed to load resourcetrackers")
	}
	return h, nil
}

// mustBeControlled is the ownership check applied to every dispatched resource.
func (h *resourceKeeper) mustBeControlled() apply.ApplyOption {
	return apply.MustBeControlledBy(h.owner)
}

// AppliesOver reports whether the apply-time ownership check would let the keeper apply mr
// over live, the object as read back from the cluster: live is controlled by the owner, or a
// policy that applies to it (take-over, read-only, shared-resource) lets it through, as in
// dispatch. With the pre-dispatch dry run on, this check keeps a refused manifest out of the
// trackers; with it off a manifest is recorded before it is applied, so being recorded does
// not show the owner manages the object. The policies are matched against the manifest the
// current or root tracker records for mr, as dispatch matched them. When neither records it,
// or the record stores none (apply-once records the metadata only), they are matched against
// rendered, the owner's own manifest for mr with
// the labels dispatch sets, or, when that is nil, against what the record itself says of the
// manifest. They are never matched against live, whose labels are not the owner's to vouch
// for.
func (h *resourceKeeper) AppliesOver(mr v1beta1.ManagedResource, rendered, live *unstructured.Unstructured) bool {
	desired := h.recordedManifestOf(mr)
	if desired == nil && rendered != nil {
		desired = rendered.DeepCopy()
	}
	if desired == nil {
		desired = recordedMetadataOf(mr)
	}
	opts := append(h.policyApplyOptions(desired), h.mustBeControlled())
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

// recordedManifestOf returns a copy of the manifest the current or root tracker stores for mr,
// or nil when neither records it or the record stores none. Only those trackers record what
// this revision dispatched: a history tracker's manifest is what an earlier revision applied,
// and the rendered manifest stands for this one.
func (h *resourceKeeper) recordedManifestOf(mr v1beta1.ManagedResource) *unstructured.Unstructured {
	h.mu.Lock()
	defer h.mu.Unlock()
	key := mr.ResourceKey()
	for _, rt := range []*v1beta1.ResourceTracker{h._currentRT, h._rootRT} {
		if rt == nil {
			continue
		}
		for i := range rt.Spec.ManagedResources {
			rec := &rt.Spec.ManagedResources[i]
			if rec.Deleted || rec.ResourceKey() != key {
				continue
			}
			if rec.Data != nil {
				if obj, ok := rec.Data.Object.(*unstructured.Unstructured); ok {
					return obj.DeepCopy()
				}
			}
			// A record with no manifest, a nil or an empty one alike, falls back to the rendered one.
			obj, err := rec.ToUnstructuredWithData()
			if err != nil {
				return nil
			}
			return obj
		}
	}
	return nil
}

// policyApplyOptions are the options the owner's policies imply for this manifest, in the
// order they must run: sharing first, because the ownership check reads whether the apply is
// a shared one. Dispatch and state-keep both apply a manifest, so both need them.
func (h *resourceKeeper) policyApplyOptions(manifest *unstructured.Unstructured) []apply.ApplyOption {
	var opts []apply.ApplyOption
	if strategy := h.getUpdateStrategy(manifest); strategy != nil {
		opts = append(opts, apply.WithUpdateStrategy(*strategy))
	}
	if h.canTakeOver(manifest) {
		opts = append(opts, apply.TakeOver())
	}
	if h.policies.AdoptFrom != "" {
		opts = append(opts, apply.AdoptFrom(h.policies.AdoptFrom))
	}
	if h.isReadOnly(manifest) {
		opts = append(opts, apply.ReadOnly())
	}
	if h.isShared(manifest) {
		opts = append(opts, apply.SharedBy(h.owner))
	}
	return opts
}

// labelWithOwner marks manifests as owned, as the owner's kind does it.
func (h *resourceKeeper) labelWithOwner(manifests []*unstructured.Unstructured) {
	for _, manifest := range manifests {
		if manifest != nil {
			h.owner.Stamp(manifest)
		}
	}
}
