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
	"errors"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"k8s.io/apiserver/pkg/endpoints/request"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/resourcetracker"
)

// Options holds the behaviour a keeper's creator decides. Switches are functions,
// evaluated on each use, so a creator can back them with feature gates that change at
// runtime. A nil field takes the default documented on it, which matches KubeVela's
// default. pkg/appkeeper fills these from KubeVela's gates, auth and metrics.
type Options struct {
	// ApplyOnce applies every resource once and never updates it. Default false
	// (KubeVela: ApplyOnce).
	ApplyOnce func() bool
	// PreDispatchDryRun dry-runs a dispatch before recording and applying it. Default
	// true (KubeVela: PreDispatchDryRun).
	PreDispatchDryRun func() bool
	// Requester returns ctx acting as whoever the owner acts for, so applies and deletes
	// run with their permissions. Default: ctx unchanged, the keeper's own identity
	// (KubeVela: the user recorded on the Application).
	Requester func(context.Context) context.Context
	// OwnObject names the objects the owner makes for itself rather than on the requester's
	// behalf, which the keeper applies and deletes as itself whatever Requester says. It is
	// asked with the manifest being applied, or the live object being deleted. Default: none
	// (KubeVela: a dispatched Application's own Components and their payload Secrets).
	OwnObject func(context.Context, *unstructured.Unstructured) bool
	// OwnRecord is OwnObject asked of a tracked record, before its object is read: the keeper
	// reads the objects it names as itself. Default: none.
	OwnRecord func(context.Context, v1beta1.ManagedResource) bool
	// ObserveStage records how long a garbage-collection stage took. Default: nothing
	// (KubeVela: the reconcile stage duration histogram).
	ObserveStage func(stage string, took time.Duration)
	// LegacyGarbageCollect removes trackers from an older tracker scheme. The keeper runs it
	// during garbage collection once the owner has a current tracker, or while the owner is
	// being deleted. Default: nothing (KubeVela: pre-v1.2 Application trackers).
	LegacyGarbageCollect func(context.Context) error
	// Collect is garbage collection the owner's kind needs beyond the keeper's own, run at
	// the end of each pass. Default: nothing (KubeVela: Application and component revisions).
	Collect func(context.Context, CollectState) error
	// Dependents returns the components that depend on a component, so dependency-ordered
	// garbage collection deletes dependents first. Default: none, so dependency order is
	// plain order (KubeVela: from the Application's dependsOn, inputs and outputs).
	Dependents func(component string) []string
	// BeforeDelete runs before the keeper deletes a resource, and holds the delete until it
	// reports ready: garbage collection leaves the resource for a later pass, and Delete
	// returns ErrDeletePending. It is not run when a resource is handed to another sharer or
	// released rather than deleted. Default: delete at once (KubeVela: Components get a
	// signed tombstone first).
	BeforeDelete func(ctx context.Context, obj *unstructured.Unstructured) (ready bool, err error)
}

// ErrDeletePending is returned by Delete when Options.BeforeDelete holds a delete.
var ErrDeletePending = errors.New("delete is waiting on BeforeDelete")

// CollectState is what the keeper knows at the end of a garbage-collection pass, for
// Options.Collect.
type CollectState struct {
	// Trackers are the owner's trackers as loaded, after this pass marked inactive ones.
	Trackers resourcetracker.Trackers
	// InUseComponents returns the components with resources in live or unfinished trackers.
	// It walks the whole resource cache, so it is computed only if the hook asks for it.
	InUseComponents func() map[string]bool
	// RevisionLimit is the revision limit set by RevisionLimitGCOption.
	RevisionLimit int
	// DisableRevisionGC and DisableComponentRevisionGC reflect DisableRevisionGCOption
	// and DisableGCComponentRevisionOption.
	DisableRevisionGC, DisableComponentRevisionGC bool
}

func (h *resourceKeeper) applyOnceSwitch() bool {
	return h.opts.ApplyOnce != nil && h.opts.ApplyOnce()
}

func (h *resourceKeeper) preDispatchDryRun() bool {
	return h.opts.PreDispatchDryRun == nil || h.opts.PreDispatchDryRun()
}

// asRequester acts for whoever the owner acts for.
func (h *resourceKeeper) asRequester(ctx context.Context) context.Context {
	if h.opts.Requester == nil {
		return asSelf(ctx) // no requester: act as the keeper, never as whoever called it
	}
	return h.opts.Requester(ctx)
}

// asOwnerOf acts as the keeper for an object the owner names as its own, else as the requester.
func (h *resourceKeeper) asOwnerOf(ctx context.Context, obj *unstructured.Unstructured) context.Context {
	if obj != nil && h.opts.OwnObject != nil && h.opts.OwnObject(asSelf(ctx), obj) {
		return asSelf(ctx)
	}
	return h.asRequester(ctx)
}

// asReaderOf acts as the keeper for a record the owner names as its own, else as the requester.
func (h *resourceKeeper) asReaderOf(ctx context.Context, mr v1beta1.ManagedResource) context.Context {
	if h.opts.OwnRecord != nil && h.opts.OwnRecord(asSelf(ctx), mr) {
		return asSelf(ctx)
	}
	return h.asRequester(ctx)
}

// asSelf drops any requester identity from ctx, so the keeper writes its own
// ResourceTrackers with its own permissions.
func asSelf(ctx context.Context) context.Context {
	return request.WithUser(ctx, nil)
}

func (h *resourceKeeper) observeStage(stage string, since time.Time) {
	if h.opts.ObserveStage != nil {
		h.opts.ObserveStage(stage, time.Since(since))
	}
}
