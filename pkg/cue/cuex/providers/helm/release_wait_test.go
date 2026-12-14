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

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"time"

	pkgmulticluster "github.com/kubevela/pkg/multicluster"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"helm.sh/helm/v3/pkg/action"
	"helm.sh/helm/v3/pkg/kube"
	kubefake "helm.sh/helm/v3/pkg/kube/fake"
	"helm.sh/helm/v3/pkg/storage/driver"
)

// waitingKube is Helm's printing fake whose readiness wait lasts until block is closed and then
// returns waitErr, standing in for pods that do not become ready. It records what each wait was
// given and how many operation slots were taken while Helm did real work.
type waitingKube struct {
	*kubefake.PrintingKubeClient
	block   chan struct{}
	waitErr error

	waiting       atomic.Int32
	timeout       atomic.Int64 // the timeout of the latest wait
	slotsOnCreate atomic.Int32
	slotsOnBuild  atomic.Int32 // at the latest Build, which an uninstall calls first
}

func newWaitingKube() *waitingKube {
	return &waitingKube{PrintingKubeClient: &kubefake.PrintingKubeClient{Out: io.Discard}, block: make(chan struct{})}
}

func (w *waitingKube) Wait(_ kube.ResourceList, timeout time.Duration) error {
	w.timeout.Store(int64(timeout))
	w.waiting.Add(1)
	defer w.waiting.Add(-1)
	<-w.block
	return w.waitErr
}

func (w *waitingKube) Create(resources kube.ResourceList) (*kube.Result, error) {
	w.slotsOnCreate.Store(int32(len(helmOperationSlots)))
	return w.PrintingKubeClient.Create(resources)
}

func (w *waitingKube) Build(r io.Reader, validate bool) (kube.ResourceList, error) {
	w.slotsOnBuild.Store(int32(len(helmOperationSlots)))
	return w.PrintingKubeClient.Build(r, validate)
}

var _ = Describe("helm operation slots while Helm waits", func() {
	noSlotsTaken := func() {
		Eventually(func() int { return len(helmOperationSlots) }, 30*time.Second, 10*time.Millisecond).Should(BeZero())
	}
	BeforeEach(noSlotsTaken)

	It("does not hold an operation slot while releases only wait, so another release still installs", func() {
		cfg := fakeActionConfig()
		kc := newWaitingKube()
		cfg.KubeClient = kc
		p := installProviderWithFake(cfg)
		release := sync.OnceFunc(func() { close(kc.block) })
		defer release()

		wait := &RenderOptionsParams{Wait: true}
		errs := make(chan error, maxConcurrentHelmOperations)
		for i := range maxConcurrentHelmOperations {
			go func() {
				defer GinkgoRecover()
				_, _, _, err := p.installOrUpgradeChart(context.Background(), minimalChart("c", "1.0.0"), fmt.Sprintf("stuck-%d", i), "team-a", map[string]interface{}{}, wait, nil)
				errs <- err
			}()
		}
		Eventually(kc.waiting.Load, 30*time.Second, 10*time.Millisecond).Should(BeEquivalentTo(maxConcurrentHelmOperations))
		Expect(len(helmOperationSlots)).To(BeZero(), "a release that only waits holds an operation slot")

		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, _, version, err := p.installOrUpgradeChart(ctx, minimalChart("c", "1.0.0"), "benign", "team-b", map[string]interface{}{}, nil, nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(version).To(Equal(1))

		// wait: true still waits: none of the waiting installs has finished.
		Consistently(errs, 100*time.Millisecond).ShouldNot(Receive())
		release()
		for range maxConcurrentHelmOperations {
			Eventually(errs, 30*time.Second).Should(Receive(BeNil()))
		}
		noSlotsTaken()
		for i := range maxConcurrentHelmOperations {
			rel, err := cfg.Releases.Last(fmt.Sprintf("stuck-%d", i))
			Expect(err).NotTo(HaveOccurred())
			Expect(rel.Info.Status.String()).To(Equal("deployed"))
		}
	})

	It("keeps the release locked while it waits, passes the capped timeout to the wait, and takes a slot again for an atomic rollback", func() {
		cfg := fakeActionConfig()
		kc := newWaitingKube()
		kc.waitErr = errors.New("timed out waiting for the condition")
		cfg.KubeClient = kc
		p := installProviderWithFake(cfg)
		release := sync.OnceFunc(func() { close(kc.block) })
		defer release()

		errs := make(chan error, 1)
		go func() {
			defer GinkgoRecover()
			_, _, _, err := p.installOrUpgradeChart(context.Background(), minimalChart("c", "1.0.0"), "rel", "team-a", map[string]interface{}{},
				&RenderOptionsParams{Atomic: true, Timeout: "1000h"}, nil)
			errs <- err
		}()
		Eventually(kc.waiting.Load, 30*time.Second, 10*time.Millisecond).Should(BeEquivalentTo(1))
		Expect(kc.slotsOnCreate.Load()).To(BeEquivalentTo(1), "the release's objects were created without a slot")
		Expect(len(helmOperationSlots)).To(BeZero())
		Expect(time.Duration(kc.timeout.Load())).To(Equal(maxHelmOperationTimeout))

		short, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		_, err := p.releaseLocks.acquire(short, releaseCacheKey(pkgmulticluster.Local, "team-a", "rel"))
		Expect(err).To(HaveOccurred(), "another operation could start on a release that is waiting")

		release()
		Eventually(errs, 30*time.Second).Should(Receive(MatchError(ContainSubstring("uninstalled due to atomic being set"))))
		Expect(kc.slotsOnBuild.Load()).To(BeEquivalentTo(1), "the atomic uninstall ran without a slot")
		_, err = cfg.Releases.Last("rel")
		Expect(err).To(MatchError(driver.ErrReleaseNotFound))
		noSlotsTaken()
	})

	It("finishes a release that has waited even while new operations keep every slot", func() {
		cfg := fakeActionConfig()
		kc := newWaitingKube()
		kc.waitErr = errors.New("timed out waiting for the condition")
		cfg.KubeClient = kc
		p := installProviderWithFake(cfg)
		release := sync.OnceFunc(func() { close(kc.block) })
		defer release()

		errs := make(chan error, 1)
		go func() {
			defer GinkgoRecover()
			_, _, _, err := p.installOrUpgradeChart(context.Background(), minimalChart("c", "1.0.0"), "rel", "team-a", map[string]interface{}{},
				&RenderOptionsParams{Atomic: true}, nil)
			errs <- err
		}()
		Eventually(kc.waiting.Load, 30*time.Second, 10*time.Millisecond).Should(BeEquivalentTo(1))

		// New operations that never finish (renders of looping charts) take every slot.
		for range maxConcurrentHelmOperations {
			helmOperationSlots <- struct{}{}
		}
		DeferCleanup(func() {
			for range maxConcurrentHelmOperations {
				<-helmOperationSlots
			}
		})

		release()
		Eventually(errs, 30*time.Second).Should(Receive(MatchError(ContainSubstring("uninstalled due to atomic being set"))),
			"the atomic uninstall after the wait got no slot")
		_, err := cfg.Releases.Last("rel")
		Expect(err).To(MatchError(driver.ErrReleaseNotFound))
		Expect(len(helmOperationSlots)).To(Equal(maxConcurrentHelmOperations))
		Expect(helmResumeSlots).To(BeEmpty(), "the resume slot was not given back")

		// A new operation still gets no slot past the pool.
		short, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		_, _, _, err = p.installOrUpgradeChart(short, minimalChart("c", "1.0.0"), "new", "team-b", map[string]interface{}{}, nil, nil)
		Expect(err).To(MatchError(ContainSubstring("no free slot")))
	})

	It("gives the slot back during an upgrade's wait too", func() {
		cfg := fakeActionConfig()
		p := installProviderWithFake(cfg)
		_, _, _, err := p.installOrUpgradeChart(context.Background(), minimalChart("c", "1.0.0"), "rel", "team-a", map[string]interface{}{}, nil, nil)
		Expect(err).NotTo(HaveOccurred())
		kc := newWaitingKube()
		cfg.KubeClient = kc
		release := sync.OnceFunc(func() { close(kc.block) })
		defer release()

		type res struct {
			version int
			err     error
		}
		done := make(chan res, 1)
		go func() {
			defer GinkgoRecover()
			_, _, v, err := p.installOrUpgradeChart(context.Background(), minimalChart("c", "1.0.0"), "rel", "team-a", map[string]interface{}{"replicas": 2},
				&RenderOptionsParams{Wait: true, Timeout: "30s"}, nil)
			done <- res{v, err}
		}()
		Eventually(kc.waiting.Load, 30*time.Second, 10*time.Millisecond).Should(BeEquivalentTo(1))
		Expect(len(helmOperationSlots)).To(BeZero())
		Expect(time.Duration(kc.timeout.Load())).To(Equal(30 * time.Second))

		release()
		var r res
		Eventually(done, 30*time.Second).Should(Receive(&r))
		Expect(r.err).NotTo(HaveOccurred())
		Expect(r.version).To(Equal(2))
		noSlotsTaken()
	})

	It("keeps Helm's optional kube client interfaces, doing what Helm does where the client lacks one", func() {
		slot := &heldSlot{slots: make(chan struct{}, 1), resume: make(chan struct{}, 1)}
		cfg := withSlotFreeWaits(&action.Configuration{KubeClient: &kubefake.PrintingKubeClient{Out: io.Discard}}, slot)
		_, ok := cfg.KubeClient.(kube.InterfaceExt)
		Expect(ok).To(BeTrue())
		_, ok = cfg.KubeClient.(kube.InterfaceDeletionPropagation)
		Expect(ok).To(BeTrue())
		_, ok = cfg.KubeClient.(kube.InterfaceLogs)
		Expect(ok).To(BeTrue())
		// The printing fake has no three-way merge: an error, where Helm itself would panic.
		_, err := cfg.KubeClient.(kube.InterfaceThreeWayMerge).UpdateThreeWayMerge(nil, nil, false)
		Expect(err).To(HaveOccurred())
	})

	It("comes back from a wait on the resume pool when new work holds the whole pool, and only then", func() {
		slots, resume := make(chan struct{}, 1), make(chan struct{}, 1)
		slot, err := acquireHeldSlot(context.Background(), slots, resume, "a test operation")
		Expect(err).NotTo(HaveOccurred())

		// The pool has a free slot after the wait: the operation takes it, not the resume pool.
		Expect(slot.whileWaiting(func() error { return nil })).To(Succeed())
		Expect(slots).To(HaveLen(1))
		Expect(resume).To(BeEmpty())

		// During the next wait a new operation that never finishes takes the freed slot.
		done := make(chan error, 1)
		go func() {
			done <- slot.whileWaiting(func() error {
				slots <- struct{}{}
				return nil
			})
		}()
		Eventually(done, 30*time.Second).Should(Receive(BeNil()), "the operation got no slot after its wait")
		Expect(resume).To(HaveLen(1))

		// New work cannot use the resume pool, even with it full and the pool full.
		short, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		_, err = acquireHeldSlot(short, slots, make(chan struct{}, 1), "a new operation")
		Expect(err).To(MatchError(ContainSubstring("no free slot")))

		slot.free()
		Expect(resume).To(BeEmpty())
		Expect(slots).To(HaveLen(1), "the never-finishing operation's slot")
	})

	It("counts nested waits and frees the slot once", func() {
		slots := make(chan struct{}, 1)
		slot, err := acquireHeldSlot(context.Background(), slots, make(chan struct{}, 1), "a test operation")
		Expect(err).NotTo(HaveOccurred())
		Expect(slots).To(HaveLen(1))
		Expect(slot.whileWaiting(func() error {
			Expect(slots).To(BeEmpty())
			return slot.whileWaiting(func() error {
				Expect(slots).To(BeEmpty())
				return nil
			})
		})).To(Succeed())
		Expect(slots).To(HaveLen(1), "the slot was not taken again after the wait")
		slot.free()
		slot.free()
		Expect(slots).To(BeEmpty())
	})
})
