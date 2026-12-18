/*
Copyright 2021 The KubeVela Authors.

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
	"fmt"

	pkgmulticluster "github.com/kubevela/pkg/multicluster"
	velaslices "github.com/kubevela/pkg/util/slices"
	"github.com/pkg/errors"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1alpha1"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/resourcetracker"
	"github.com/oam-dev/kubevela/pkg/utils/apply"
	velaerrors "github.com/oam-dev/kubevela/pkg/utils/errors"
)

// MaxDispatchConcurrent is the max dispatch concurrent number
var MaxDispatchConcurrent = 10

// DispatchOption option for dispatch
type DispatchOption interface {
	ApplyToDispatchConfig(*dispatchConfig)
}

type dispatchConfig struct {
	rtConfig
	metaOnly bool
	creator  string
}

func newDispatchConfig(options ...DispatchOption) *dispatchConfig {
	cfg := &dispatchConfig{}
	for _, option := range options {
		option.ApplyToDispatchConfig(cfg)
	}
	return cfg
}

// Dispatch dispatch resources
func (h *resourceKeeper) Dispatch(ctx context.Context, manifests []*unstructured.Unstructured, applyOpts []apply.ApplyOption, options ...DispatchOption) (err error) {
	if h.applyOnceSwitch() ||
		(h.policies.ApplyOnce != nil && h.policies.ApplyOnce.Enable && h.policies.ApplyOnce.Rules == nil) {
		options = append(options, MetaOnlyOption{})
	}
	h.ClearNamespaceForClusterScopedResources(manifests)
	h.labelWithOwner(manifests)
	// 0. check admission
	if err = h.AdmissionCheck(ctx, manifests); err != nil {
		return err
	}
	// 1. pre-dispatch check
	// The caller's options first: one that decides how the ownership check reads an existing
	// object (apply.TakeOverIf) has to run before it, as the policy options do in dispatch.
	opts := append(append([]apply.ApplyOption{}, applyOpts...), h.mustBeControlled(), apply.NotUpdateRenderHashEqual())
	if h.preDispatchDryRun() {
		if err = h.dryRun(ctx, manifests, opts); err != nil {
			return fmt.Errorf("pre-dispatch dryrun failed: %w", err)
		}
	}
	// 2. record manifests in resourcetracker
	if err = h.record(ctx, manifests, options...); err != nil {
		return err
	}
	// 3. apply manifests
	return h.dispatch(ctx, manifests, opts)
}

func (h *resourceKeeper) record(ctx context.Context, manifests []*unstructured.Unstructured, options ...DispatchOption) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	var skipGCManifests []*unstructured.Unstructured
	var rootManifests []*unstructured.Unstructured
	var versionManifests []*unstructured.Unstructured

	for _, manifest := range manifests {
		if manifest != nil {
			_options := options
			if h.policies.GarbageCollect != nil {
				if strategy := h.policies.GarbageCollect.FindStrategy(manifest); strategy != nil {
					_options = append(_options, GarbageCollectStrategyOption(*strategy))
				}
			}
			cfg := newDispatchConfig(_options...)
			switch {
			case cfg.skipGC:
				skipGCManifests = append(skipGCManifests, manifest)
			case cfg.useRoot:
				rootManifests = append(rootManifests, manifest)
			default:
				versionManifests = append(versionManifests, manifest)
			}
		}
	}

	cfg := newDispatchConfig(options...)
	ctx = asSelf(ctx)
	if len(rootManifests)+len(skipGCManifests) != 0 {
		rt, err := h.getRootRT(ctx)
		if err != nil {
			return errors.Wrapf(err, "failed to get resourcetracker")
		}
		if err = resourcetracker.RecordManifestsInResourceTracker(localCluster(ctx), h.Client, rt, rootManifests, cfg.metaOnly, false, cfg.creator); err != nil {
			return errors.Wrapf(h.noteRefusal(ctx, err), "failed to record resources in resourcetracker %s", rt.Name)
		}
		if err = resourcetracker.RecordManifestsInResourceTracker(localCluster(ctx), h.Client, rt, skipGCManifests, cfg.metaOnly, true, cfg.creator); err != nil {
			return errors.Wrapf(h.noteRefusal(ctx, err), "failed to record resources (skip-gc) in resourcetracker %s", rt.Name)
		}
	}

	rt, err := h.getCurrentRT(ctx)
	if err != nil {
		return errors.Wrapf(err, "failed to get resourcetracker")
	}
	if err = resourcetracker.RecordManifestsInResourceTracker(localCluster(ctx), h.Client, rt, versionManifests, cfg.metaOnly, false, cfg.creator); err != nil {
		return errors.Wrapf(h.noteRefusal(ctx, err), "failed to record resources in resourcetracker %s", rt.Name)
	}
	return nil
}

// noteRefusal notes a record err refused at the decode ceiling on the current tracker, whichever
// tracker refused it, so the garbage collection of a failed run of this generation collects no
// older generation: the refused resources were never recorded, though older generations may hold
// them (see currentRecordsGeneration). The note goes on the current tracker because it belongs to
// the generation, and a new generation starts without it. It returns err, with any failure to
// write the note added; the refusal stays typed in it (*resourcetracker.RecordRefusedError), so
// the owner can keep it with its run's state for the reconciles after (WithRecordRefused).
func (h *resourceKeeper) noteRefusal(ctx context.Context, err error) error {
	var refusal *resourcetracker.RecordRefusedError
	if !errors.As(err, &refusal) {
		return err
	}
	rt, getErr := h.getCurrentRT(ctx)
	if getErr == nil {
		getErr = resourcetracker.NoteRecordRefused(localCluster(ctx), h.Client, rt, refusal)
	}
	if getErr != nil {
		return fmt.Errorf("%w (and the refusal could not be noted on the current resourcetracker: %w)", err, getErr)
	}
	return err
}

// dryRun checks that the API server would accept the manifests. A dry run persists nothing, so an
// object whose Namespace is created by the same batch is refused for that Namespace not existing:
// that refusal is ignored, and the real apply still checks the object. The API server refuses such an
// object for its Namespace before it validates it, so an invalid one is only refused by the real
// apply, after the Namespace and the rest of the batch were applied.
func (h *resourceKeeper) dryRun(ctx context.Context, manifests []*unstructured.Unstructured, applyOpts []apply.ApplyOption) error {
	copies := velaslices.Map(manifests, func(manifest *unstructured.Unstructured) *unstructured.Unstructured { return manifest.DeepCopy() })
	errs := h.applyAll(ctx, copies, append([]apply.ApplyOption{apply.DryRunAll()}, applyOpts...))
	namespaces := map[clusterNamespace]bool{}
	for _, manifest := range manifests {
		if isNamespace(manifest) {
			namespaces[clusterNamespace{clusterOf(manifest), manifest.GetName()}] = true
		}
	}
	for i, err := range errs {
		if err != nil && namespaces[clusterNamespace{clusterOf(manifests[i]), manifests[i].GetNamespace()}] &&
			isNamespaceNotFound(err, manifests[i].GetNamespace()) {
			errs[i] = nil
		}
	}
	return velaerrors.AggregateErrors(errs)
}

// clusterNamespace is a namespace in a cluster.
type clusterNamespace struct{ cluster, namespace string }

// clusterOf returns the cluster a manifest goes to; one without a cluster goes to the local one.
func clusterOf(manifest *unstructured.Unstructured) string {
	if cluster := oam.GetCluster(manifest); cluster != "" {
		return cluster
	}
	return pkgmulticluster.Local
}

func isNamespace(manifest *unstructured.Unstructured) bool {
	return manifest != nil && manifest.GroupVersionKind().GroupKind() == (schema.GroupKind{Kind: "Namespace"})
}

// isNamespaceNotFound reports whether err is the API server refusing an object because the given
// namespace does not exist, as opposed to anything else not being found.
func isNamespaceNotFound(err error, namespace string) bool {
	var status kerrors.APIStatus
	if !kerrors.IsNotFound(err) || !errors.As(err, &status) {
		return false
	}
	details := status.Status().Details
	return details != nil && details.Group == "" && details.Kind == "namespaces" && details.Name == namespace
}

// dispatch applies the manifests, Namespaces first so the objects in them are not refused.
func (h *resourceKeeper) dispatch(ctx context.Context, manifests []*unstructured.Unstructured, applyOpts []apply.ApplyOption) error {
	var namespaces, others []*unstructured.Unstructured
	for _, manifest := range manifests {
		if isNamespace(manifest) {
			namespaces = append(namespaces, manifest)
		} else {
			others = append(others, manifest)
		}
	}
	errs := h.applyAll(ctx, namespaces, applyOpts)
	return velaerrors.AggregateErrors(append(errs, h.applyAll(ctx, others, applyOpts)...))
}

// applyAll applies the manifests in parallel and returns the error of each, at its index.
func (h *resourceKeeper) applyAll(ctx context.Context, manifests []*unstructured.Unstructured, applyOpts []apply.ApplyOption) []error {
	return velaslices.ParMap(manifests, func(manifest *unstructured.Unstructured) error {
		applyCtx := pkgmulticluster.WithCluster(ctx, oam.GetCluster(manifest))
		applyCtx = h.asRequester(applyCtx)
		ao := append(h.policyApplyOptions(manifest), applyOpts...)
		manifest, err := applyStrategies(applyCtx, h, manifest, v1alpha1.ApplyOnceStrategyOnAppUpdate)
		if err != nil {
			return errors.Wrapf(err, "failed to apply once policy for %s", h.owner.Name())
		}
		if manifest == nil {
			return nil
		}
		// An apply-once strategy can replace the manifest with the live object, which drops
		// the marks labelWithOwner put on it, so stamp what is actually applied.
		h.owner.Stamp(manifest)
		return h.applicator.Apply(applyCtx, manifest, ao...)
	}, velaslices.Parallelism(MaxDispatchConcurrent))
}
