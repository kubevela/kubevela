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
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	velatypes "github.com/oam-dev/kubevela/apis/types"
	pkgaddon "github.com/oam-dev/kubevela/pkg/addon"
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

		It("vela addon disable refuses while another addon depends on it", func() {
			skipUnlessHostReachesCluster(addonRegistry, "vela addon disable")
			dependent := randomName("cond-dependent")
			stand := &v1beta1.Application{
				ObjectMeta: metav1.ObjectMeta{Name: "addon-" + dependent, Namespace: systemNS, Labels: map[string]string{oam.LabelAddonName: dependent}},
				Spec: v1beta1.ApplicationSpec{Components: []common.ApplicationComponent{{
					Name: "nothing", Type: "k8s-objects", Properties: rawExtension(map[string]interface{}{"objects": []interface{}{}}),
				}}},
			}
			Expect(pkgaddon.RecordPlan(stand, &pkgaddon.Plan{
				Addon: dependent, Version: "1.0.0", Scenarios: map[string]bool{"flux": true},
				Dependencies: []pkgaddon.PlannedDependency{{Name: scope.Text("cond-addon"), From: pkgaddon.MetadataCUEFileName, Scenarios: []string{"flux"}}},
			})).Should(Succeed())
			Expect(k8sClient.Create(ctx, stand)).Should(Succeed())
			DeferCleanup(func() {
				deleteApp(ctx, systemNS, stand.Name)
				waitAppGone(ctx, systemNS, stand.Name, reconcileWait)
			})

			out, err := runVela("addon", "disable", scope.Text("cond-addon"))
			Expect(err).Should(HaveOccurred(), "output:\n%s", out)
			Expect(out).Should(ContainSubstring(fmt.Sprintf("addon %s depends on %s (scenario flux); disable %s first, or use --force", dependent, scope.Text("cond-addon"), dependent)))
			Expect(isNotFound(ctx, &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: addonApp, Namespace: systemNS}})).Should(BeFalse(), "a refused disable leaves the addon enabled")
		})

		It("vela addon disable removes the addon the CLI enabled", func() {
			skipUnlessHostReachesCluster(addonRegistry, "vela addon disable")
			runVelaSucceed("addon", "disable", scope.Text("cond-addon"))
			waitAppGone(ctx, systemNS, addonApp, reconcileWait)
		})
	})

	// --- Scenario 34 ---
	// drop-suite 1.0.0 ships drop-keep and drop-gone; 2.0.0 no longer ships
	// drop-gone. Dropped from the addon, it follows the rule for a definition
	// a scenario leaves out: kept, deprecated, while an Application uses it.
	Context("a definition the new version no longer ships is kept, deprecated, while in use (scenario 34)", Ordered, Label("addon-crate-scenario-34"), func() {
		scope := scenarioScopes["34"]
		const appName, consumer = "drop-app", "drop-consumer"
		var addon, addonApp, gone, keep, by string
		BeforeAll(func() {
			addon, addonApp = scope.Text("drop-suite"), scope.Text("addon-drop-suite")
			gone, keep = scope.Text("drop-gone"), scope.Text("drop-keep")
			by = oam.DeprecatedByAddon(addon, "2.0.0")
			scope.prepare(ctx)
		})
		AfterAll(func() {
			deleteApp(ctx, scope.Namespace, consumer)
			waitAppGone(ctx, scope.Namespace, consumer, reconcileWait)
			_, _ = runVela("addon", "disable", addon, "-f")
			scope.uninstall(ctx, appName, addonApp)
		})

		createConsumer := func() {
			app := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: consumer, Namespace: scope.Namespace}}
			app.Spec.Components = []common.ApplicationComponent{{
				Name: consumer, Type: "k8s-objects",
				Properties: rawExtension(map[string]interface{}{"objects": []interface{}{map[string]interface{}{
					"apiVersion": "v1", "kind": "ConfigMap", "metadata": map[string]interface{}{"name": consumer}, "data": map[string]interface{}{"k": "v"},
				}}}),
				Traits: []common.ApplicationTrait{{Type: keep}, {Type: gone}},
			}}
			Expect(k8sClient.Create(ctx, app)).Should(Succeed())
			waitAppRunning(ctx, scope.Namespace, consumer, reconcileWait)
		}
		deprecated := func(g Gomega) {
			def, err := getTraitDefinition(ctx, systemNS, gone)
			g.Expect(err).ShouldNot(HaveOccurred())
			g.Expect(def.Labels).Should(HaveKeyWithValue(oam.LabelDefinitionDeprecated, "true"))
			g.Expect(def.Annotations).Should(HaveKeyWithValue(oam.AnnotationDefinitionDeprecatedBy, by))
		}
		statusRow := func() string {
			return fmt.Sprintf("TraitDefinition %s: left out by %s, used by %s/%s", gone, oam.DefinitionLifecycle{By: by}.ByText(), scope.Namespace, consumer)
		}

		It("installs 1.0.0 with both traits, which a consumer uses", func() {
			Expect(k8sClient.Create(ctx, scope.addonApplication(appName, addon, "1.0.0", nil))).Should(Succeed())
			waitAppRunning(ctx, scope.Namespace, appName, reconcileWait)
			waitAppRunning(ctx, systemNS, addonApp, reconcileWait)
			for _, name := range []string{keep, gone} {
				_, err := getTraitDefinition(ctx, systemNS, name)
				Expect(err).ShouldNot(HaveOccurred())
			}
			createConsumer()
		})

		It("2.0.0 no longer ships drop-gone: the consumer keeps it, deprecated, and drop-keep is untouched", func() {
			scope.setAddonVersion(ctx, appName, "2.0.0")
			Eventually(func(g Gomega) {
				g.Expect(getAppG(g, ctx, systemNS, addonApp).Labels).Should(HaveKeyWithValue(oam.LabelAddonVersion, "2.0.0"))
			}, reconcileWait, pollInterval).Should(Succeed())
			waitAppRunning(ctx, scope.Namespace, appName, reconcileWait)
			Eventually(deprecated, reconcileWait, pollInterval).Should(Succeed())
			Consistently(deprecated, shortWait, pollInterval).Should(Succeed(), "the addon Application's ResourceTracker does not collect it")
			def, err := getTraitDefinition(ctx, systemNS, keep)
			Expect(err).ShouldNot(HaveOccurred())
			Expect(def.Labels).ShouldNot(HaveKey(oam.LabelDefinitionDeprecated))

			bumpPublishVersion(ctx, scope.Namespace, consumer, "after-2.0.0")
			waitAppRunning(ctx, scope.Namespace, consumer, reconcileWait)
		})

		It("vela addon status lists it among the deprecated definitions, with its user", func() {
			skipUnlessHostReachesCluster(addonRegistry, "vela addon status")
			out := runVelaSucceed("addon", "status", addon)
			Expect(out).Should(ContainSubstring("Deprecated definitions"))
			Expect(out).Should(ContainSubstring(statusRow()))
		})

		It("drop-gone goes on the addon's next render once nothing uses it", func() {
			deleteApp(ctx, scope.Namespace, consumer)
			waitAppGone(ctx, scope.Namespace, consumer, reconcileWait)
			// The addon component is unchanged, so its Application is revised
			// by hand for the addon to render again.
			bumpPublishVersion(ctx, scope.Namespace, appName, "after-drop-consumer")
			waitGone(ctx, traitDefinitionObj(systemNS, gone), reconcileWait)
			_, err := getTraitDefinition(ctx, systemNS, keep)
			Expect(err).ShouldNot(HaveOccurred())
		})

		It("vela addon upgrade keeps it deprecated too, and prints it", func() {
			skipUnlessHostReachesCluster(addonRegistry, "vela addon enable")
			scope.uninstall(ctx, appName, addonApp)
			runVelaSucceed("addon", "enable", addonRegistryName+"/"+addon, "--version", "1.0.0", "-y")
			waitAppRunning(ctx, systemNS, addonApp, reconcileWait)
			createConsumer()

			out := runVelaSucceed("addon", "upgrade", addonRegistryName+"/"+addon, "--version", "2.0.0")
			Expect(out).Should(ContainSubstring("Deprecated definitions"))
			Expect(out).Should(ContainSubstring(statusRow()))
			Eventually(deprecated, shortWait, pollInterval).Should(Succeed())
			Expect(mustGetApp(ctx, systemNS, addonApp).Labels).Should(HaveKeyWithValue(oam.LabelAddonVersion, "2.0.0"))
		})

		It("vela addon disable refuses while an Application uses drop-gone alone", func() {
			skipUnlessHostReachesCluster(addonRegistry, "vela addon disable")
			updateApp(ctx, scope.Namespace, consumer, func(app *v1beta1.Application) {
				app.Spec.Components[0].Traits = []common.ApplicationTrait{{Type: gone}}
			})
			waitAppRunning(ctx, scope.Namespace, consumer, reconcileWait)

			out, err := runVela("addon", "disable", addon)
			Expect(err).Should(HaveOccurred(), "output:\n%s", out)
			Expect(out).Should(ContainSubstring(fmt.Sprintf("this addon is being used by: %s/%s applications", scope.Namespace, consumer)))
			Expect(isNotFound(ctx, &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: addonApp, Namespace: systemNS}})).Should(BeFalse(), "a refused disable leaves the addon enabled")
			Eventually(deprecated, shortWait, pollInterval).Should(Succeed())
		})
	})

	// --- Scenario 35 ---
	// swap-suite 1.0.0 ships swap-old; 1.1.0 ships swap-new, which declares
	// replaces: ["swap-old"]. An Application naming swap-old renders through
	// swap-new on a fresh install of 1.1.0. Across the upgrade an Application
	// naming swap-old moves to swap-new, while one pinned to swap-old@v1 keeps
	// swap-old installed and keeps rendering it.
	Context("a definition replacing an older name (scenario 35)", Ordered, Label("addon-crate-scenario-35"), func() {
		scope := scenarioScopes["35"]
		const appName, consumer, pinnedConsumer = "swap-app", "swap-consumer", "swap-pinned"
		var addon, addonApp, oldName, newName string
		BeforeAll(func() {
			addon, addonApp = scope.Text("swap-suite"), scope.Text("addon-swap-suite")
			oldName, newName = scope.Text("swap-old"), scope.Text("swap-new")
			scope.prepare(ctx)
		})
		AfterAll(func() {
			for _, name := range []string{consumer, pinnedConsumer} {
				deleteApp(ctx, scope.Namespace, name)
				waitAppGone(ctx, scope.Namespace, name, reconcileWait)
			}
			scope.uninstall(ctx, appName, addonApp)
		})

		createConsumerOf := func(name, traitType string) {
			app := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: scope.Namespace}}
			app.Spec.Components = []common.ApplicationComponent{{
				Name: name, Type: "k8s-objects",
				Properties: rawExtension(map[string]interface{}{"objects": []interface{}{map[string]interface{}{
					"apiVersion": "v1", "kind": "ConfigMap", "metadata": map[string]interface{}{"name": name}, "data": map[string]interface{}{"k": "v"},
				}}}),
				Traits: []common.ApplicationTrait{{Type: traitType}},
			}}
			Expect(k8sClient.Create(ctx, app)).Should(Succeed())
			waitAppRunning(ctx, scope.Namespace, name, reconcileWait)
		}
		createConsumer := func() { createConsumerOf(consumer, oldName) }
		rendersWithFor := func(name, value string) {
			Eventually(func(g Gomega) {
				cm, err := getConfigMap(ctx, scope.Namespace, name)
				g.Expect(err).ShouldNot(HaveOccurred())
				g.Expect(cm.Labels).Should(HaveKeyWithValue("swap", value))
			}, reconcileWait, pollInterval).Should(Succeed())
		}
		rendersWith := func(value string) { rendersWithFor(consumer, value) }
		recordsTheReplacement := func() {
			want := fmt.Sprintf("type %q is redirected to %q", oldName, newName)
			// Events outlive an Application, so only the current one's count.
			uid := mustGetApp(ctx, scope.Namespace, consumer).UID
			Eventually(func(g Gomega) {
				events := &corev1.EventList{}
				g.Expect(k8sClient.List(ctx, events, client.InNamespace(scope.Namespace))).Should(Succeed())
				var messages []string
				for _, e := range events.Items {
					if e.InvolvedObject.UID == uid && e.Reason == velatypes.ReasonTypeRedirected {
						messages = append(messages, e.Message)
					}
				}
				g.Expect(messages).Should(ContainElement(want))
			}, reconcileWait, pollInterval).Should(Succeed())
			Eventually(func(g Gomega) {
				app := getAppG(g, ctx, scope.Namespace, consumer)
				var redirected []string
				for _, c := range app.Status.Conditions {
					if c.Type == "Redirected" && c.Status == corev1.ConditionTrue && c.Reason == velatypes.ReasonTypeRedirected {
						redirected = append(redirected, c.Message)
					}
				}
				g.Expect(redirected).Should(Equal([]string{fmt.Sprintf("trait %q is redirected to %q", oldName, newName)}))
			}, reconcileWait, pollInterval).Should(Succeed())
		}

		It("a fresh install of 1.1.0 stamps what swap-new replaces", func() {
			Expect(k8sClient.Create(ctx, scope.addonApplication(appName, addon, "1.1.0", nil))).Should(Succeed())
			waitAppRunning(ctx, scope.Namespace, appName, reconcileWait)
			waitAppRunning(ctx, systemNS, addonApp, reconcileWait)
			def, err := getTraitDefinition(ctx, systemNS, newName)
			Expect(err).ShouldNot(HaveOccurred())
			Expect(def.Annotations).Should(HaveKeyWithValue(velatypes.AnnoDefinitionReplaces, oldName))
			Expect(def.Labels).Should(HaveKeyWithValue(velatypes.LabelDefinitionReplacesPrefix+oldName, "true"))
			Expect(isNotFound(ctx, traitDefinitionObj(systemNS, oldName))).Should(BeTrue())
		})

		It("an Application naming swap-old renders through swap-new, and says so", func() {
			createConsumer()
			rendersWith("new")
			recordsTheReplacement()
		})

		It("installs 1.0.0 afresh: the Application renders swap-old itself", func() {
			deleteApp(ctx, scope.Namespace, consumer)
			waitAppGone(ctx, scope.Namespace, consumer, reconcileWait)
			scope.uninstall(ctx, appName, addonApp)
			waitGone(ctx, traitDefinitionObj(systemNS, newName), reconcileWait)

			Expect(k8sClient.Create(ctx, scope.addonApplication(appName, addon, "1.0.0", nil))).Should(Succeed())
			waitAppRunning(ctx, scope.Namespace, appName, reconcileWait)
			waitAppRunning(ctx, systemNS, addonApp, reconcileWait)
			createConsumer()
			rendersWith("old")
			createConsumerOf(pinnedConsumer, oldName+"@v1")
			rendersWithFor(pinnedConsumer, "old")
		})

		It("the upgrade to 1.1.0 moves the Application naming swap-old to swap-new, and keeps swap-old for the pinned one", func() {
			scope.setAddonVersion(ctx, appName, "1.1.0")
			Eventually(func(g Gomega) {
				g.Expect(getAppG(g, ctx, systemNS, addonApp).Labels).Should(HaveKeyWithValue(oam.LabelAddonVersion, "1.1.0"))
			}, reconcileWait, pollInterval).Should(Succeed())
			waitAppRunning(ctx, scope.Namespace, appName, reconcileWait)
			waitAppRunning(ctx, systemNS, addonApp, reconcileWait)
			_, err := getTraitDefinition(ctx, systemNS, newName)
			Expect(err).ShouldNot(HaveOccurred())
			_, err = getTraitDefinition(ctx, systemNS, oldName)
			Expect(err).ShouldNot(HaveOccurred(), "swap-old is kept while an Application pins it")

			bumpPublishVersion(ctx, scope.Namespace, consumer, "after-1.1.0")
			waitAppRunning(ctx, scope.Namespace, consumer, reconcileWait)
			rendersWith("new")
			recordsTheReplacement()

			bumpPublishVersion(ctx, scope.Namespace, pinnedConsumer, "after-1.1.0")
			waitAppRunning(ctx, scope.Namespace, pinnedConsumer, reconcileWait)
			rendersWithFor(pinnedConsumer, "old")
		})
	})
})
