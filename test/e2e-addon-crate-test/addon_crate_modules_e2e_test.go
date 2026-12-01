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
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	veltypes "github.com/oam-dev/kubevela/apis/types"
	pkgcrate "github.com/oam-dev/kubevela/pkg/crate"
)

// moduleLinesApplication uses kitweb from lines v1 and v2 of crate, named in
// Form 3.
func moduleLinesApplication(ns, name, crate string) *v1beta1.Application {
	component := func(line string) common.ApplicationComponent {
		return common.ApplicationComponent{Name: name + "-" + line, Type: crate + "/" + line + "/kitweb",
			Properties: rawExtension(map[string]interface{}{"message": line})}
	}
	return &v1beta1.Application{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
		Spec:       v1beta1.ApplicationSpec{Components: []common.ApplicationComponent{component("v1"), component("v2")}},
	}
}

var _ = Describe("Crate lines that install a definition module", func() {
	ctx := context.Background()

	// --- Scenario 25 ---
	// mod-defs is published at 1.0.0 and 2.0.0 with vela def publish-module.
	// mod-suite imports mod-kit, a published crate whose v1 and v2 name the
	// two versions, and imports the two versions as lines v1 and v2 of
	// mod-import with apiLine. vela-core fetches every module at render.
	Context("a crate's lines from two versions of one module, imported and by apiLine (scenario 25)", Ordered, Label("addon-crate-scenario-25"), func() {
		scope := scenarioScopes["25"]
		var appName, testNS string
		crates := map[string]string{}
		BeforeAll(func() {
			appName, testNS = scope.Text("mod-suite"), scope.Namespace
			for _, crate := range []string{"mod-kit", "mod-import"} {
				crates[crate] = scope.Text(crate)
			}
			scope.prepare(ctx)
			Expect(k8sClient.Create(ctx, scope.addonApplication(appName, scope.Text("mod-suite"), "1.0.0", nil))).Should(Succeed())
			waitAppRunning(ctx, testNS, appName, installWait)
			waitAppRunning(ctx, systemNS, scope.Text("addon-mod-suite"), shortWait)
			for _, crate := range crates {
				waitAppRunning(ctx, systemNS, "crate-"+crate, shortWait)
			}
		})

		It("installs each module's definitions as its line's, under the crate identity", func() {
			for _, crate := range crates {
				for _, line := range []string{"v1", "v2"} {
					name := crate + "-" + line + "-kitweb"
					def, err := getComponentDefinition(ctx, testNS, name)
					Expect(err).ShouldNot(HaveOccurred(), name)
					Expect(def.Spec.Crate).Should(Equal(crate), name)
					Expect(def.Spec.APIVersion).Should(Equal(line), name)
					Expect(def.Labels).Should(HaveKeyWithValue(veltypes.LabelDefinitionCrateAPIVersion, line), name)
				}
			}
		})

		It("records each line's module and version", func() {
			for crate, installed := range crates {
				app := mustGetApp(ctx, systemNS, "crate-"+installed)
				var sources map[string]pkgcrate.Source
				Expect(json.Unmarshal([]byte(app.Annotations[veltypes.AnnoDefinitionCrateSources]), &sources)).Should(Succeed(), crate)
				Expect(sources).Should(HaveLen(2), crate)
				for line, version := range map[string]string{"v1": "1.0.0", "v2": "2.0.0"} {
					Expect(sources[line].Name).Should(Equal(scope.Text("mod-defs")), crate)
					Expect(sources[line].Version).Should(Equal(version), crate)
					// The suite's registry is spelled http://, which names no revision:
					// only an oci:// registry reports a manifest digest.
					Expect(sources[line].Revision).Should(BeEmpty(), "%s %s", crate, line)
				}
			}
			Expect(mustGetApp(ctx, systemNS, "crate-"+crates["mod-import"]).Annotations).Should(
				HaveKeyWithValue(veltypes.AnnoDefinitionCrateVersion, "1.0.0"), "a module import's crate is at the addon's version")
		})

		It("runs an Application using both lines, each rendering its own module version", func() {
			for crate, installed := range crates {
				name := crate + "-app"
				app := moduleLinesApplication(testNS, name, installed)
				// The webhook reads definitions from a cache that can lag the crate install.
				Eventually(func() error { return k8sClient.Create(ctx, app.DeepCopy()) }, shortWait, pollInterval).Should(Succeed())
				waitAppRunning(ctx, testNS, name, reconcileWait)
				for line, version := range map[string]string{"v1": "1.0.0", "v2": "2.0.0"} {
					cm, err := getConfigMap(ctx, testNS, name+"-"+line)
					Expect(err).ShouldNot(HaveOccurred(), name+"-"+line)
					Expect(cm.Data).Should(HaveKeyWithValue("module", version), name+"-"+line)
					Expect(cm.Data).Should(HaveKeyWithValue("message", line), name+"-"+line)
				}
			}
		})
	})
})
