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
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/auth"
)

var _ = Describe("dry-run slots per namespace", func() {
	It("lets another namespace render while one namespace holds its whole share", func() {
		block := make(chan struct{})
		unblock := sync.OnceFunc(func() { close(block) })
		var started atomic.Int32
		DeferCleanup(func() { dryRunRenderStarted = func(string) {} })
		// team-a's renders never finish while block is open, as a looping chart's would not.
		dryRunRenderStarted = func(ns string) {
			if ns == "team-a" {
				started.Add(1)
				<-block
			}
		}
		defer func() {
			unblock()
			Eventually(func() int { return len(dryRunSlots) }, 30*time.Second, 20*time.Millisecond).Should(BeZero())
		}()

		p := NewProviderWithConfig(nil)
		defer p.Close()
		p.helmClient.KubeAPIServer = "https://127.0.0.1:1"
		teamA := &ContextParams{AppName: "loop", AppNamespace: "team-a", Name: "c"}
		var wg sync.WaitGroup
		for range maxDryRunsPerNamespace {
			wg.Add(1)
			go func() {
				defer GinkgoRecover()
				defer wg.Done()
				_, _, _ = p.dryRunRender(context.Background(), minimalChart("loop", "1.0.0"), "r", "team-a", map[string]interface{}{}, nil, teamA)
			}()
		}
		Eventually(started.Load, 30*time.Second, 10*time.Millisecond).Should(BeEquivalentTo(maxDryRunsPerNamespace))

		// One more team-a render waits for its namespace, not for the shared pool.
		short, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		_, _, err := p.dryRunRender(short, minimalChart("loop", "1.0.0"), "r2", "team-a", map[string]interface{}{}, nil, teamA)
		Expect(err).To(MatchError(ContainSubstring("namespace team-a already has")))
		Expect(started.Load()).To(BeEquivalentTo(maxDryRunsPerNamespace))
		Expect(dryRunNamespaceSlots.held("team-a")).To(Equal(maxDryRunsPerNamespace))
		Expect(len(dryRunSlots)).To(Equal(maxDryRunsPerNamespace), "team-a took more than its share of the pool")

		// team-b still gets a slot.
		manifest, _, err := p.dryRunRender(context.Background(), minimalChart("c", "1.0.0"), "r", "team-b", map[string]interface{}{}, nil,
			&ContextParams{AppName: "benign", AppNamespace: "team-b", Name: "c"})
		Expect(err).NotTo(HaveOccurred())
		Expect(manifest).To(ContainSubstring("kind: ConfigMap"))

		unblock()
		wg.Wait()
	})

	It("keeps the shared cap behind the namespace shares", func() {
		var frees []func()
		defer func() {
			for _, f := range frees {
				f()
			}
		}()
		namespaces := maxConcurrentDryRuns / maxDryRunsPerNamespace
		for i := range namespaces {
			for range maxDryRunsPerNamespace {
				free, err := acquireDryRunSlot(context.Background(), fmt.Sprintf("team-%d", i), "a test render")
				Expect(err).NotTo(HaveOccurred())
				frees = append(frees, free)
			}
		}
		Expect(len(dryRunSlots)).To(Equal(maxConcurrentDryRuns))

		short, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		_, err := acquireDryRunSlot(short, "team-new", "a test render")
		Expect(err).To(MatchError(ContainSubstring("Helm operations are already running")))
		Expect(dryRunNamespaceSlots.held("team-new")).To(BeZero(), "a refused render kept its namespace's slot")

		for _, f := range frees {
			f()
		}
		frees = nil
		Expect(dryRunSlots).To(BeEmpty())
		dryRunNamespaceSlots.mu.Lock()
		defer dryRunNamespaceSlots.mu.Unlock()
		Expect(dryRunNamespaceSlots.slots).To(BeEmpty(), "namespaces with nothing running are still kept")
	})

	It("charges a render to the Application's namespace, not one the author chose for the release", func() {
		recorded := auth.WithApplicationIdentity(context.Background(),
			&v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: "team-a"}})
		Expect(dryRunSlotNamespace(recorded, "elsewhere", nil)).To(Equal("team-a"))
		Expect(dryRunSlotNamespace(recorded, "elsewhere", &ContextParams{AppNamespace: "team-a"})).To(Equal("team-a"))
		// A CLI dry-run records nothing.
		Expect(dryRunSlotNamespace(context.Background(), "elsewhere", &ContextParams{AppNamespace: "team-a"})).To(Equal("team-a"))
		Expect(dryRunSlotNamespace(context.Background(), "elsewhere", nil)).To(Equal("elsewhere"))
	})
})
