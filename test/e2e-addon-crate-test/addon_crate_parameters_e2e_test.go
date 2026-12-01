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

package addoncratetest

import (
	"context"
	"fmt"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	veltypes "github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/oam"
)

var _ = Describe("An imported crate's parameters and lines", func() {
	ctx := context.Background()

	// --- Scenario 33 ---
	// param-suite imports param-kit and passes it a tier from metadata.cue.
	// The addon's own parameter takes any string; param-kit's schema takes
	// standard or premium, so the CLI fetches the crate to refuse anything
	// else before it installs. param-kit 2.0.0 drops its v2 line, which an
	// Application uses: the line stays, with the auxiliary object it was
	// installed with, until nothing uses it.
	Context("an imported crate's parameters are checked when planned, and a dropped line keeps its auxiliary objects (scenario 33)", Ordered, Label("addon-crate-scenario-33"), func() {
		scope := scenarioScopes["33"]
		const consumer = "dial-consumer"
		var appName, addonApp, crateApp, addonRef, testNS string
		BeforeAll(func() {
			appName, testNS = scope.Text("param-suite"), scope.Namespace
			addonApp, crateApp = scope.Text("addon-param-suite"), scope.Text("crate-param-kit")
			addonRef = addonRegistryName + "/" + scope.Text("param-suite")
			scope.prepare(ctx)
		})
		AfterAll(func() {
			deleteApp(ctx, testNS, consumer)
			waitAppGone(ctx, testNS, consumer, reconcileWait)
			scope.uninstall(ctx, appName, addonApp, crateApp)
		})
		refused := func() string {
			return fmt.Sprintf("addon %s: crate %s parameters: tier: ", scope.Text("param-suite"), scope.Text("param-kit"))
		}

		It("vela addon plan refuses a tier the crate's schema does not take, naming the addon, crate and field", func() {
			skipUnlessHostReachesCluster(addonRegistry, "vela addon plan")
			skipUnlessHostReachesCluster(crateRegistry, "vela addon plan (a client-side crate fetch through the stored registry record)")
			out, err := runVela("addon", "plan", addonRef, "--version", "1.0.0", "tier=gold")
			Expect(err).Should(HaveOccurred(), out)
			Expect(out).Should(ContainSubstring(refused()))
		})

		It("vela addon plan --offline fetches no crate and leaves the check to the enable", func() {
			skipUnlessHostReachesCluster(addonRegistry, "vela addon plan")
			out := runVelaSucceed("addon", "plan", addonRef, "--version", "1.0.0", "tier=gold", "--offline")
			Expect(out).Should(ContainSubstring(fmt.Sprintf("Note: --offline fetches no crates, so the parameters of crate %s are checked when the addon is enabled", scope.Text("param-kit"))))
		})

		It("vela addon enable --dry-run refuses it too, and installs nothing", func() {
			skipUnlessHostReachesCluster(addonRegistry, "vela addon enable")
			skipUnlessHostReachesCluster(crateRegistry, "vela addon enable (a client-side crate fetch through the stored registry record)")
			out, err := runVela("addon", "enable", addonRef, "--version", "1.0.0", "tier=gold", "--dry-run")
			Expect(err).Should(HaveOccurred(), out)
			Expect(out).Should(ContainSubstring(refused()))
			Expect(isNotFound(ctx, &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: addonApp, Namespace: systemNS}})).Should(BeTrue())
		})

		It("vela addon enable --dry-run takes a tier the crate's schema does", func() {
			skipUnlessHostReachesCluster(addonRegistry, "vela addon enable")
			skipUnlessHostReachesCluster(crateRegistry, "vela addon enable (a client-side crate fetch through the stored registry record)")
			out := runVelaSucceed("addon", "enable", addonRef, "--version", "1.0.0", "tier=premium", "--dry-run")
			Expect(out).Should(ContainSubstring(fmt.Sprintf("%s: parameters tier=premium", scope.Text("param-kit"))))
		})

		It("installs param-kit 1.0.0 with its v2 line and that line's auxiliary object", func() {
			Expect(k8sClient.Create(ctx, scope.addonApplication(appName, scope.Text("param-suite"), "1.0.0", nil))).Should(Succeed())
			waitAppRunning(ctx, testNS, appName, installWait)
			waitAppRunning(ctx, systemNS, crateApp, shortWait)
			_, err := getConfigMap(ctx, testNS, scope.Text("param-kit-v2-config"))
			Expect(err).ShouldNot(HaveOccurred())

			app := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: consumer, Namespace: testNS}}
			app.Spec.Components = []common.ApplicationComponent{{Name: consumer, Type: scope.Text("param-kit/v2/dial")}}
			Expect(k8sClient.Create(ctx, app)).Should(Succeed())
			waitAppRunning(ctx, testNS, consumer, reconcileWait)
		})

		It("2.0.0 drops v2: the consumer keeps the line, deprecated, and its auxiliary object stays applied", func() {
			scope.setAddonVersion(ctx, appName, "2.0.0")
			Eventually(func(g Gomega) {
				app := getAppG(g, ctx, systemNS, crateApp)
				g.Expect(app.Annotations).Should(HaveKeyWithValue(veltypes.AnnoDefinitionCrateVersion, "2.0.0"))
				g.Expect(componentNames(app)).Should(ContainElements(scope.Text("param-kit-v2-aux"), scope.Text("param-kit-v2-defs")))
			}, installWait, pollInterval).Should(Succeed())
			waitAppRunning(ctx, systemNS, crateApp, reconcileWait)
			def, err := getComponentDefinition(ctx, testNS, scope.Text("param-kit-v2-dial"))
			Expect(err).ShouldNot(HaveOccurred())
			Expect(def.Labels).Should(HaveKeyWithValue(oam.LabelDefinitionDeprecated, "true"))
			Consistently(func() error {
				_, err := getConfigMap(ctx, testNS, scope.Text("param-kit-v2-config"))
				return err
			}, shortWait, pollInterval).Should(Succeed(), "the kept line's auxiliary object is not collected")
		})

		It("the line and its auxiliary object go on the next render once nothing uses it", func() {
			deleteApp(ctx, testNS, consumer)
			waitAppGone(ctx, testNS, consumer, reconcileWait)
			// The crate component is unchanged, so the addon Application is
			// revised by hand for the crate to render again.
			bumpPublishVersion(ctx, systemNS, addonApp, "after-dial-consumer")
			Eventually(func(g Gomega) {
				g.Expect(componentNames(getAppG(g, ctx, systemNS, crateApp))).ShouldNot(ContainElement(scope.Text("param-kit-v2-aux")))
			}, installWait, pollInterval).Should(Succeed())
			waitGone(ctx, componentDefinitionObj(testNS, scope.Text("param-kit-v2-dial")), reconcileWait)
			waitGone(ctx, configMapObj(testNS, scope.Text("param-kit-v2-config")), reconcileWait)
		})
	})
})
