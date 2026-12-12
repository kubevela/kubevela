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
	"os"
	"path/filepath"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/yaml"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	veltypes "github.com/oam-dev/kubevela/apis/types"
	pkgcrate "github.com/oam-dev/kubevela/pkg/crate"
)

var _ = Describe("Crates deployed from a directory", func() {
	ctx := context.Background()

	// --- Scenario 32 ---
	// vela crate deploy ./widget-kit renders the crate on the test machine and
	// applies crate-widget-kit-deploy holding the rendered crate Application in
	// a k8s-objects component, as an addon's inline crate is. That component
	// writes the crate Application into vela-system, which only an Application
	// in vela-system may do, so the scenario deploys with -n vela-system (and
	// checks that a deploy from its own namespace is refused). The scenario
	// works on a copy of the fixture, so it can edit a definition and deploy
	// again. widget-kit 1.0.0 is also published, for the registry deploy that
	// replaces the local one at the end.
	Context("vela crate deploy from a crate directory (scenario 32)", Ordered, Label("addon-crate-scenario-32"), func() {
		scope := scenarioScopes["32"]
		var testNS, crateName, deployApp, crateApp, dir string
		readSource := func() pkgcrate.Source {
			var source pkgcrate.Source
			annotation := mustGetApp(ctx, systemNS, crateApp).Annotations[veltypes.AnnoCrateOrigin]
			Expect(json.Unmarshal([]byte(annotation), &source)).Should(Succeed(), annotation)
			return source
		}
		BeforeAll(func() {
			testNS, crateName = scope.Namespace, scope.Text("widget-kit")
			deployApp, crateApp = "crate-"+crateName+"-deploy", scope.Text(fixtureCrateWidgetKit)
			scope.prepare(ctx)
			dir = filepath.Join(GinkgoT().TempDir(), "widget-kit")
			Expect(copyDir(scope.Path("crates", "widget-kit-1.0.0"), dir)).To(Succeed())

			By("a deploy from the scenario's own namespace is refused: it would write the crate Application into vela-system")
			out, err := runVela("crate", "deploy", dir, "-n", testNS, "--timeout", "30s")
			Expect(err).Should(HaveOccurred(), out)
			// The admission webhook renders the Application and refuses it, so the
			// CLI reports it; should it be admitted, dispatch refuses it instead.
			if !strings.Contains(out, "reserved for the system") {
				Eventually(func(g Gomega) {
					app, err := getApp(ctx, testNS, deployApp)
					g.Expect(err).ShouldNot(HaveOccurred(), out)
					g.Expect(appStatusText(app)).Should(ContainSubstring("reserved for the system"))
				}, shortWait, pollInterval).Should(Succeed())
			}
			_, err = getApp(ctx, systemNS, crateApp)
			Expect(apierrors.IsNotFound(err)).Should(BeTrue(), "the refused deploy wrote no crate Application: %v", err)
			deleteApp(ctx, testNS, deployApp)
			waitAppGone(ctx, testNS, deployApp, reconcileWait)

			By("deploying from vela-system")
			// The deploy Application lives in vela-system, which the scope's
			// cleanup does not sweep. Registered after prepare, so it runs first
			// and the crate Application is gone before the scope's cleanup waits.
			DeferCleanup(func() {
				deleteApp(ctx, systemNS, deployApp)
				waitAppGone(ctx, systemNS, deployApp, reconcileWait)
			})
			out = runVelaSucceed("crate", "deploy", dir, "-n", systemNS, "--timeout", installWait.String())
			Expect(out).Should(ContainSubstring("Applied Application " + systemNS + "/" + deployApp))
			Expect(out).Should(ContainSubstring(`Crate "` + crateName + `" (version 1.0.0) is installed in namespace "` + systemNS + `"`))
		})

		It("installs the crate through a k8s-objects component, with no type: crate component or registry", func() {
			app := mustGetApp(ctx, systemNS, deployApp)
			Expect(componentNames(app)).Should(Equal([]string{crateName}))
			Expect(app.Spec.Components[0].Type).Should(Equal("k8s-objects"))
			Expect(componentNames(mustGetApp(ctx, systemNS, crateApp))).Should(Equal(scope.Texts(fixtureWidgetKitTiers)))
			Expect(crateDefinitionNames(ctx, systemNS, crateName)).Should(ConsistOf(scope.Texts(fixtureWidgetKitDefinitions)))
		})

		It("records the local registry, which vela crate describe shows", func() {
			source := readSource()
			Expect(source.Name).Should(Equal(crateName))
			Expect(source.Version).Should(Equal("1.0.0"))
			Expect(source.Registry).Should(Equal("local"))
			Expect(runVelaSucceed("crate", "describe", crateName)).Should(ContainSubstring("Registry: local"))
		})

		It("updates a definition in place when the directory is deployed again after an edit", func() {
			file := filepath.Join(dir, "v1", "definitions", "widget.cue")
			data, err := os.ReadFile(filepath.Clean(file))
			Expect(err).ShouldNot(HaveOccurred())
			Expect(string(data)).Should(ContainSubstring("a Widget custom resource plus a ConfigMap card"))
			edited := strings.Replace(string(data), "a Widget custom resource plus a ConfigMap card", "edited in place", 1)
			Expect(os.WriteFile(file, []byte(edited), 0o600)).To(Succeed())

			runVelaSucceed("crate", "deploy", dir, "-n", systemNS, "--timeout", installWait.String())
			Eventually(func(g Gomega) {
				cd, err := getComponentDefinition(ctx, systemNS, scope.Text("widget-kit-v1-widget"))
				g.Expect(err).ShouldNot(HaveOccurred())
				g.Expect(cd.Annotations[veltypes.AnnoDefinitionDescription]).Should(HaveSuffix("edited in place."))
			}, shortWait, pollInterval).Should(Succeed())
		})

		It("refuses --no-auxiliary while the crate's auxiliary resources are installed", func() {
			out, err := runVela("crate", "deploy", dir, "-n", systemNS, "--no-auxiliary", "--dry-run")
			Expect(err).Should(HaveOccurred(), out)
			Expect(out).Should(ContainSubstring("crate " + crateName + " has auxiliary resources installed (tier " + scope.Text("widget-kit-aux") + "); --no-auxiliary would delete them"))
		})

		It("prints the Application installing only the line --line names", func() {
			out := runVelaSucceed("crate", "deploy", dir, "-n", systemNS, "--line", "v1", "--dry-run")
			var app v1beta1.Application
			Expect(yaml.Unmarshal([]byte(out), &app)).Should(Succeed(), out)
			owned := propertiesOf(app.Spec.Components[0].Properties)["objects"].([]interface{})[0].(map[string]interface{})
			var tiers []string
			for _, c := range owned["spec"].(map[string]interface{})["components"].([]interface{}) {
				tiers = append(tiers, c.(map[string]interface{})["name"].(string))
			}
			Expect(tiers).Should(Equal(scope.Texts([]string{"widget-kit-aux", "widget-kit-v1-aux", "widget-kit-v1-defs"})))
		})

		It("is replaced in place by a registry deploy of the same crate", func() {
			skipUnlessHostReachesCluster(crateRegistry, "vela crate deploy from a registry (a client-side fetch through the stored registry record)")
			runVelaSucceed("crate", "deploy", crateName, "--registry", crateRegistryName, "--version", "1.0.0", "-n", systemNS, "--timeout", installWait.String())
			app := mustGetApp(ctx, systemNS, deployApp)
			Expect(componentNames(app)).Should(Equal([]string{crateName}))
			Expect(app.Spec.Components[0].Type).Should(Equal("crate"))
			Expect(readSource().Registry).Should(Equal(crateRegistryName))
			Eventually(func(g Gomega) {
				cd, err := getComponentDefinition(ctx, systemNS, scope.Text("widget-kit-v1-widget"))
				g.Expect(err).ShouldNot(HaveOccurred())
				g.Expect(cd.Annotations[veltypes.AnnoDefinitionDescription]).ShouldNot(HaveSuffix("edited in place"))
			}, shortWait, pollInterval).Should(Succeed())
		})
	})
})
