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
	"encoding/json"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	veltypes "github.com/oam-dev/kubevela/apis/types"
	pkgaddon "github.com/oam-dev/kubevela/pkg/addon"
	pkgcrate "github.com/oam-dev/kubevela/pkg/crate"
	"github.com/oam-dev/kubevela/pkg/registry/component"
)

var _ = Describe("Crates imported by a version range", func() {
	ctx := context.Background()

	// --- Scenario 26 ---
	// widget-kit is published at 1.0.0, 1.1.0 and 1.2.0. range-suite imports
	// it as ">=1.0.0 <1.2.0", so vela-core lists the tags and installs 1.1.0.
	// Git registries are exercised in test/e2e-crate-test, which deploys a
	// git server of its own.
	Context("an import by range installs the highest matching version (scenario 26)", Ordered, Label("addon-crate-scenario-26"), func() {
		scope := scenarioScopes["26"]
		const rng = ">=1.0.0 <1.2.0"
		var appName, testNS, crateWidgetKit string
		BeforeAll(func() {
			appName, testNS = scope.Text("range-suite"), scope.Namespace
			crateWidgetKit = scope.Text(fixtureCrateWidgetKit)
			scope.prepare(ctx)
			Expect(ociTags(crateRegistry.hostBase, scope.Text("crates/widget-kit"))).Should(ConsistOf("1.0.0", "1.1.0", "1.2.0"))
			Expect(k8sClient.Create(ctx, scope.addonApplication(appName, scope.Text("range-suite"), "1.0.0", nil))).Should(Succeed())
			waitAppRunning(ctx, testNS, appName, installWait)
			waitAppRunning(ctx, systemNS, crateWidgetKit, shortWait)
		})

		It("passes the range to the crate component and installs 1.1.0", func() {
			app := mustGetApp(ctx, systemNS, scope.Text("addon-range-suite"))
			Expect(propertiesOf(findComponent(app, crateWidgetKit).Properties)).Should(HaveKeyWithValue("version", rng))
			Expect(mustGetApp(ctx, systemNS, crateWidgetKit).Annotations).Should(HaveKeyWithValue(veltypes.AnnoDefinitionCrateVersion, "1.1.0"))
		})

		It("records the range and the version it resolved to", func() {
			var source pkgcrate.Source
			annotation := mustGetApp(ctx, systemNS, crateWidgetKit).Annotations[veltypes.AnnoDefinitionCrateSource]
			Expect(json.Unmarshal([]byte(annotation), &source)).Should(Succeed(), annotation)
			Expect(source.Name).Should(Equal(scope.Text("widget-kit")))
			Expect(source.Version).Should(Equal("1.1.0"))
			Expect(source.Range).Should(Equal(rng))
			Expect(source.Registry).Should(Equal(crateRegistryName))
			// The suite's registry is spelled http://, which names no revision:
			// only an oci:// registry reports a manifest digest.
			Expect(source.Revision).Should(BeEmpty())
		})
	})

	// --- Scenario 31 ---
	// widget-kit is uploaded at 1.0.0, 1.1.0 and 1.2.0 to the ChartMuseum the
	// addons are pushed to, registered only as the addon registry e2e-addons.
	// museum-suite imports it from there by range, so vela-core reads the
	// chart repository's index and installs 1.1.0.
	Context("a crate imported from a Helm chart repository added as an addon registry (scenario 31)", Ordered, Label("addon-crate-scenario-31"), func() {
		scope := scenarioScopes["31"]
		const rng = ">=1.0.0 <1.2.0"
		var appName, testNS, crateWidgetKit string
		BeforeAll(func() {
			appName, testNS = scope.Text("museum-suite"), scope.Namespace
			crateWidgetKit = scope.Text(fixtureCrateWidgetKit)
			scope.prepare(ctx)
			museum := pkgaddon.Registry{Name: addonRegistryName, Helm: &pkgaddon.HelmSource{URL: addonRegistry.host}}.AddedTo(pkgaddon.AddonRegistries)
			Expect(component.ListChartRepositoryVersions(ctx, museum, scope.Text("widget-kit"))).Should(ConsistOf("1.0.0", "1.1.0", "1.2.0"))
			Expect(k8sClient.Create(ctx, scope.addonApplication(appName, scope.Text("museum-suite"), "1.0.0", nil))).Should(Succeed())
			waitAppRunning(ctx, testNS, appName, installWait)
			waitAppRunning(ctx, systemNS, crateWidgetKit, shortWait)
		})

		It("installs 1.1.0 from the chart repository", func() {
			Expect(mustGetApp(ctx, systemNS, crateWidgetKit).Annotations).Should(HaveKeyWithValue(veltypes.AnnoDefinitionCrateVersion, "1.1.0"))
		})

		It("records the addon registry and the index digest as the revision", func() {
			var source pkgcrate.Source
			annotation := mustGetApp(ctx, systemNS, crateWidgetKit).Annotations[veltypes.AnnoDefinitionCrateSource]
			Expect(json.Unmarshal([]byte(annotation), &source)).Should(Succeed(), annotation)
			Expect(source.Name).Should(Equal(scope.Text("widget-kit")))
			Expect(source.Version).Should(Equal("1.1.0"))
			Expect(source.Range).Should(Equal(rng))
			Expect(source.Registry).Should(Equal(addonRegistryName))
			// ChartMuseum's index lists each chart's digest.
			Expect(source.Revision).Should(HavePrefix("1.1.0@"))
		})
	})
})
