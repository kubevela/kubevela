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

package app

import (
	"context"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	pkgmulticluster "github.com/kubevela/pkg/multicluster"
)

// writeCA replaces the CA file atomically, as the kubelet updates a mounted Secret.
// os.WriteFile truncates first, so a poll in between would read an empty, changed CA.
func writeCA(file, data string) {
	GinkgoHelper()
	tmp := file + ".tmp"
	Expect(os.WriteFile(tmp, []byte(data), 0o600)).To(Succeed())
	Expect(os.Rename(tmp, file)).To(Succeed())
}

var _ = Describe("watchCAFile", func() {
	var (
		file     string
		restarts *atomic.Int32
		restart  func()
		ctx      context.Context
		cancel   context.CancelFunc
	)

	BeforeEach(func() {
		file = filepath.Join(GinkgoT().TempDir(), "ca")
		writeCA(file, "old CA")
		// A fresh counter per spec: a watcher of an earlier spec may still be inside its
		// last poll after its context is cancelled, and must not count here.
		counter := &atomic.Int32{}
		restarts, restart = counter, func() { counter.Add(1) }
		ctx, cancel = context.WithCancel(context.Background())
		DeferCleanup(cancel)
	})

	It("restarts when the CA file changes", func() {
		Expect(watchCAFile(ctx, file, time.Millisecond, restart)).To(Succeed())
		Consistently(restarts.Load).WithTimeout(50 * time.Millisecond).Should(BeZero())
		writeCA(file, "new CA")
		Eventually(restarts.Load).Should(BeNumerically(">=", 1))
	})

	It("does not restart while the file cannot be read, and does when it comes back changed", func() {
		Expect(watchCAFile(ctx, file, time.Millisecond, restart)).To(Succeed())
		Expect(os.Remove(file)).To(Succeed())
		Consistently(restarts.Load).WithTimeout(50 * time.Millisecond).Should(BeZero())
		writeCA(file, "new CA")
		Eventually(restarts.Load).Should(BeNumerically(">=", 1))
	})

	It("does not restart when the same bytes are written again", func() {
		Expect(watchCAFile(ctx, file, time.Millisecond, restart)).To(Succeed())
		writeCA(file, "old CA")
		Consistently(restarts.Load).WithTimeout(100 * time.Millisecond).Should(BeZero())
	})

	It("fails when the CA file cannot be read at startup", func() {
		Expect(watchCAFile(ctx, filepath.Join(GinkgoT().TempDir(), "missing"), time.Millisecond, restart)).NotTo(Succeed())
	})
})

var _ = Describe("startGatewayCAWatcher", func() {
	var (
		file     string
		restarts *atomic.Int32
		restart  func()
		ctx      context.Context
		cancel   context.CancelFunc
	)

	BeforeEach(func() {
		file = filepath.Join(GinkgoT().TempDir(), "ca")
		writeCA(file, "old CA")
		// A fresh counter per spec: a watcher of an earlier spec may still be inside its
		// last poll after its context is cancelled, and must not count here.
		counter := &atomic.Int32{}
		restarts, restart = counter, func() { counter.Add(1) }
		ctx, cancel = context.WithCancel(context.Background())
		DeferCleanup(cancel)
		orig := servingCertResyncPeriod
		servingCertResyncPeriod = time.Millisecond
		DeferCleanup(func() { servingCertResyncPeriod = orig })
	})

	It("watches the CA file in direct mode and stops the process when it changes", func() {
		started, err := startGatewayCAWatcher(ctx, pkgmulticluster.ClusterGatewayClientOptions{URL: "https://gateway", CAFile: file}, restart)
		Expect(err).NotTo(HaveOccurred())
		Expect(started).To(BeTrue())
		writeCA(file, "new CA")
		Eventually(restarts.Load).Should(BeNumerically(">=", 1))
	})

	It("fails in direct mode when the CA file cannot be read", func() {
		_, err := startGatewayCAWatcher(ctx, pkgmulticluster.ClusterGatewayClientOptions{URL: "https://gateway", CAFile: file + ".missing"}, restart)
		Expect(err).To(HaveOccurred())
	})

	DescribeTable("watches nothing", func(opts pkgmulticluster.ClusterGatewayClientOptions) {
		started, err := startGatewayCAWatcher(ctx, opts, restart)
		Expect(err).NotTo(HaveOccurred())
		Expect(started).To(BeFalse())
		writeCA(file, "new CA")
		Consistently(restarts.Load).WithTimeout(50 * time.Millisecond).Should(BeZero())
	},
		Entry("through the aggregator, with no gateway URL", pkgmulticluster.ClusterGatewayClientOptions{CAFile: "unused"}),
		Entry("direct without a CA file", pkgmulticluster.ClusterGatewayClientOptions{URL: "https://gateway"}),
	)
})
