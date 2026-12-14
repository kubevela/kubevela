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

package helm

// An install or upgrade gives its operation slot back while Helm only waits.
//
// With wait, atomic or hooks, Helm spends most of an operation waiting: for the release's
// resources to become ready, for each hook to complete, for hook resources to be deleted. Each
// wait can last the whole (capped) options.timeout. The slots bound the work Helm does at once
// (rendering, building and applying objects), and a wait does none of that, so holding a slot
// through it let a few releases whose pods never become ready stop every other release's
// install. Helm's actions do not expose their wait phases, but every wait goes through the
// action config's KubeClient, so the operation's KubeClient is wrapped: each wait method gives
// the slot back, waits as Helm asked (same resources, same timeout), and takes a slot again
// before returning to Helm (from a small resume pool when new work holds the whole pool, see
// heldSlot), whose next step (post-install hooks, recording the release, an
// atomic rollback or uninstall) is real work. The release's own lock is held throughout, so two
// operations on one release still never run at once.

import (
	"context"
	"io"
	"sync"
	"time"

	"github.com/pkg/errors"
	"helm.sh/helm/v3/pkg/action"
	"helm.sh/helm/v3/pkg/kube"
	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

// heldSlot is an operation's slot, which the operation can give back while it waits and take
// again afterwards.
//
// Taking it again cannot use only the shared pool: new operations, such as renders of
// looping charts that cannot be interrupted, can keep that pool full for as long as they like,
// and a release that has finished waiting would then never run its remaining steps (post
// hooks, recording the release, an atomic rollback or uninstall). So an operation coming back
// from a wait takes a slot of the shared pool if one is free, and otherwise the first free one
// of either the pool or a small resume pool that only returning operations use. New work is
// still bounded by the shared pool alone, and returning work by the resume pool on top of it;
// see maxResumingHelmOperations.
type heldSlot struct {
	slots, resume chan struct{}
	// mu is held while the slot is taken again, so a second wait that starts meanwhile finds
	// the slot held and gives it back once more. Helm waits one phase at a time; this only
	// keeps the count right if it ever does not.
	mu sync.Mutex
	// from is the pool the held slot came from, nil when none is held.
	from    chan struct{}
	waiting int
}

// acquireHeldSlot takes a slot from slots as acquireSlot does, or fails when ctx ends first.
// After a wait the operation may come back on a slot of resume instead. The slot is given
// back with the heldSlot's free, not acquireSlot's, as a wait may have given it back already.
func acquireHeldSlot(ctx context.Context, slots, resume chan struct{}, what string) (*heldSlot, error) {
	if _, err := acquireSlot(ctx, slots, what); err != nil {
		return nil, err
	}
	return &heldSlot{slots: slots, resume: resume, from: slots}, nil
}

// whileWaiting runs wait without the slot, then takes a slot again before returning.
// Taking it again does not give up when a context ends: the operation is already under way
// and cannot be left half done, as installOrUpgradeChart explains.
func (s *heldSlot) whileWaiting(wait func() error) error {
	s.mu.Lock()
	s.waiting++
	s.release()
	s.mu.Unlock()

	err := wait()

	s.mu.Lock()
	s.waiting--
	if s.waiting == 0 && s.from == nil {
		s.from = s.retake()
	}
	s.mu.Unlock()
	return err
}

// retake waits for a slot of the shared pool or, when none is free, of the resume pool, and
// returns the pool it came from. The shared pool is tried first so the resume pool stays free
// for operations that cannot get one.
func (s *heldSlot) retake() chan struct{} {
	select {
	case s.slots <- struct{}{}:
		return s.slots
	default:
	}
	select {
	case s.slots <- struct{}{}:
		return s.slots
	case s.resume <- struct{}{}:
		return s.resume
	}
}

// release gives the held slot back, if any; s.mu is held.
func (s *heldSlot) release() {
	if s.from != nil {
		<-s.from
		s.from = nil
	}
}

// free gives the slot back if the operation holds it. Called once, when the operation ends.
func (s *heldSlot) free() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.release()
}

// withSlotFreeWaits returns a copy of cfg whose KubeClient gives slot back during each wait.
// cfg itself, which the factory may share, is left alone.
func withSlotFreeWaits(cfg *action.Configuration, slot *heldSlot) *action.Configuration {
	if slot == nil || cfg.KubeClient == nil {
		return cfg
	}
	c := *cfg
	c.KubeClient = &slotFreeingKube{Interface: cfg.KubeClient, slot: slot}
	return &c
}

// slotFreeingKube is a Helm kube client whose wait methods run without the operation's slot.
// It implements Helm's optional client interfaces too, as Helm finds them by type assertion;
// where the wrapped client lacks one it does what Helm does without it.
type slotFreeingKube struct {
	kube.Interface
	slot *heldSlot
}

var (
	_ kube.Interface                    = (*slotFreeingKube)(nil)
	_ kube.InterfaceExt                 = (*slotFreeingKube)(nil)
	_ kube.InterfaceThreeWayMerge       = (*slotFreeingKube)(nil)
	_ kube.InterfaceLogs                = (*slotFreeingKube)(nil)
	_ kube.InterfaceDeletionPropagation = (*slotFreeingKube)(nil)
	_ kube.InterfaceResources           = (*slotFreeingKube)(nil)
)

// Wait is the readiness wait of wait and atomic.
func (k *slotFreeingKube) Wait(resources kube.ResourceList, timeout time.Duration) error {
	return k.slot.whileWaiting(func() error { return k.Interface.Wait(resources, timeout) })
}

// WaitWithJobs is the readiness wait of waitForJobs.
func (k *slotFreeingKube) WaitWithJobs(resources kube.ResourceList, timeout time.Duration) error {
	return k.slot.whileWaiting(func() error { return k.Interface.WaitWithJobs(resources, timeout) })
}

// WatchUntilReady is the wait for a hook to complete.
func (k *slotFreeingKube) WatchUntilReady(resources kube.ResourceList, timeout time.Duration) error {
	return k.slot.whileWaiting(func() error { return k.Interface.WatchUntilReady(resources, timeout) })
}

// WaitAndGetCompletedPodPhase is the wait for a pod to complete.
func (k *slotFreeingKube) WaitAndGetCompletedPodPhase(name string, timeout time.Duration) (v1.PodPhase, error) {
	var phase v1.PodPhase
	err := k.slot.whileWaiting(func() error {
		var err error
		phase, err = k.Interface.WaitAndGetCompletedPodPhase(name, timeout)
		return err
	})
	return phase, err
}

// WaitForDelete is the wait for deleted resources (hooks, an uninstall with wait) to go.
// Without it Helm does not wait.
func (k *slotFreeingKube) WaitForDelete(resources kube.ResourceList, timeout time.Duration) error {
	ext, ok := k.Interface.(kube.InterfaceExt)
	if !ok {
		return nil
	}
	return k.slot.whileWaiting(func() error { return ext.WaitForDelete(resources, timeout) })
}

// UpdateThreeWayMerge is the update of takeOwnership, which Helm calls without checking for it.
func (k *slotFreeingKube) UpdateThreeWayMerge(original, target kube.ResourceList, force bool) (*kube.Result, error) {
	m, ok := k.Interface.(kube.InterfaceThreeWayMerge)
	if !ok {
		return nil, errors.New("the Helm kube client does not support a three-way merge update")
	}
	return m.UpdateThreeWayMerge(original, target, force)
}

// DeleteWithPropagationPolicy deletes with a propagation policy; without it Helm deletes with
// Delete.
func (k *slotFreeingKube) DeleteWithPropagationPolicy(resources kube.ResourceList, policy metav1.DeletionPropagation) (*kube.Result, []error) {
	if d, ok := k.Interface.(kube.InterfaceDeletionPropagation); ok {
		return d.DeleteWithPropagationPolicy(resources, policy)
	}
	return k.Interface.Delete(resources)
}

// GetPodList lists pods for a hook's logs; without logs support Helm shows none.
func (k *slotFreeingKube) GetPodList(namespace string, listOptions metav1.ListOptions) (*v1.PodList, error) {
	if l, ok := k.Interface.(kube.InterfaceLogs); ok {
		return l.GetPodList(namespace, listOptions)
	}
	return &v1.PodList{}, nil
}

// OutputContainerLogsForPodList writes a hook's logs; without logs support Helm writes none.
func (k *slotFreeingKube) OutputContainerLogsForPodList(podList *v1.PodList, namespace string, writerFunc func(namespace, pod, container string) io.Writer) error {
	if l, ok := k.Interface.(kube.InterfaceLogs); ok {
		return l.OutputContainerLogsForPodList(podList, namespace, writerFunc)
	}
	return nil
}

// Get reads a release's resources, for Helm's status.
func (k *slotFreeingKube) Get(resources kube.ResourceList, related bool) (map[string][]runtime.Object, error) {
	if r, ok := k.Interface.(kube.InterfaceResources); ok {
		return r.Get(resources, related)
	}
	return nil, errors.New("the Helm kube client does not support reading resources")
}

// BuildTable builds a resource table, for Helm's status.
func (k *slotFreeingKube) BuildTable(reader io.Reader, validate bool) (kube.ResourceList, error) {
	if r, ok := k.Interface.(kube.InterfaceResources); ok {
		return r.BuildTable(reader, validate)
	}
	return nil, errors.New("the Helm kube client does not support building resource tables")
}
