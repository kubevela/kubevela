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
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"time"

	pkgmulticluster "github.com/kubevela/pkg/multicluster"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"helm.sh/helm/v3/pkg/action"
	"helm.sh/helm/v3/pkg/chart"
	"helm.sh/helm/v3/pkg/kube"
	kubefake "helm.sh/helm/v3/pkg/kube/fake"
)

var _ = Describe("helm release locking", func() {
	// stuckProvider returns a provider whose action config for namespace "stuck" blocks until
	// release is closed, standing in for a chart whose render never ends.
	stuckProvider := func() (*Provider, chan struct{}, chan struct{}) {
		cfg := fakeActionConfig()
		p := installProviderWithFake(cfg)
		entered, release := make(chan struct{}), make(chan struct{})
		var once sync.Once
		p.actionConfigFactory = func(_ context.Context, ns string) (*action.Configuration, error) {
			if ns == "stuck" {
				once.Do(func() { close(entered) })
				<-release
			}
			return cfg, nil
		}
		return p, entered, release
	}

	It("does not delay an unrelated release while another one never finishes", func() {
		p, entered, release := stuckProvider()
		defer close(release)
		go func() {
			defer GinkgoRecover()
			_, _, _, _ = p.installOrUpgradeChart(context.Background(), minimalChart("c", "1.0.0"), "slow", "stuck", map[string]interface{}{}, nil, nil)
		}()
		Eventually(entered).Should(BeClosed())

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _, version, err := p.installOrUpgradeChart(ctx, minimalChart("c", "1.0.0"), "fast", "other", map[string]interface{}{}, nil, nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(version).To(Equal(1))
	})

	It("gives up waiting for a busy release when the caller's context ends", func() {
		p, entered, release := stuckProvider()
		defer close(release)
		go func() {
			defer GinkgoRecover()
			_, _, _, _ = p.installOrUpgradeChart(context.Background(), minimalChart("c", "1.0.0"), "slow", "stuck", map[string]interface{}{}, nil, nil)
		}()
		Eventually(entered).Should(BeClosed())

		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		start := time.Now()
		_, _, _, err := p.installOrUpgradeChart(ctx, minimalChart("c", "1.0.0"), "slow", "stuck", map[string]interface{}{}, nil, nil)
		Expect(err).To(HaveOccurred())
		Expect(time.Since(start)).To(BeNumerically("<", 3*time.Second))
	})

	It("returns when the caller's context ends while its own operation is still running, and keeps the release locked until it finishes", func() {
		p, entered, stuck := stuckProvider()
		// a failed assertion must not leave the operation blocked, holding a shared slot
		release := sync.OnceFunc(func() { close(stuck) })
		defer release()
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		start := time.Now()
		_, _, _, err := p.installOrUpgradeChart(ctx, minimalChart("c", "1.0.0"), "slow", "stuck", map[string]interface{}{}, nil, nil)
		Expect(err).To(HaveOccurred())
		Expect(time.Since(start)).To(BeNumerically("<", 3*time.Second))
		Eventually(entered).Should(BeClosed())

		// The abandoned operation still holds the release.
		short, cancelShort := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancelShort()
		_, _, _, err = p.installOrUpgradeChart(short, minimalChart("c", "1.0.0"), "slow", "stuck", map[string]interface{}{}, nil, nil)
		Expect(err).To(HaveOccurred())

		release()
		Eventually(func() error {
			c, cc := context.WithTimeout(context.Background(), 2*time.Second)
			defer cc()
			_, _, _, err := p.installOrUpgradeChart(c, minimalChart("c", "1.0.0"), "slow", "stuck", map[string]interface{}{}, nil, nil)
			return err
		}).Should(Succeed())
	})

	It("reports an operation that panics instead of crashing, and frees what it held", func() {
		var freed sync.WaitGroup
		freed.Add(1)
		_, err := runBounded(context.Background(), "a test operation", freed.Done, func() (int, error) {
			panic("boom")
		})
		Expect(err).To(MatchError(ContainSubstring("a test operation panicked with a string")))
		freed.Wait()
	})

	It("keeps credentials out of a reported panic", func() {
		_, err := runBounded(context.Background(), "a test operation", func() {}, func() (int, error) {
			panic("fetching https://ci:hunter2@charts.example.com/x?token=s3cret&apikey=k3y failed")
		})
		Expect(err).To(MatchError(ContainSubstring("a test operation panicked")))
		Expect(err.Error()).NotTo(ContainSubstring("hunter2"))
		Expect(err.Error()).NotTo(ContainSubstring("s3cret"))
		Expect(err.Error()).NotTo(ContainSubstring("k3y"), "a query value under an unlisted name")
	})

	It("reports a panic's type, not its value, which can carry chart values", func() {
		_, err := runBounded(context.Background(), "a test operation", func() {}, func() (int, error) {
			panic(map[string]string{"password": "hunter2"})
		})
		Expect(err).To(MatchError(ContainSubstring("a test operation panicked")))
		Expect(err).To(MatchError(ContainSubstring("map[string]string")))
		Expect(err.Error()).NotTo(ContainSubstring("hunter2"))
	})

	It("bounds the wait for a dry-run slot even when the caller's context has no deadline", func() {
		orig := dryRunRenderTimeout
		DeferCleanup(func() { dryRunRenderTimeout = orig })
		dryRunRenderTimeout = 100 * time.Millisecond
		for range cap(dryRunSlots) {
			dryRunSlots <- struct{}{}
		}
		DeferCleanup(func() {
			for range cap(dryRunSlots) {
				<-dryRunSlots
			}
		})
		p := NewProviderWithConfig(nil)
		p.helmClient.KubeAPIServer = "https://127.0.0.1:1"
		start := time.Now()
		_, _, err := p.dryRunRender(context.WithoutCancel(context.Background()), minimalChart("c", "1.0.0"), "r", "ns", map[string]interface{}{}, nil, nil)
		Expect(err).To(MatchError(ContainSubstring("no free slot")))
		Expect(time.Since(start)).To(BeNumerically("<", 10*time.Second))
	})

	It("gives up on a stuck hub uninstall when the caller's context ends, keeping the release locked until it finishes", func() {
		cfg := fakeActionConfig()
		p := installProviderWithFake(cfg)
		_, _, _, err := p.installOrUpgradeChart(context.Background(), minimalChart("c", "1.0.0"), "rel", "team-a", map[string]interface{}{}, nil, nil)
		Expect(err).NotTo(HaveOccurred())
		block := make(chan struct{})
		unblock := sync.OnceFunc(func() { close(block) })
		defer unblock()
		cfg.KubeClient = &blockingKube{PrintingKubeClient: cfg.KubeClient.(*kubefake.PrintingKubeClient), block: block}

		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		start := time.Now()
		err = p.uninstallLocked(ctx, cfg, "team-a", "rel", "team-a")
		Expect(err).To(MatchError(ContainSubstring("keeps running in the background")))
		Expect(time.Since(start)).To(BeNumerically("<", 3*time.Second))

		short, cancelShort := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancelShort()
		_, err = p.releaseLocks.acquire(short, releaseCacheKey(pkgmulticluster.Local, "team-a", "rel"))
		Expect(err).To(HaveOccurred(), "the abandoned uninstall still holds the release")

		unblock()
		Eventually(func() error {
			c, cc := context.WithTimeout(context.Background(), time.Second)
			defer cc()
			unlock, err := p.releaseLocks.acquire(c, releaseCacheKey(pkgmulticluster.Local, "team-a", "rel"))
			if err == nil {
				unlock()
			}
			return err
		}).Should(Succeed())
	})

	It("caps a tenant-chosen options.timeout", func() {
		install := action.NewInstall(&action.Configuration{})
		applyCommonInstallOptions(install, &RenderOptionsParams{Timeout: "1000h"})
		Expect(install.Timeout).To(Equal(maxHelmOperationTimeout))

		upgrade := action.NewUpgrade(&action.Configuration{})
		applyCommonUpgradeOptions(upgrade, &RenderOptionsParams{Timeout: "1000h"})
		Expect(upgrade.Timeout).To(Equal(maxHelmOperationTimeout))

		applyCommonInstallOptions(install, &RenderOptionsParams{Timeout: "30s"})
		Expect(install.Timeout).To(Equal(30 * time.Second))

		for _, bad := range []string{"-5m", "0s", "soon"} {
			_, ok := capHelmTimeout(bad)
			Expect(ok).To(BeFalse(), bad)
		}
	})

	It("gives a hub release's lock back when its uninstall panics", func() {
		p := installProviderWithFake(fakeActionConfig())
		func() {
			defer func() { _ = recover() }()
			// an empty action config makes Helm's uninstall panic
			_ = p.uninstallLocked(context.Background(), &action.Configuration{}, "team-a", "rel", "team-a")
		}()
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		unlock, err := p.releaseLocks.acquire(ctx, releaseCacheKey(pkgmulticluster.Local, "team-a", "rel"))
		Expect(err).NotTo(HaveOccurred())
		unlock()
	})

	It("does not start a dry-run render whose caller gave up during the version lookup, and frees its slot", func() {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		// The cluster answers the version request only after the caller has given up.
		apiServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			cancel()
			http.Error(w, "gone", http.StatusServiceUnavailable)
		}))
		defer apiServer.Close()
		p := NewProviderWithConfig(nil)
		defer p.Close()
		p.helmClient.KubeAPIServer = apiServer.URL
		var started atomic.Bool
		DeferCleanup(func() { dryRunRenderStarted = func(string) {} })
		dryRunRenderStarted = func(string) { started.Store(true) }

		_, _, err := p.dryRunRender(ctx, minimalChart("c", "1.0.0"), "r", "ns", map[string]interface{}{}, nil, nil)
		Expect(err).To(MatchError(ContainSubstring("not starting the dry-run render")))
		Expect(started.Load()).To(BeFalse(), "the render started")
		Expect(dryRunSlots).To(BeEmpty(), "the slot was not given back")
	})

	It("stops waiting for a dry-run render that outlives the caller's context", func() {
		p := NewProviderWithConfig(nil)
		ch := minimalChart("loop", "1.0.0")
		// About half a second of CPU: long past the deadline below, short enough not to slow
		// the timing-sensitive specs that run after it.
		ch.Templates = []*chart.File{{Name: "templates/loop.yaml", Data: []byte("{{- range until 5000000 }}{{ end }}\n")}}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		// The caller gives up once the render has really started.
		started := make(chan struct{})
		DeferCleanup(func() { dryRunRenderStarted = func(string) {} })
		once := sync.OnceFunc(func() { close(started) })
		dryRunRenderStarted = func(string) { once() }
		go func() {
			defer GinkgoRecover()
			Eventually(started, 30*time.Second).Should(BeClosed())
			cancel()
		}()
		_, _, err := p.dryRunRender(ctx, ch, "r", "ns", map[string]interface{}{}, nil, nil)
		Expect(err).To(MatchError(ContainSubstring("keeps running in the background")))
		Expect(len(dryRunSlots)).To(Equal(1), "the abandoned render still holds its slot")

		// Wait for the abandoned render to give its slot back, which also keeps its CPU and
		// garbage out of the timing-sensitive specs.
		Eventually(func() int { return len(dryRunSlots) }, 30*time.Second, 20*time.Millisecond).Should(BeZero())
	})
})

// blockingKube is Helm's printing fake whose Build waits until block is closed, standing in for
// an uninstall that never finishes.
type blockingKube struct {
	*kubefake.PrintingKubeClient
	block chan struct{}
}

func (b *blockingKube) Build(r io.Reader, validate bool) (kube.ResourceList, error) {
	<-b.block
	return b.PrintingKubeClient.Build(r, validate)
}
