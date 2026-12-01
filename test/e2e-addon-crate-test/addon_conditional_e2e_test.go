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

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/oam"
)

// setAddonParameter sets one of the addon's parameters on the type: addon
// component, as a user changing the addon's configuration does.
func setAddonParameter(ctx context.Context, ns, name, key string, value interface{}) {
	updateApp(ctx, ns, name, func(app *v1beta1.Application) {
		props := propertiesOf(app.Spec.Components[0].Properties)
		params, _ := props["properties"].(map[string]interface{})
		if params == nil {
			params = map[string]interface{}{}
		}
		params[key] = value
		props["properties"] = params
		app.Spec.Components[0].Properties = rawExtension(props)
	})
}

var _ = Describe("Conditional addons", func() {
	ctx := context.Background()

	// --- Scenario 23 ---
	// cond-addon's metadata.cue installs cond-extra only in its extras
	// scenario. It also ships a workflow step its own workflow runs and a
	// component type naming a CRD it installs.
	Context("a conditional addon installs what its scenarios select (scenario 23)", Ordered, Label("addon-crate-scenario-23"), func() {
		scope := scenarioScopes["23"]
		const appName = "cond-app"
		var addonApp, note string
		BeforeAll(func() {
			addonApp = scope.Text("addon-cond-addon")
			note = scope.Text("cond-addon-note")
			scope.prepare(ctx)
		})
		AfterAll(func() {
			_, _ = runVela("addon", "disable", scope.Text("cond-addon"), "-f")
			scope.uninstall(ctx, appName, addonApp)
			_ = client.IgnoreNotFound(k8sClient.Delete(ctx, configMapObj(systemNS, note)))
		})

		planOf := func(g Gomega) string {
			return getAppG(g, ctx, systemNS, addonApp).Annotations[oam.AnnotationAddonPlan]
		}

		It("installs the base definitions and records the plan, leaving out extras", func() {
			Expect(k8sClient.Create(ctx, scope.addonApplication(appName, scope.Text("cond-addon"), "1.0.0", nil))).Should(Succeed())
			waitAppRunning(ctx, scope.Namespace, appName, reconcileWait)
			waitAppRunning(ctx, systemNS, addonApp, reconcileWait)
			_, err := getTraitDefinition(ctx, systemNS, scope.Text("cond-base"))
			Expect(err).ShouldNot(HaveOccurred())
			Expect(isNotFound(ctx, traitDefinitionObj(systemNS, scope.Text("cond-extra")))).Should(BeTrue(), "the extras scenario does not hold")
			Eventually(planOf, shortWait).Should(ContainSubstring(`"extras":false`))
		})

		It("runs the workflow step the addon ships in its own workflow", func() {
			Eventually(func(g Gomega) {
				cm, err := getConfigMap(ctx, systemNS, note)
				g.Expect(err).ShouldNot(HaveOccurred())
				g.Expect(cm.Data).Should(HaveKeyWithValue("ran", "yes"))
			}, reconcileWait).Should(Succeed())
		})

		It("serves a component type naming the CRD the addon installs", func() {
			thing := &v1beta1.Application{}
			thing.Name, thing.Namespace = "thing", scope.Namespace
			thing.Spec.Components = []common.ApplicationComponent{{Name: "thing", Type: scope.Text("cond-thing")}}
			Expect(k8sClient.Create(ctx, thing)).Should(Succeed())
			DeferCleanup(func() {
				deleteApp(ctx, scope.Namespace, "thing")
				waitAppGone(ctx, scope.Namespace, "thing", reconcileWait)
			})
			waitAppRunning(ctx, scope.Namespace, "thing", reconcileWait)
			obj, err := getUnstructured(ctx, schema.GroupVersionKind{Group: "cond.example.com", Version: "v1", Kind: "CondThing"}, scope.Namespace, "thing")
			Expect(err).ShouldNot(HaveOccurred())
			Expect(nestedString(obj, "spec", "note")).Should(Equal("hello"))
		})

		It("installs the extra trait once the extras scenario holds", func() {
			setAddonParameter(ctx, scope.Namespace, appName, "extras", true)
			Eventually(func(g Gomega) {
				_, err := getTraitDefinition(ctx, systemNS, scope.Text("cond-extra"))
				g.Expect(err).ShouldNot(HaveOccurred())
				g.Expect(planOf(g)).Should(ContainSubstring(`"extras":true`))
			}, reconcileWait).Should(Succeed())
			waitAppRunning(ctx, scope.Namespace, appName, reconcileWait)
		})

		It("prunes the extra trait when extras is turned off and nothing uses it", func() {
			setAddonParameter(ctx, scope.Namespace, appName, "extras", false)
			waitGone(ctx, traitDefinitionObj(systemNS, scope.Text("cond-extra")), reconcileWait)
			_, err := getTraitDefinition(ctx, systemNS, scope.Text("cond-base"))
			Expect(err).ShouldNot(HaveOccurred())
			waitAppRunning(ctx, scope.Namespace, appName, reconcileWait)
		})

		It("vela addon enable --dry-run prints the plan ahead of the objects", func() {
			skipUnlessHostReachesCluster(addonRegistry, "vela addon enable")
			scope.uninstall(ctx, appName, addonApp)
			out := runVelaSucceed("addon", "enable", addonRegistryName+"/"+scope.Text("cond-addon"), "--version", "1.0.0", "extras=true", "--dry-run")
			Expect(out).Should(ContainSubstring("# Plan for " + scope.Text("cond-addon") + " 1.0.0\n"))
			Expect(out).Should(ContainSubstring("#   Scenarios     extras (With the extra trait)\n"))
			Expect(out).Should(ContainSubstring("#   Requirements  vela >=1.12.0 ok\n"))
			Expect(out).Should(ContainSubstring("#   Definitions   all apply\n"))
			Expect(isNotFound(ctx, &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: addonApp, Namespace: systemNS}})).Should(BeTrue(), "a dry run installs nothing")
		})

		It("vela addon enable plans the same addon from its arguments", func() {
			skipUnlessHostReachesCluster(addonRegistry, "vela addon enable")
			runVelaSucceed("addon", "enable", addonRegistryName+"/"+scope.Text("cond-addon"), "--version", "1.0.0", "extras=true", "-y")
			waitAppRunning(ctx, systemNS, addonApp, reconcileWait)
			_, err := getTraitDefinition(ctx, systemNS, scope.Text("cond-extra"))
			Expect(err).ShouldNot(HaveOccurred())
			Expect(mustGetApp(ctx, systemNS, addonApp).Annotations[oam.AnnotationAddonPlan]).Should(ContainSubstring(`"extras":true`))
		})

		It("vela addon status -v shows the recorded plan", func() {
			skipUnlessHostReachesCluster(addonRegistry, "vela addon status")
			out := runVelaSucceed("addon", "status", scope.Text("cond-addon"), "-v")
			Expect(out).Should(ContainSubstring("Plan\n"))
			Expect(out).Should(ContainSubstring("  Scenarios     extras\n"))
			Expect(out).Should(ContainSubstring("  Definitions   all apply\n"))
		})

		It("vela addon disable removes the addon the CLI enabled", func() {
			skipUnlessHostReachesCluster(addonRegistry, "vela addon disable")
			runVelaSucceed("addon", "disable", scope.Text("cond-addon"))
			waitAppGone(ctx, systemNS, addonApp, reconcileWait)
		})
	})
})
