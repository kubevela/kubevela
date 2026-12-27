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
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8stypes "k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	veltypes "github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/oam"
)

// These scenarios repeat their external counterparts against a crate bundled
// inline under the addon's crates/<name>/ instead of imported from the crate
// registry. The inline fixtures are renamed copies (widget-kit-inline,
// kitinline.example.com, ...), so they never share an owned Application name
// or CRDs with the external ones. The two paths differ in two places, marked
// where they occur: an inline crate is dispatched as a type: k8s-objects
// component wrapping the already-rendered crate Application, and it reports
// generic health rather than an aggregated Ready:N/M count.

// fixtureWidgetKitInlineTiers and fixtureWidgetKitInlineDefinitions are the
// widget-kit-inline counterparts of fixtureWidgetKitTiers and
// fixtureWidgetKitDefinitions.
var fixtureWidgetKitInlineTiers = []string{"widget-kit-inline-aux", "widget-kit-inline-v1-aux", "widget-kit-inline-v1-defs", "widget-kit-inline-v2-aux", "widget-kit-inline-v2-defs"}
var fixtureWidgetKitInlineDefinitions = []string{"widget-kit-inline-v1-widget", "widget-kit-inline-v2-widget", "widget-kit-inline-v1-labeler", "widget-kit-inline-v1-note", "widget-kit-inline-v2-labeler"}

var _ = Describe("Addons that bundle crates inline", func() {
	ctx := context.Background()
	crd := func(name string) *apiextensionsv1.CustomResourceDefinition {
		return &apiextensionsv1.CustomResourceDefinition{ObjectMeta: metav1.ObjectMeta{Name: name}}
	}

	// --- Scenario 02i ---
	Context("single-crate addon install, inline crate (scenario 02i)", Ordered, Label("addon-crate-scenario-02i"), func() {
		scope := scenarioScopes["02i"]
		var widgetPlatformApp string
		var addonWidgetPlatform string
		var crateWidgetKit string
		var widgetsCRD string
		var widgetClassesCRD string
		var widgetKitTiers []string

		var widgetKitDefinitions []string
		var testNS string
		widgetGVK := widgetGVK
		widgetClassGVK := widgetClassGVK
		addonApplication := scope.addonApplication
		testdataPath := scope.Path
		uninstall := func(app, addon string, crates ...string) {
			scope.uninstall(ctx, app, addon, crates...)
		}
		BeforeAll(func() {
			widgetPlatformApp = scope.Text("widget-platform-inline")
			addonWidgetPlatform = scope.Text("addon-widget-platform-inline")
			crateWidgetKit = scope.Text("crate-widget-kit-inline")
			widgetsCRD = scope.Text("widgets.kitinline.example.com")
			widgetClassesCRD = scope.Text("widgetclasses.kitinline.example.com")
			widgetKitTiers = scope.Texts(fixtureWidgetKitInlineTiers)
			widgetKitDefinitions = scope.Texts(fixtureWidgetKitInlineDefinitions)
			testNS = scope.Namespace
			widgetGVK = scope.InlineGVK("Widget")
			widgetClassGVK = scope.InlineGVK("WidgetClass")
			scope.prepare(ctx)
		})

		BeforeAll(func() {
			By("installing widget-platform-inline 1.0.0 with addon parameters")
			Expect(k8sClient.Create(ctx, addonApplication(widgetPlatformApp, scope.Text("widget-platform-inline"), "1.0.0", map[string]interface{}{
				"greeting": "hello from scenario 02",
				"team":     "team-blue",
			}))).Should(Succeed())
			waitAppRunning(ctx, testNS, widgetPlatformApp, installWait)
			waitAppRunning(ctx, systemNS, addonWidgetPlatform, shortWait)
			waitAppRunning(ctx, systemNS, crateWidgetKit, shortWait)
		})

		It("level 1: the user Application reports the seven generated components healthy", func() {
			Eventually(func(g Gomega) {
				app := getAppG(g, ctx, testNS, widgetPlatformApp)
				svc := findService(app, scope.Text("widget-platform-inline"))
				g.Expect(svc).ShouldNot(BeNil(), appStatusText(app))
				g.Expect(svc.Healthy).Should(BeTrue(), svc.Message)
				g.Expect(svc.Message).Should(Equal("Ready:7/7"))
			}, shortWait, pollInterval).Should(Succeed())
		})

		It("level 2: the addon Application has the addon's components plus one generated crate component", func() {
			app := mustGetApp(ctx, systemNS, addonWidgetPlatform)

			By("labels naming the addon, its version, the registry that served it and the owning Application")
			Expect(app.Labels).Should(HaveKeyWithValue(oam.LabelAddonName, scope.Text("widget-platform-inline")))
			Expect(app.Labels).Should(HaveKeyWithValue(oam.LabelAddonVersion, "1.0.0"))
			Expect(app.Labels).Should(HaveKeyWithValue(oam.LabelAddonRegistry, addonRegistryName))
			Expect(app.Labels).Should(HaveKeyWithValue(oam.LabelAppName, widgetPlatformApp))
			Expect(app.Labels).Should(HaveKeyWithValue(oam.LabelAppNamespace, testNS))
			Expect(app.Labels).Should(HaveKeyWithValue(oam.LabelAppComponent, scope.Text("widget-platform-inline")))

			By("components in render order: template, resources, crate import, auxiliary groups")
			Expect(componentNames(app)).Should(Equal([]string{
				"platform-info", scope.Text("widget-platform-inline-resources"), "team-config", crateWidgetKit, "addon-definitions", "addon-secret", "addon-auxiliaries",
			}))
			Expect(findComponent(app, "platform-info").Type).Should(Equal("k8s-objects"))
			Expect(findComponent(app, "platform-info").DependsOn).Should(Equal([]string{scope.Text("widget-platform-inline-resources")}))
			Expect(findComponent(app, "team-config").DependsOn).Should(Equal([]string{scope.Text("widget-platform-inline-resources")}))

			By("the generated crate component depending on the resource components and the outputs, not on template components")
			crateComp := findComponent(app, crateWidgetKit)
			Expect(crateComp.DependsOn).Should(ConsistOf(scope.Text("widget-platform-inline-resources"), "team-config", "addon-auxiliaries"))
			// Divergence 1/2: an external crate component carries its {crate,
			// registry, version} request; an inline one has nothing to request.
			// It wraps the already-rendered crate Application, so its
			// properties are {objects: [<that Application>]}.
			Expect(crateComp.Type).Should(Equal("k8s-objects"))
			objs := propertiesOf(crateComp.Properties)["objects"].([]interface{})
			Expect(objs).Should(HaveLen(1))
			owned := objs[0].(map[string]interface{})
			Expect(owned["kind"]).Should(Equal("Application"))
			Expect(owned["metadata"].(map[string]interface{})["name"]).Should(Equal(crateWidgetKit))

			By("the state-keep policy and the skipped last-applied annotation")
			Expect(app.Spec.Policies).Should(HaveLen(1))
			Expect(app.Spec.Policies[0].Name).Should(Equal("addon-component-state-keep"))
			Expect(app.Spec.Policies[0].Type).Should(Equal("apply-once"))
			Expect(propertiesOf(app.Spec.Policies[0].Properties)).Should(HaveKeyWithValue("enable", false))
			Expect(app.Annotations).Should(HaveKeyWithValue(oam.AnnotationLastAppliedConfig, "skip"))

			By("every service healthy")
			for _, svc := range app.Status.Services {
				Expect(svc.Healthy).Should(BeTrue(), "%s: %s", svc.Name, svc.Message)
			}
			// Divergence 2/2: type: crate reads the crate Application's own
			// service health into a "Ready:N/M" message; k8s-objects has no such
			// health policy, so an inline crate reports generic health only.
		})

		It("level 2: the addon's own objects, parameters and definition are installed", func() {
			Expect(k8sClient.Get(ctx, k8stypes.NamespacedName{Name: scope.Text("widget-platform-inline-system")}, &corev1.Namespace{})).Should(Succeed())

			cm, err := getConfigMap(ctx, systemNS, scope.Text("widget-platform-inline-config"))
			Expect(err).ShouldNot(HaveOccurred())
			Expect(cm.Data).Should(HaveKeyWithValue("source", "resources/platform-config.yaml"))

			notes, err := getConfigMap(ctx, systemNS, scope.Text("widget-platform-inline-notes"))
			Expect(err).ShouldNot(HaveOccurred(), "template.cue outputs become the addon-auxiliaries component")
			Expect(notes.Data).Should(HaveKeyWithValue("greeting", "hello from scenario 02"))
			Expect(notes.Data).Should(HaveKeyWithValue("addonVersion", "1.0.0"))

			info, err := getConfigMap(ctx, scope.Text("widget-platform-inline-system"), scope.Text("widget-platform-inline-info"))
			Expect(err).ShouldNot(HaveOccurred(), "a package main resource file is merged into template.cue")
			Expect(info.Data).Should(HaveKeyWithValue("greeting", "hello from scenario 02"))

			team, err := getConfigMap(ctx, scope.Text("widget-platform-inline-system"), scope.Text("widget-platform-inline-team"))
			Expect(err).ShouldNot(HaveOccurred(), "a resource .cue file without a package header renders as its own component")
			Expect(team.Data).Should(HaveKeyWithValue("team", "team-blue"))

			var secret corev1.Secret
			Expect(k8sClient.Get(ctx, k8stypes.NamespacedName{Namespace: systemNS, Name: scope.Text("addon-secret-widget-platform-inline")}, &secret)).Should(Succeed())
			Expect(string(secret.Data["addonParameterDataKey"])).Should(SatisfyAll(
				ContainSubstring(`"greeting":"hello from scenario 02"`), ContainSubstring(`"team":"team-blue"`)))

			owner, err := getTraitDefinition(ctx, systemNS, scope.Text("platform-owner-inline"))
			Expect(err).ShouldNot(HaveOccurred())
			Expect(owner.Labels).ShouldNot(HaveKey(veltypes.LabelDefinitionCrate), "an addon-level definition carries no crate labels")
		})

		It("level 3: the crate Application has one tier per level and enabled line, in dependency order", func() {
			app := mustGetApp(ctx, systemNS, crateWidgetKit)
			Expect(app.Labels).Should(HaveKeyWithValue(veltypes.LabelDefinitionCrate, scope.Text("widget-kit-inline")))
			Expect(app.Labels).Should(HaveKeyWithValue(oam.LabelAppName, addonWidgetPlatform))
			Expect(app.Labels).Should(HaveKeyWithValue(oam.LabelAppComponent, crateWidgetKit))
			Expect(app.Labels).Should(HaveKeyWithValue(oam.LabelAddonName, scope.Text("widget-platform-inline")), "the addon Application's labels are merged onto everything it dispatches")
			Expect(app.Annotations).Should(HaveKeyWithValue(veltypes.AnnoCrateVersion, "1.0.0"))

			Expect(componentNames(app)).Should(Equal(widgetKitTiers))
			for _, c := range app.Spec.Components {
				Expect(c.Type).Should(Equal("k8s-objects"), c.Name)
				Expect(c.DependsOn).Should(BeEmpty(), "%s: the deploy steps order the tiers", c.Name)
			}
			Expect(crateSteps(app)).Should(Equal(widgetKitSteps(scope.Text("widget-kit-inline"))), "definitions last, and lines are siblings: v2 never waits for v1")
			Expect(policyProperties(app, "crate-runtime")).Should(Equal(hubPlacement),
				"the addon has no topology policy, so it and its crate's runtime objects are on the hub")
		})

		It("level 3: the crate installed its CRDs, auxiliary objects and stamped definitions, and nothing from the disabled line", func() {
			By("crate-level auxiliary objects: two CRDs from one multi-document file, a ConfigMap from CUE, a ClusterRole")
			Expect(k8sClient.Get(ctx, k8stypes.NamespacedName{Name: widgetsCRD}, crd(widgetsCRD))).Should(Succeed())
			Expect(k8sClient.Get(ctx, k8stypes.NamespacedName{Name: widgetClassesCRD}, crd(widgetClassesCRD))).Should(Succeed())
			Expect(k8sClient.Get(ctx, k8stypes.NamespacedName{Name: scope.Text("widget-kit-inline-viewer")}, &rbacv1.ClusterRole{})).Should(Succeed())
			info, err := getConfigMap(ctx, testNS, scope.Text("widget-kit-inline-crate-info"))
			Expect(err).ShouldNot(HaveOccurred(), "an auxiliary object without a namespace lands in the installing Application's namespace")
			Expect(info.Data).Should(HaveKeyWithValue("crateVersion", "1.0.0"))

			By("line-level auxiliary objects: a WidgetClass and a ConfigMap per enabled line")
			for _, line := range []string{"v1", "v2"} {
				className := map[string]string{"v1": scope.Text("widget-kit-inline-v1-standard"), "v2": scope.Text("widget-kit-inline-v2-premium")}[line]
				class, err := getUnstructured(ctx, widgetClassGVK, "", className)
				Expect(err).ShouldNot(HaveOccurred(), className)
				Expect(class.GetLabels()).Should(HaveKeyWithValue(scope.Text("kitinline.example.com/line"), line))
				_, err = getConfigMap(ctx, testNS, scope.Text("widget-kit-inline-")+line+"-line-config")
				Expect(err).ShouldNot(HaveOccurred())
			}

			By("five stamped definitions with crate labels")
			Expect(crateDefinitionNames(ctx, testNS, scope.Text("widget-kit-inline"))).Should(ConsistOf(widgetKitDefinitions))
			cd, err := getComponentDefinition(ctx, testNS, scope.Text("widget-kit-inline-v1-widget"))
			Expect(err).ShouldNot(HaveOccurred())
			Expect(cd.Labels).Should(HaveKeyWithValue(veltypes.LabelDefinitionCrateAPIVersion, "v1"))
			Expect(cd.Labels).Should(HaveKeyWithValue(veltypes.LabelDefinitionName, scope.Text("widget")))
			Expect(cd.Annotations).Should(HaveKeyWithValue(veltypes.AnnoDefinitionCrateFullName, scope.Text("widget-kit-inline-v1-widget")))
			// stampIdentity (pkg/crate/service/render.go) writes
			// addons.oam.dev/name=<crate> into the manifest, but that is not what
			// reaches the cluster on this path. An Application merges its own
			// labels onto every object it dispatches
			// (generateAndFilterCommonLabels in pkg/appfile/appfile.go), so the
			// addons.oam.dev/{name,version,registry} labels the renderer put on
			// addon-widget-platform-inline travel onto crate-widget-kit-inline and from there
			// onto the definitions, overriding the crate's stamp. A crate
			// installed through "vela crate deploy" keeps the crate name here;
			// one installed through an addon is grouped under that addon.
			Expect(cd.Labels).Should(HaveKeyWithValue(oam.LabelAddonName, scope.Text("widget-platform-inline")))
			Expect(cd.Labels).Should(HaveKeyWithValue(oam.LabelAddonVersion, "1.0.0"))
			Expect(cd.Labels).Should(HaveKeyWithValue(oam.LabelAddonRegistry, addonRegistryName))
			v2, err := getComponentDefinition(ctx, testNS, scope.Text("widget-kit-inline-v2-widget"))
			Expect(err).ShouldNot(HaveOccurred(), "a YAML definition installs like a CUE one")
			Expect(v2.Labels).Should(HaveKeyWithValue(veltypes.LabelDefinitionCrateAPIVersion, "v2"))

			By("the disabled v1beta1 line leaving nothing behind")
			Expect(isNotFound(ctx, componentDefinitionObj(testNS, scope.Text("widget-kit-inline-v1beta1-widget")))).Should(BeTrue())
			Expect(isNotFound(ctx, configMapObj(testNS, scope.Text("widget-kit-inline-v1beta1-preview")))).Should(BeTrue())
		})

		It("a consumer uses Form 3, a crate trait and the addon-level trait", func() {
			Expect(applyManifestFile(ctx, testdataPath("apps", "consumer-widget-inline.yaml"))).Should(Succeed())
			waitAppRunning(ctx, testNS, "widget-consumer-inline", shortWait)

			blue, err := getUnstructured(ctx, widgetGVK, testNS, "blue-widget")
			Expect(err).ShouldNot(HaveOccurred())
			Expect(nestedString(blue, "spec", "classRef")).Should(Equal(scope.Text("widget-kit-inline-v1-standard")))
			Expect(nestedString(blue, "spec", "apiLine")).Should(Equal("v1"))
			Expect(nestedString(blue, "spec", "color")).Should(Equal("blue"))
			Expect(nestedString(blue, "spec", "replicas")).Should(Equal("2"))
			Expect(blue.GetLabels()).Should(HaveKeyWithValue(scope.Text("kitinline.example.com/tier"), "gold"))
			Expect(blue.GetLabels()).Should(HaveKeyWithValue(scope.Text("kitinline.example.com/labeled-by"), scope.Text("widget-kit-inline-v1-labeler")))
			Expect(blue.GetLabels()).Should(HaveKeyWithValue(oam.WorkloadTypeLabel, scope.Text("widget-kit-inline-v1-widget")), scope.Text("the workload type label carries the resolved name, not the widget-kit-inline/v1/widget spelling"))
			Expect(blue.GetAnnotations()).Should(HaveKeyWithValue(scope.Text("kitinline.example.com/owner"), "team-blue"))

			big, err := getUnstructured(ctx, widgetGVK, testNS, "big-widget")
			Expect(err).ShouldNot(HaveOccurred())
			Expect(nestedString(big, "spec", "classRef")).Should(Equal(scope.Text("widget-kit-inline-v2-premium")))
			Expect(nestedString(big, "spec", "size")).Should(Equal("L"))
			Expect(big.GetLabels()).Should(HaveKeyWithValue(scope.Text("kitinline.example.com/tier"), "silver"))
			Expect(big.GetLabels()).Should(HaveKeyWithValue(scope.Text("kitinline.example.com/line"), "v2"))
			Expect(big.GetLabels()).Should(HaveKeyWithValue(scope.Text("kitinline.example.com/labeled-by"), scope.Text("widget-kit-inline-v2-labeler")))

			card, err := getConfigMap(ctx, testNS, "blue-widget-card")
			Expect(err).ShouldNot(HaveOccurred())
			Expect(card.Data).Should(Equal(map[string]string{"color": "blue", "line": "v1", "crate": scope.Text("widget-kit-inline")}))
		})

		It("every level has its own ResourceTracker", func() {
			for _, name := range []string{widgetPlatformApp, addonWidgetPlatform, crateWidgetKit, "widget-consumer-inline"} {
				var trackers v1beta1.ResourceTrackerList
				namespace := testNS
				if name == addonWidgetPlatform || name == crateWidgetKit {
					namespace = systemNS
				}
				Expect(k8sClient.List(ctx, &trackers, client.MatchingLabels{oam.LabelAppName: name, oam.LabelAppNamespace: namespace})).Should(Succeed())
				Expect(trackers.Items).ShouldNot(BeEmpty(), "no ResourceTracker for %s", name)
			}
		})

		It("deleting the user Application cascades through every level", func() {
			deleteApp(ctx, testNS, "widget-consumer-inline")
			waitGone(ctx, unstructuredObj(widgetGVK, testNS, "blue-widget"), shortWait)

			uninstall(widgetPlatformApp, addonWidgetPlatform, crateWidgetKit)
			waitGone(ctx, crd(widgetClassesCRD), shortWait)
			waitGone(ctx, componentDefinitionObj(testNS, scope.Text("widget-kit-inline-v1-widget")), shortWait)
			waitGone(ctx, traitDefinitionObj(systemNS, scope.Text("platform-owner-inline")), shortWait)
			waitGone(ctx, configMapObj(testNS, scope.Text("widget-kit-inline-crate-info")), shortWait)
			waitGone(ctx, configMapObj(systemNS, scope.Text("widget-platform-inline-notes")), shortWait)
			waitGone(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: scope.Text("widget-platform-inline-system")}}, reconcileWait)
		})
	})

	// --- Scenario 03i ---
	Context("one addon, two inline crates (scenario 03i)", Ordered, Label("addon-crate-scenario-03i"), func() {
		scope := scenarioScopes["03i"]
		var crateWidgetKit string
		var crateGadgetKit string
		var gadgetsCRD string
		var testNS string
		widgetGVK := widgetGVK
		gadgetGVK := gadgetGVK
		addonApplication := scope.addonApplication
		testdataPath := scope.Path

		uninstall := func(app, addon string, crates ...string) {
			scope.uninstall(ctx, app, addon, crates...)
		}
		BeforeAll(func() {
			crateWidgetKit = scope.Text("crate-widget-kit-inline")
			crateGadgetKit = scope.Text(
				"crate-gadget-kit-inline")
			gadgetsCRD = scope.Text("gadgets.kitinline.example.com")
			testNS = scope.Namespace
			widgetGVK =
				scope.InlineGVK("Widget")
			gadgetGVK = scope.InlineGVK("Gadget")
			scope.prepare(ctx)
		})

		BeforeAll(func() {
			Expect(k8sClient.Create(ctx, addonApplication(scope.Text("kit-suite-inline"), scope.Text("kit-suite-inline"), "1.0.0", nil))).Should(Succeed())
			waitAppRunning(ctx, testNS, scope.Text("kit-suite-inline"), installWait)
			waitAppRunning(ctx, systemNS, crateWidgetKit, shortWait)
			waitAppRunning(ctx, systemNS, crateGadgetKit, shortWait)
			DeferCleanup(func() {
				deleteApp(ctx, testNS, "suite-consumer-inline")
				uninstall(scope.Text("kit-suite-inline"), scope.Text("addon-kit-suite-inline"), crateWidgetKit, crateGadgetKit)
			})
		})

		It("fans one addon Application out into two crate components and two crate Applications", func() {
			app := mustGetApp(ctx, systemNS, scope.Text("addon-kit-suite-inline"))
			names := componentNames(app)
			Expect(names).Should(HaveLen(3))
			Expect(names[0]).Should(Equal(scope.Text("kit-suite-inline-resources")))
			// Inline crates follow crates/ directory enumeration, which carries
			// no author-declared order, so the two crate components' relative
			// order is not asserted.
			Expect(names[1:]).Should(ConsistOf(crateWidgetKit, crateGadgetKit))
			for _, name := range []string{crateWidgetKit, crateGadgetKit} {
				c := findComponent(app, name)
				Expect(c.Type).Should(Equal("k8s-objects"))
				Expect(c.DependsOn).Should(Equal([]string{scope.Text("kit-suite-inline-resources")}), scope.Text("kit-suite-inline has no outputs, so there is no addon-auxiliaries dependency"))
			}
			Expect(findService(mustGetApp(ctx, testNS, scope.Text("kit-suite-inline")), scope.Text("kit-suite-inline")).Message).Should(Equal("Ready:3/3"))

			for _, name := range []string{crateWidgetKit, crateGadgetKit} {
				crateApp := mustGetApp(ctx, systemNS, name)
				Expect(crateApp.Labels).Should(HaveKeyWithValue(oam.LabelAppName, scope.Text("addon-kit-suite-inline")))
				Expect(crateApp.Labels).Should(HaveKeyWithValue(oam.LabelAppComponent, name), "the crate component is named after the crate Application")
			}
		})

		It("installs gadget-kit-inline's three tiers and objects", func() {
			crateApp := mustGetApp(ctx, systemNS, crateGadgetKit)
			Expect(componentNames(crateApp)).Should(Equal([]string{scope.Text("gadget-kit-inline-aux"), scope.Text("gadget-kit-inline-v1-aux"), scope.Text("gadget-kit-inline-v1-defs")}))
			Expect(crateSteps(crateApp)).Should(Equal(gadgetKitSteps(scope.Text("gadget-kit-inline"))))
			Expect(k8sClient.Get(ctx, k8stypes.NamespacedName{Name: gadgetsCRD}, crd(gadgetsCRD))).Should(Succeed())
			Expect(k8sClient.Get(ctx, k8stypes.NamespacedName{Name: scope.Text("gadget-kit-inline-editor")}, &rbacv1.ClusterRole{})).Should(Succeed())
			for _, cm := range []string{scope.Text("gadget-kit-inline-v1-defaults"), scope.Text("gadget-kit-inline-v1-profile")} {
				_, err := getConfigMap(ctx, testNS, cm)
				Expect(err).ShouldNot(HaveOccurred(), cm)
			}

			By("three traits sharing the short name labeler")
			var tds v1beta1.TraitDefinitionList
			Expect(k8sClient.List(ctx, &tds, client.MatchingLabels{veltypes.LabelDefinitionName: scope.Text("labeler")})).Should(Succeed())
			var names []string
			for _, td := range tds.Items {
				names = append(names, td.Name)
			}
			Expect(names).Should(ConsistOf(scope.Text("gadget-kit-inline-v1-labeler"), scope.Text("widget-kit-inline-v1-labeler"), scope.Text("widget-kit-inline-v2-labeler")))
		})

		It("rejects a Form 1 trait that both crates ship, at admission", func() {
			results := createEachFromFile(ctx, testdataPath("apps", "consumer-ambiguous-traits-inline.yaml"))
			Expect(results).Should(HaveLen(1))
			// A bare name that crates ship is refused with the Form 3
			// reference of each definition of that name.
			for name, typeName := range map[string]string{"ambiguous-form1-inline": scope.Text("labeler")} {
				Expect(results[name]).Should(HaveOccurred(), name)
				Expect(results[name].Error()).Should(SatisfyAll(
					ContainSubstring(`no definition named "`+typeName+`"; crate-backed definitions of that name: `),
					ContainSubstring(scope.Text("gadget-kit-inline/v1/labeler")),
					ContainSubstring(scope.Text("widget-kit-inline/v1/labeler")),
					ContainSubstring("write <crate>/<line>/<name>"),
				), name)
			}
			for name := range results {
				Expect(isNotFound(ctx, &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: testNS}})).Should(BeTrue(), name)
			}
		})

		It("resolves Form 3 references for crate-backed definitions", func() {
			Expect(applyManifestFile(ctx, testdataPath("apps", "consumer-suite-inline.yaml"))).Should(Succeed())
			waitAppRunning(ctx, testNS, "suite-consumer-inline", shortWait)

			widget, err := getUnstructured(ctx, widgetGVK, testNS, "suite-widget")
			Expect(err).ShouldNot(HaveOccurred())
			Expect(nestedString(widget, "spec", "color")).Should(Equal("green"))
			Expect(widget.GetLabels()).Should(HaveKeyWithValue(scope.Text("kitinline.example.com/labeled-by"), scope.Text("widget-kit-inline-v1-labeler")))

			gadget, err := getUnstructured(ctx, gadgetGVK, testNS, "suite-gadget")
			Expect(err).ShouldNot(HaveOccurred())
			Expect(nestedString(gadget, "spec", "mode")).Should(Equal("turbo"))
			Expect(gadget.GetLabels()).Should(HaveKeyWithValue(scope.Text("kitinline.example.com/labeled-by"), scope.Text("gadget-kit-inline-v1-labeler")))
			Expect(gadget.GetLabels()).Should(HaveKeyWithValue(oam.WorkloadTypeLabel, scope.Text("gadget-kit-inline-v1-gadget")))
		})
	})

	// --- Scenario 04i ---
	Context("type reference forms, inline crate (scenario 04i)", Ordered, Label("addon-crate-scenario-04i"), func() {
		scope := scenarioScopes["04i"]
		var widgetPlatformApp string
		var addonWidgetPlatform string
		var crateWidgetKit string
		var widgetKitDefinitions []string
		var testNS string
		widgetGVK := widgetGVK

		addonApplication := scope.addonApplication
		testdataPath := scope.Path
		uninstall := func(app, addon string, crates ...string) {
			scope.uninstall(ctx, app, addon, crates...)
		}
		BeforeAll(func() {
			widgetPlatformApp = scope.Text("widget-platform-inline")
			addonWidgetPlatform = scope.Text("addon-widget-platform-inline")
			crateWidgetKit = scope.Text("crate-widget-kit-inline")
			widgetKitDefinitions = scope.Texts(fixtureWidgetKitInlineDefinitions)
			testNS = scope.Namespace
			widgetGVK = scope.InlineGVK("Widget")
			scope.prepare(ctx)
		},
		)

		BeforeAll(func() {
			Expect(k8sClient.Create(ctx, addonApplication(widgetPlatformApp, scope.Text("widget-platform-inline"), "1.0.0", nil))).Should(Succeed())
			waitAppRunning(ctx, testNS, widgetPlatformApp, installWait)
			waitAppRunning(ctx, systemNS, crateWidgetKit, shortWait)
			Expect(crateDefinitionNames(ctx, testNS, scope.Text("widget-kit-inline"))).Should(ConsistOf(widgetKitDefinitions))
			DeferCleanup(func() {
				for _, name := range []string{"forms-accepted-inline", "v2-contract-inline", "trait-outputs-form3-inline"} {
					deleteApp(ctx, testNS, name)
				}
				uninstall(widgetPlatformApp, addonWidgetPlatform, crateWidgetKit)
			})
		})

		It("without addon parameters there is no addon-secret component", func() {
			Expect(componentNames(mustGetApp(ctx, systemNS, addonWidgetPlatform))).ShouldNot(ContainElement("addon-secret"))
			Expect(findService(mustGetApp(ctx, testNS, widgetPlatformApp), scope.Text("widget-platform-inline")).Message).Should(Equal("Ready:6/6"))
		})

		It("accepts Form 3 references for crate-backed definitions", func() {
			Expect(applyManifestFile(ctx, testdataPath("apps", "consumer-forms-accepted-inline.yaml"))).Should(Succeed())
			waitAppRunning(ctx, testNS, "forms-accepted-inline", shortWait)
			w, err := getUnstructured(ctx, widgetGVK, testNS, "form3-widget")
			Expect(err).ShouldNot(HaveOccurred())
			Expect(nestedString(w, "spec", "apiLine")).Should(Equal("v1"))
			Expect(w.GetLabels()).Should(HaveKeyWithValue(oam.WorkloadTypeLabel, scope.Text("widget-kit-inline-v1-widget")))
		})

		It("refuses ambiguous, disabled-line and malformed references at admission", func() {
			results := createEachFromFile(ctx, testdataPath("apps", "consumer-rejected-inline.yaml"))
			want := map[string]string{
				"reject-form1-ambiguous-inline":           scope.Text(`no definition named "widget"; crate-backed definitions of that name: `),
				"reject-disabled-line-inline":             scope.Text("no definition widget-kit-inline/v1beta1/widget:"),
				"reject-two-segment-disabled-line-inline": `has two segments; write a definition name, or <crate>/<line>/<name>`,
				"reject-bad-api-version-inline":           `"1" is not a line`,
				"reject-too-many-segments-inline":         "write a definition name, or <crate>/<line>/<name>",
				"reject-installed-name-inline":            "write <crate>/<line>/<name>",
			}
			Expect(results).Should(HaveLen(len(want)))
			for name, fragment := range want {
				Expect(results[name]).Should(HaveOccurred(), "%s must be denied", name)
				Expect(results[name].Error()).Should(ContainSubstring(fragment), name)
				Expect(isNotFound(ctx, &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: testNS}})).Should(BeTrue(), name)
			}
		})

		It("holds a consumer to the v2 contract: size is required, color does not exist", func() {
			err := applyManifestFile(ctx, testdataPath("apps", "consumer-v2-contract-inline.yaml"))
			if err != nil {
				// With EnableCueValidation the webhook already refuses it.
				Expect(err.Error()).Should(ContainSubstring("size"))
				return
			}
			waitAppStatusContains(ctx, testNS, "v2-contract-inline", "size", shortWait)
			Expect(mustGetApp(ctx, testNS, "v2-contract-inline").Status.Phase).ShouldNot(Equal(common.ApplicationRunning))
			Expect(isNotFound(ctx, unstructuredObj(widgetGVK, testNS, "w"))).Should(BeTrue(), "the render must stop before creating the Widget")
		})

		It("labels the output of a Form 3 trait with the installed name", func() {
			// A trait written as widget-kit-inline/v1/note used to stamp that string
			// into trait.oam.dev/type, which is not a valid label value. Trait
			// outputs of a crate trait now carry the installed name.
			Expect(applyManifestFile(ctx, testdataPath("apps", "consumer-trait-outputs-form3-inline.yaml"))).Should(Succeed())
			waitAppRunning(ctx, testNS, "trait-outputs-form3-inline", shortWait)
			cm, err := getConfigMap(ctx, testNS, "noted-widget-note")
			Expect(err).ShouldNot(HaveOccurred())
			Expect(cm.Labels).Should(HaveKeyWithValue(oam.TraitTypeLabel, scope.Text("widget-kit-inline-v1-note")))
		})
	})

	// --- Scenario 07i ---
	Context("upgrade the addon and so its inline crate, add a definition, remove an API line, roll back (scenario 07i)", Ordered, Label("addon-crate-scenario-07i"), func() {
		scope := scenarioScopes["07i"]
		var widgetPlatformApp string
		var addonWidgetPlatform string
		var crateWidgetKit string
		var widgetKitTiers []string
		var widgetKitDefinitions []string
		var testNS string

		widgetGVK := widgetGVK
		widgetClassGVK :=

			widgetClassGVK
		addonApplication := scope.addonApplication
		setAddonVersion := scope.setAddonVersion
		testdataPath := scope.Path
		uninstall := func(app, addon string, crates ...string) {
			scope.uninstall(ctx, app, addon, crates...)
		}
		BeforeAll(func() {
			widgetPlatformApp = scope.Text("widget-platform-inline")
			addonWidgetPlatform = scope.Text("addon-widget-platform-inline")
			crateWidgetKit = scope.Text("crate-widget-kit-inline")
			widgetKitTiers = scope.Texts(fixtureWidgetKitInlineTiers)
			widgetKitDefinitions = scope.Texts(fixtureWidgetKitInlineDefinitions)
			testNS = scope.Namespace
			widgetGVK = scope.InlineGVK("Widget")
			widgetClassGVK = scope.InlineGVK("WidgetClass")
			scope.prepare(ctx)
		})

		crateState := func(g Gomega, version string, tiers []string) {
			crateApp := mustGetApp(ctx, systemNS, crateWidgetKit)
			g.Expect(crateApp.Annotations).Should(HaveKeyWithValue(veltypes.AnnoCrateVersion, version))
			g.Expect(componentNames(crateApp)).Should(Equal(tiers))
		}

		BeforeAll(func() {
			Expect(k8sClient.Create(ctx, addonApplication(widgetPlatformApp, scope.Text("widget-platform-inline"), "1.0.0", nil))).Should(Succeed())
			waitAppRunning(ctx, testNS, widgetPlatformApp, installWait)
			waitAppRunning(ctx, systemNS, crateWidgetKit, installWait)
			Expect(applyManifestFile(ctx, testdataPath("apps", "consumer-v2-inline.yaml"))).Should(Succeed())
			waitAppRunning(ctx, testNS, "v2-consumer-inline", shortWait)
			DeferCleanup(func() {
				deleteApp(ctx, testNS, "gauge-consumer-inline")
				deleteApp(ctx, testNS, "v2-consumer-inline")
				waitAppGone(ctx, testNS, "gauge-consumer-inline", reconcileWait)
				waitAppGone(ctx, testNS, "v2-consumer-inline", reconcileWait)
				uninstall(widgetPlatformApp, addonWidgetPlatform, crateWidgetKit)
			})
		})

		It("starts from 1.0.0 with both lines", func() {
			Eventually(func(g Gomega) { crateState(g, "1.0.0", widgetKitTiers) }, shortWait, pollInterval).Should(Succeed())
			waitAppRunning(ctx, systemNS, crateWidgetKit, shortWait)
			Expect(crateDefinitionNames(ctx, testNS, scope.Text("widget-kit-inline"))).Should(ConsistOf(widgetKitDefinitions))
		})

		It("1.1.0 adds a definition and updates auxiliary objects in place", func() {
			setAddonVersion(ctx, widgetPlatformApp, "1.1.0")
			Eventually(func(g Gomega) { crateState(g, "1.1.0", widgetKitTiers) }, installWait, pollInterval).Should(Succeed())
			waitAppRunning(ctx, testNS, widgetPlatformApp, installWait)
			waitAppRunning(ctx, systemNS, crateWidgetKit, installWait)
			upgraded := mustGetApp(ctx, systemNS, addonWidgetPlatform)
			Expect(upgraded.Labels).Should(HaveKeyWithValue(oam.LabelAddonVersion, "1.1.0"))
			Expect(upgraded.Annotations).Should(HaveKeyWithValue(oam.AnnotationAddonPreviousVersion, "1.0.0"), "the addon Application records the version it was upgraded from")
			Eventually(func() []string { return crateDefinitionNames(ctx, testNS, scope.Text("widget-kit-inline")) }, reconcileWait, pollInterval).Should(ConsistOf(append([]string{scope.Text("widget-kit-inline-v1-gauge")}, widgetKitDefinitions...)))
			info, err := getConfigMap(ctx, testNS, scope.Text("widget-kit-inline-crate-info"))
			Expect(err).ShouldNot(HaveOccurred())
			Expect(info.Data).Should(HaveKeyWithValue("crateVersion", "1.1.0"))
			line, err := getConfigMap(ctx, testNS, scope.Text("widget-kit-inline-v1-line-config"))
			Expect(err).ShouldNot(HaveOccurred())
			Expect(line.Data).Should(HaveKeyWithValue("configRevision", "2"))

			Expect(applyManifestFile(ctx, testdataPath("apps", "consumer-gauge-inline.yaml"))).Should(Succeed())
			waitAppRunning(ctx, testNS, "gauge-consumer-inline", shortWait)
			gauge, err := getConfigMap(ctx, testNS, "fuel-gauge-inline")
			Expect(err).ShouldNot(HaveOccurred())
			Expect(gauge.Data).Should(Equal(map[string]string{"line": "v1", "crate": scope.Text("widget-kit-inline"), "reading": "80", "since": "1.1.0"}))
		})

		It("1.2.0 switches the v2 line off: the v2 consumer keeps it installed, deprecated", func() {
			setAddonVersion(ctx, widgetPlatformApp, "1.2.0")
			Eventually(func(g Gomega) { crateState(g, "1.2.0", widgetKitTiers) }, installWait, pollInterval).Should(Succeed())
			waitAppRunning(ctx, testNS, widgetPlatformApp, installWait)
			Eventually(func(g Gomega) {
				def, err := getComponentDefinition(ctx, testNS, scope.Text("widget-kit-inline-v2-widget"))
				g.Expect(err).ShouldNot(HaveOccurred())
				g.Expect(def.Labels).Should(HaveKeyWithValue(oam.LabelDefinitionDeprecated, "true"))
				g.Expect(def.Annotations).Should(HaveKeyWithValue(oam.AnnotationDefinitionDeprecatedBy, oam.DeprecatedByCrate(scope.Text("widget-kit-inline"), "1.2.0")))
			}, reconcileWait, pollInterval).Should(Succeed())
			_, err := getConfigMap(ctx, testNS, scope.Text("widget-kit-inline-v2-line-config"))
			Expect(err).ShouldNot(HaveOccurred(), "the line is kept whole, its auxiliary objects too")
			_, err = getUnstructured(ctx, widgetGVK, testNS, "premium-widget")
			Expect(err).ShouldNot(HaveOccurred())

			bumpPublishVersion(ctx, testNS, "v2-consumer-inline", "after-1.2.0")
			waitAppRunning(ctx, testNS, "v2-consumer-inline", reconcileWait)
		})

		It("1.2.0 collects the v2 line on its next render once nothing uses it", func() {
			deleteApp(ctx, testNS, "v2-consumer-inline")
			waitAppGone(ctx, testNS, "v2-consumer-inline", reconcileWait)
			// A restart, not a publishVersion, which would pin the Application
			// to its spec and so hold back the rollback below.
			restartWorkflow(ctx, testNS, widgetPlatformApp, "true")
			Eventually(func(g Gomega) {
				crateState(g, "1.2.0", []string{scope.Text("widget-kit-inline-aux"), scope.Text("widget-kit-inline-v1-aux"), scope.Text("widget-kit-inline-v1-defs")})
			}, installWait, pollInterval).Should(Succeed())
			waitAppRunning(ctx, testNS, widgetPlatformApp, installWait)
			waitGone(ctx, componentDefinitionObj(testNS, scope.Text("widget-kit-inline-v2-widget")), reconcileWait)
			waitGone(ctx, traitDefinitionObj(testNS, scope.Text("widget-kit-inline-v2-labeler")), shortWait)
			waitGone(ctx, unstructuredObj(widgetClassGVK, "", scope.Text("widget-kit-inline-v2-premium")), shortWait)
			waitGone(ctx, configMapObj(testNS, scope.Text("widget-kit-inline-v2-line-config")), shortWait)
			info, err := getConfigMap(ctx, testNS, scope.Text("widget-kit-inline-crate-info"))
			Expect(err).ShouldNot(HaveOccurred())
			Expect(info.Data).Should(HaveKeyWithValue("servedLines", "v1"))
			Expect(info.Data).Should(HaveKeyWithValue("disabledLines", "v1beta1,v2"))
		})

		It("rolling back to 1.0.0 brings v2 back and keeps the gauge its consumer uses, deprecated", func() {
			setAddonVersion(ctx, widgetPlatformApp, "1.0.0")
			Eventually(func(g Gomega) { crateState(g, "1.0.0", widgetKitTiers) }, installWait, pollInterval).Should(Succeed())
			waitAppRunning(ctx, testNS, widgetPlatformApp, installWait)
			Eventually(func() []string { return crateDefinitionNames(ctx, testNS, scope.Text("widget-kit-inline")) }, reconcileWait, pollInterval).Should(ConsistOf(append([]string{scope.Text("widget-kit-inline-v1-gauge")}, widgetKitDefinitions...)))
			Eventually(func(g Gomega) {
				def, err := getComponentDefinition(ctx, testNS, scope.Text("widget-kit-inline-v1-gauge"))
				g.Expect(err).ShouldNot(HaveOccurred())
				g.Expect(def.Annotations).Should(HaveKeyWithValue(oam.AnnotationDefinitionDeprecatedBy, oam.DeprecatedByCrate(scope.Text("widget-kit-inline"), "1.0.0")), "1.0.0 has no gauge, so the installed one is kept")
			}, reconcileWait, pollInterval).Should(Succeed())
			v2, err := getComponentDefinition(ctx, testNS, scope.Text("widget-kit-inline-v2-widget"))
			Expect(err).ShouldNot(HaveOccurred())
			Expect(v2.Labels).ShouldNot(HaveKey(oam.LabelDefinitionDeprecated))

			bumpPublishVersion(ctx, testNS, "gauge-consumer-inline", "after-rollback")
			waitAppRunning(ctx, testNS, "gauge-consumer-inline", reconcileWait)
			_, err = getConfigMap(ctx, testNS, "fuel-gauge-inline")
			Expect(err).ShouldNot(HaveOccurred())
		})
	})

	// --- Scenario 10i ---
	Context("removing an inline crate from an addon keeps it while it is used, then collects it with its CRDs (scenario 10i)", Ordered, Label("addon-crate-scenario-10i"), func() {
		scope := scenarioScopes["10i"]
		var crateWidgetKit string
		var crateGadgetKit string
		var gadgetsCRD string
		var testNS string
		widgetGVK := widgetGVK
		gadgetGVK := gadgetGVK
		addonApplication := scope.addonApplication
		setAddonVersion := scope.setAddonVersion
		testdataPath := scope.Path
		uninstall :=
			func(app, addon string, crates ...string) {
				scope.uninstall(ctx, app, addon,
					crates...)
			}
		BeforeAll(func() {
			crateWidgetKit = scope.Text("crate-widget-kit-inline")
			crateGadgetKit = scope.Text("crate-gadget-kit-inline")
			gadgetsCRD = scope.Text("gadgets.kitinline.example.com")
			testNS = scope.Namespace
			widgetGVK = scope.InlineGVK("Widget")
			gadgetGVK = scope.InlineGVK("Gadget")
			scope.prepare(ctx)
		})

		BeforeAll(func() {
			Expect(k8sClient.Create(ctx, addonApplication(scope.Text("kit-suite-inline"), scope.Text("kit-suite-inline"), "1.0.0", nil))).Should(Succeed())
			waitAppRunning(ctx, testNS, scope.Text("kit-suite-inline"), installWait)
			waitAppRunning(ctx, systemNS, crateWidgetKit, shortWait)
			waitAppRunning(ctx, systemNS, crateGadgetKit, shortWait)
			Expect(applyManifestFile(ctx, testdataPath("apps", "consumer-suite-keep-doomed-inline.yaml"))).Should(Succeed())
			waitAppRunning(ctx, testNS, "suite-consumer-inline", shortWait)
			DeferCleanup(func() {
				deleteApp(ctx, testNS, "suite-consumer-inline")
				waitAppGone(ctx, testNS, "suite-consumer-inline", reconcileWait)
				uninstall(scope.Text("kit-suite-inline"), scope.Text("addon-kit-suite-inline"), crateWidgetKit, crateGadgetKit)
			})
		})

		It("has one custom resource of each crate before the upgrade", func() {
			_, err := getUnstructured(ctx, widgetGVK, testNS, "keep-widget")
			Expect(err).ShouldNot(HaveOccurred())
			_, err = getUnstructured(ctx, gadgetGVK, testNS, "doomed-gadget")
			Expect(err).ShouldNot(HaveOccurred())
		})

		It("2.0.0 drops gadget-kit-inline while the consumer uses it: the crate stays, rebuilt from the cluster, its line deprecated by the addon, with its CRD, Gadgets and auxiliary objects", func() {
			setAddonVersion(ctx, scope.Text("kit-suite-inline"), "2.0.0")
			waitAppRunning(ctx, testNS, scope.Text("kit-suite-inline"), installWait)
			Eventually(func(g Gomega) {
				g.Expect(componentNames(mustGetApp(ctx, systemNS, scope.Text("addon-kit-suite-inline")))).Should(ConsistOf(scope.Text("kit-suite-inline-resources"), crateWidgetKit, crateGadgetKit))
				def, err := getComponentDefinition(ctx, testNS, scope.Text("gadget-kit-inline-v1-gadget"))
				g.Expect(err).ShouldNot(HaveOccurred())
				g.Expect(def.Labels).Should(HaveKeyWithValue(oam.LabelDefinitionDeprecated, "true"))
				g.Expect(def.Annotations).Should(HaveKeyWithValue(oam.AnnotationDefinitionDeprecatedBy, oam.DeprecatedByAddon(scope.Text("kit-suite-inline"), "2.0.0")))
			}, installWait, pollInterval).Should(Succeed())
			waitAppRunning(ctx, systemNS, crateGadgetKit, installWait)
			Expect(isNotFound(ctx, crd(gadgetsCRD))).Should(BeFalse(), "the Gadget kind stays served")
			Expect(isNotFound(ctx, &rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: scope.Text("gadget-kit-inline-editor")}})).Should(BeFalse())
			Expect(isNotFound(ctx, configMapObj(testNS, scope.Text("gadget-kit-inline-v1-defaults")))).Should(BeFalse())
			_, err := getUnstructured(ctx, gadgetGVK, testNS, "doomed-gadget")
			Expect(err).ShouldNot(HaveOccurred(), "no Gadget is deleted with its kind")
			_, err = getUnstructured(ctx, widgetGVK, testNS, "keep-widget")
			Expect(err).ShouldNot(HaveOccurred())
			waitAppRunning(ctx, systemNS, crateWidgetKit, shortWait)
		})

		It("keeps the consumer working: it renders again with the deprecated definition it already uses", func() {
			bumpPublishVersion(ctx, testNS, "suite-consumer-inline", "after-drop")
			waitAppRunning(ctx, testNS, "suite-consumer-inline", reconcileWait)
			_, err := getUnstructured(ctx, gadgetGVK, testNS, "doomed-gadget")
			Expect(err).ShouldNot(HaveOccurred())
		})

		It("collects the dropped crate, its definitions, auxiliary objects, CRD and Gadgets once nothing uses it", func() {
			deleteApp(ctx, testNS, "suite-consumer-inline")
			waitAppGone(ctx, testNS, "suite-consumer-inline", reconcileWait)
			restartWorkflow(ctx, testNS, scope.Text("kit-suite-inline"), "true")
			waitAppGone(ctx, systemNS, crateGadgetKit, installWait)
			waitAppRunning(ctx, testNS, scope.Text("kit-suite-inline"), installWait)
			Expect(componentNames(mustGetApp(ctx, systemNS, scope.Text("addon-kit-suite-inline")))).Should(Equal([]string{scope.Text("kit-suite-inline-resources"), crateWidgetKit}))
			waitGone(ctx, crd(gadgetsCRD), shortWait)
			Expect(isNotFound(ctx, componentDefinitionObj(testNS, scope.Text("gadget-kit-inline-v1-gadget")))).Should(BeTrue())
			Expect(isNotFound(ctx, &rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: scope.Text("gadget-kit-inline-editor")}})).Should(BeTrue())
			Expect(isNotFound(ctx, configMapObj(testNS, scope.Text("gadget-kit-inline-v1-defaults")))).Should(BeTrue())
			waitAppRunning(ctx, systemNS, crateWidgetKit, shortWait)
		})

		It("downgrading to 1.0.0 brings the crate and the CRD back, not deprecated, for a new consumer", func() {
			setAddonVersion(ctx, scope.Text("kit-suite-inline"), "1.0.0")
			waitAppRunning(ctx, systemNS, crateGadgetKit, installWait)
			def, err := getComponentDefinition(ctx, testNS, scope.Text("gadget-kit-inline-v1-gadget"))
			Expect(err).ShouldNot(HaveOccurred())
			Expect(def.Labels).ShouldNot(HaveKey(oam.LabelDefinitionDeprecated))
			Expect(applyManifestFile(ctx, testdataPath("apps", "consumer-suite-keep-doomed-inline.yaml"))).Should(Succeed())
			waitAppRunning(ctx, testNS, "suite-consumer-inline", reconcileWait)
			_, err = getUnstructured(ctx, gadgetGVK, testNS, "doomed-gadget")
			Expect(err).ShouldNot(HaveOccurred())
		})
	})

	// --- Scenario 11i ---
	Context("deleting things by hand at every level, inline crate: the Application one level up restores them (scenario 11i)", Ordered, Label("addon-crate-scenario-11i"), func() {
		scope := scenarioScopes["11i"]
		var widgetPlatformApp string
		var addonWidgetPlatform string
		var crateWidgetKit string
		var widgetsCRD string
		var testNS string
		widgetGVK := widgetGVK
		widgetClassGVK := widgetClassGVK
		addonApplication := scope.addonApplication
		testdataPath := scope.Path
		uninstall := func(app,
			addon string, crates ...string) {
			scope.uninstall(ctx, app, addon,
				crates...)
		}
		BeforeAll(func() {
			widgetPlatformApp = scope.Text("widget-platform-inline")
			addonWidgetPlatform = scope.Text("addon-widget-platform-inline")
			crateWidgetKit = scope.Text("crate-widget-kit-inline")
			widgetsCRD = scope.Text("widgets.kitinline.example.com")
			testNS = scope.Namespace
			widgetGVK = scope.InlineGVK("Widget")
			widgetClassGVK = scope.InlineGVK("WidgetClass")
			scope.prepare(ctx)
		})

		uidOf := func(obj client.Object) k8stypes.UID {
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(obj), obj)).Should(Succeed())
			return obj.GetUID()
		}
		// Restoring is state keep, which runs on every reconcile of the owning
		// Application. The chain is listed owner first: a request for an object
		// that is gone fails that poll, and its owner has been requested by then.
		// The consumer is left out: while its definitions are gone, admission
		// refuses its updates, a reconcile request included.
		waitBack := func(obj client.Object, timeout time.Duration) {
			chain := []client.Object{
				appRef(testNS, widgetPlatformApp), appRef(systemNS, addonWidgetPlatform), appRef(systemNS, crateWidgetKit),
			}
			eventuallyReconciled(ctx, chain, timeout, func(g Gomega) {
				g.Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(obj), obj)).Should(Succeed())
			}, "%T %s did not come back", obj, client.ObjectKeyFromObject(obj))
		}

		BeforeAll(func() {
			Expect(k8sClient.Create(ctx, addonApplication(widgetPlatformApp, scope.Text("widget-platform-inline"), "1.0.0", nil))).Should(Succeed())
			waitAppRunning(ctx, testNS, widgetPlatformApp, installWait)
			waitAppRunning(ctx, systemNS, crateWidgetKit, shortWait)
			Expect(applyManifestFile(ctx, testdataPath("apps", "consumer-blue-widget-inline.yaml"))).Should(Succeed())
			waitAppRunning(ctx, testNS, "widget-consumer-inline", shortWait)
			DeferCleanup(func() {
				deleteApp(ctx, testNS, "widget-consumer-inline")
				waitAppGone(ctx, testNS, "widget-consumer-inline", reconcileWait)
				uninstall(widgetPlatformApp, addonWidgetPlatform, crateWidgetKit)
			})
		})

		It("recreates a deleted crate definition with a new UID", func() {
			// crate-widget-kit-inline inherits addons.oam.dev/name from the addon
			// Application, which on its own would make the resource keeper treat
			// it as apply-once and skip state keep; the crate renderer declares
			// apply-once off to prevent that.
			crateApp := mustGetApp(ctx, systemNS, crateWidgetKit)
			Expect(crateApp.Labels).Should(HaveKey(oam.LabelAddonName))
			Expect(policyNames(crateApp)).Should(ContainElement("crate-state-keep"))

			td := traitDefinitionObj(testNS, scope.Text("widget-kit-inline-v1-labeler"))
			before := uidOf(td)
			Expect(k8sClient.Delete(ctx, td)).Should(Succeed())
			waitBack(traitDefinitionObj(testNS, scope.Text("widget-kit-inline-v1-labeler")), reconcileWait)
			Expect(uidOf(traitDefinitionObj(testNS, scope.Text("widget-kit-inline-v1-labeler")))).ShouldNot(Equal(before))
		})

		It("reverts an edited line auxiliary ConfigMap", func() {
			cm, err := getConfigMap(ctx, testNS, scope.Text("widget-kit-inline-v1-line-config"))
			Expect(err).ShouldNot(HaveOccurred())
			cm.Data["configRevision"] = "tampered"
			Expect(k8sClient.Update(ctx, cm)).Should(Succeed())
			eventuallyReconciled(ctx, []client.Object{appRef(systemNS, crateWidgetKit)}, reconcileWait, func(g Gomega) {
				got, err := getConfigMap(ctx, testNS, scope.Text("widget-kit-inline-v1-line-config"))
				g.Expect(err).ShouldNot(HaveOccurred())
				g.Expect(got.Data["configRevision"]).Should(Equal("1"))
			})
		})

		It("recreates a deleted line auxiliary custom resource", func() {
			class := unstructuredObj(widgetClassGVK, "", scope.Text("widget-kit-inline-v1-standard"))
			Expect(k8sClient.Delete(ctx, class)).Should(Succeed())
			waitBack(unstructuredObj(widgetClassGVK, "", scope.Text("widget-kit-inline-v1-standard")), reconcileWait)
		})

		It("recreates a deleted crate CRD, and the consumer's Widget comes back on its own next state keep", func() {
			Expect(k8sClient.Delete(ctx, crd(widgetsCRD))).Should(Succeed())
			waitBack(crd(widgetsCRD), reconcileWait)
			waitBack(unstructuredObj(widgetGVK, testNS, "blue-widget"), 5*time.Minute)
		})

		It("recreates a deleted addon-level definition", func() {
			Expect(k8sClient.Delete(ctx, traitDefinitionObj(systemNS, scope.Text("platform-owner-inline")))).Should(Succeed())
			waitBack(traitDefinitionObj(systemNS, scope.Text("platform-owner-inline")), reconcileWait)
		})

		It("recreates a deleted crate Application, whose finalizer first removed everything it applied", func() {
			before := uidOf(&v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: crateWidgetKit, Namespace: systemNS}})
			deleteApp(ctx, systemNS, crateWidgetKit)
			waitAppGone(ctx, systemNS, crateWidgetKit, reconcileWait)
			Expect(isNotFound(ctx, crd(widgetsCRD))).Should(BeTrue(), "the finalizer removed the CRD")
			Expect(isNotFound(ctx, componentDefinitionObj(testNS, scope.Text("widget-kit-inline-v1-widget")))).Should(BeTrue())
			waitBack(&v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: crateWidgetKit, Namespace: systemNS}}, reconcileWait)
			waitAppRunning(ctx, systemNS, crateWidgetKit, installWait)
			Expect(uidOf(&v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: crateWidgetKit, Namespace: systemNS}})).ShouldNot(Equal(before))
			waitBack(unstructuredObj(widgetGVK, testNS, "blue-widget"), 5*time.Minute)
		})

		It("recreates a deleted addon Application, cascading through the crate Application", func() {
			deleteApp(ctx, systemNS, addonWidgetPlatform)
			waitAppGone(ctx, systemNS, addonWidgetPlatform, reconcileWait)
			waitAppGone(ctx, systemNS, crateWidgetKit, reconcileWait)
			waitBack(&v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: addonWidgetPlatform, Namespace: systemNS}}, 5*time.Minute)
			waitAppRunning(ctx, systemNS, addonWidgetPlatform, installWait)
			waitAppRunning(ctx, systemNS, crateWidgetKit, installWait)
			waitAppRunning(ctx, testNS, widgetPlatformApp, reconcileWait)
		})
	})

	// --- Scenario 12i ---
	Context("deleting the addon while something still uses its inline crate (scenario 12i)", Ordered, Label("addon-crate-scenario-12i"), func() {
		scope := scenarioScopes["12i"]
		var widgetPlatformApp string
		var addonWidgetPlatform string
		var crateWidgetKit string
		var widgetsCRD string
		var testNS string
		widgetGVK := widgetGVK
		addonApplication := scope.addonApplication
		expectConsumerOfRemovedDefinition := scope.expectInlineConsumerOfRemovedDefinition
		testdataPath := scope.Path
		uninstall := func(app, addon string, crates ...string) {
			scope.uninstall(ctx, app, addon, crates...)
		}
		BeforeAll(func() {
			widgetPlatformApp = scope.Text("widget-platform-inline")
			addonWidgetPlatform = scope.Text("addon-widget-platform-inline")
			crateWidgetKit = scope.Text("crate-widget-kit-inline")
			widgetsCRD = scope.Text("widgets.kitinline.example.com")
			testNS = scope.Namespace
			widgetGVK = scope.InlineGVK("Widget")
			scope.prepare(ctx)
		})

		install := func() {
			Expect(k8sClient.Create(ctx, addonApplication(widgetPlatformApp, scope.Text("widget-platform-inline"), "1.0.0", nil))).Should(Succeed())
			waitAppRunning(ctx, testNS, widgetPlatformApp, installWait)
		}

		BeforeAll(func() {
			install()
			waitAppRunning(ctx, systemNS, crateWidgetKit, shortWait)
			Expect(applyManifestFile(ctx, testdataPath("apps", "consumer-blue-widget-inline.yaml"))).Should(Succeed())
			waitAppRunning(ctx, testNS, "widget-consumer-inline", shortWait)
			_, err := getConfigMap(ctx, testNS, "blue-widget-card")
			Expect(err).ShouldNot(HaveOccurred())
			DeferCleanup(func() {
				deleteApp(ctx, testNS, "widget-consumer-inline")
				waitAppGone(ctx, testNS, "widget-consumer-inline", reconcileWait)
				if !isNotFound(ctx, &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: widgetPlatformApp, Namespace: testNS}}) {
					uninstall(widgetPlatformApp, addonWidgetPlatform, crateWidgetKit)
				}
				waitGone(ctx, crd(widgetsCRD), reconcileWait)
			})
		})

		It("uninstalls with no in-use guard: the chain and the CRD go, the consumer keeps its built-in objects and turns unhealthy", func() {
			uninstall(widgetPlatformApp, addonWidgetPlatform, crateWidgetKit)
			_, err := getConfigMap(ctx, testNS, "blue-widget-card")
			Expect(err).ShouldNot(HaveOccurred(), "a built-in kind survives; only the Widget went with its CRD")

			Expect(isNotFound(ctx, crd(widgetsCRD))).Should(BeTrue(), "the Widget kind went with the crate")

			// The Widget went with its CRD, so only the refusal and the parse
			// failure are left to check.
			expectConsumerOfRemovedDefinition(ctx, "widget-consumer-inline", scope.Text("widget-kit-inline/v1/widget"), "", "after-uninstall")
			_, err = getConfigMap(ctx, testNS, "blue-widget-card")
			Expect(err).ShouldNot(HaveOccurred(), "the built-in object is still there while the consumer fails to parse")
		})

		It("re-installing heals the consumer", func() {
			install()
			bumpPublishVersion(ctx, testNS, "widget-consumer-inline", "after-reinstall")
			waitAppRunning(ctx, testNS, "widget-consumer-inline", reconcileWait)
			w, err := getUnstructured(ctx, widgetGVK, testNS, "blue-widget")
			Expect(err).ShouldNot(HaveOccurred())
			Expect(w.GetLabels()).Should(HaveKeyWithValue(scope.Text("kitinline.example.com/tier"), "gold"))
		})

		It("deletes a consumer cleanly after its definitions are gone", func() {
			uninstall(widgetPlatformApp, addonWidgetPlatform, crateWidgetKit)
			deleteApp(ctx, testNS, "widget-consumer-inline")
			waitAppGone(ctx, testNS, "widget-consumer-inline", reconcileWait)
			waitGone(ctx, configMapObj(testNS, "blue-widget-card"), shortWait)
		})
	})

	// --- Scenario 13i ---
	Context("one owner per inline crate (scenario 13i)", Ordered, Label("addon-crate-scenario-13i"), func() {
		scope := scenarioScopes["13i"]
		var testNS string
		addonApplication := scope.addonApplication
		BeforeAll(func() {
			testNS = scope.Namespace
			scope.prepare(ctx)
		})

		It("refuses a second addon importing the same inline crate until the first owner is gone", func() {
			// widget-platform-inline and kit-suite-inline both bundle
			// widget-kit-inline, so this is the external scenario 13 conflict
			// dispatched through a type: k8s-objects component instead of
			// type: crate. MustBeControlledByApp (pkg/utils/apply/apply.go) is
			// generic across component types, so the failure mode is the same.
			platformApp, suiteApp := scope.Text("widget-platform-inline"), scope.Text("kit-suite-inline")
			addonPlatform, addonSuite := scope.Text("addon-widget-platform-inline"), scope.Text("addon-kit-suite-inline")
			crateWidget, crateGadget := scope.Text("crate-widget-kit-inline"), scope.Text("crate-gadget-kit-inline")
			Expect(k8sClient.Create(ctx, addonApplication(platformApp, scope.Text("widget-platform-inline"), "1.0.0", nil))).Should(Succeed())
			DeferCleanup(func() {
				deleteApp(ctx, testNS, platformApp)
				scope.uninstall(ctx, suiteApp, addonSuite, crateWidget, crateGadget)
				waitAppGone(ctx, systemNS, addonPlatform, reconcileWait)
			})
			waitAppRunning(ctx, testNS, platformApp, installWait)

			Expect(k8sClient.Create(ctx, addonApplication(suiteApp, scope.Text("kit-suite-inline"), "1.0.0", nil))).Should(Succeed())
			waitAppStatusContains(ctx, systemNS, addonSuite,
				scope.Text("existing object Application vela-system/crate-widget-kit-inline is managed by other application vela-system/addon-widget-platform-inline"), reconcileWait)
			waitAppRunning(ctx, systemNS, crateGadget, installWait)
			Expect(mustGetApp(ctx, systemNS, crateWidget).Labels).Should(HaveKeyWithValue(oam.LabelAppName, addonPlatform))
			Expect(mustGetApp(ctx, systemNS, crateGadget).Labels).Should(HaveKeyWithValue(oam.LabelAppName, addonSuite))
			Expect(mustGetApp(ctx, systemNS, addonSuite).Status.Phase).ShouldNot(Equal(common.ApplicationRunning))
			Eventually(func(g Gomega) {
				svc := findService(getAppG(g, ctx, testNS, suiteApp), scope.Text("kit-suite-inline"))
				g.Expect(svc).ShouldNot(BeNil())
				g.Expect(svc.Healthy).Should(BeFalse())
				g.Expect(svc.Message).Should(ContainSubstring("workflowFailed"))
			}, reconcileWait, pollInterval).Should(Succeed())
			Expect(mustGetApp(ctx, testNS, suiteApp).Status.Phase).ShouldNot(Equal(common.ApplicationRunning))

			By("removing the other owner")
			deleteApp(ctx, testNS, platformApp)
			waitAppGone(ctx, systemNS, addonPlatform, reconcileWait)
			waitAppGone(ctx, testNS, platformApp, reconcileWait)

			By("restarting the second addon's workflow")
			restartWorkflow(ctx, systemNS, addonSuite, "true")
			waitAppRunning(ctx, systemNS, addonSuite, retryWait)
			Eventually(func(g Gomega) string {
				return getAppG(g, ctx, systemNS, crateWidget).Labels[oam.LabelAppName]
			}, reconcileWait, pollInterval).Should(Equal(addonSuite))
			waitAppRunning(ctx, testNS, suiteApp, reconcileWait)
		})
	})

	// --- Scenario 14i ---
	Context("broken inline crates (scenario 14i)", Ordered, Label("addon-crate-scenario-14i"), func() {
		scope := scenarioScopes["14i"]
		var appName string
		var testNS string
		addonApplication := scope.addonApplication
		BeforeAll(func() {
			testNS = scope.Namespace
			appName = scope.Text("broken-imports-inline")
			scope.prepare(ctx)
			DeferCleanup(func() {
				deleteApp(ctx, testNS, appName)
				waitAppGone(ctx, systemNS, scope.Text("addon-broken-imports-inline"), reconcileWait)
				Expect(isNotFound(ctx, configMapObj(systemNS, scope.Text("broken-imports-inline-marker")))).Should(BeTrue())
			})
		})

		It("fails the type: addon component itself when an inline crate is malformed or collides, installing nothing", func() {
			// Unlike crates/_imports.cue (resolved lazily by a type: crate
			// component's CueX provider, after the addon's own resources are
			// already dispatched), inline crates are parsed eagerly while the
			// addon package itself is read. Any parse failure or name collision
			// surfaces from the resolveAndRender call that builds the addon's
			// whole component list, so every case here installs nothing.
			cases := []struct{ version, fragment string }{
				{"1.0.1", `missing _crate.cue`},
				{"1.0.2", `crate declares no API lines`},
				{"1.0.3", `is declared more than once`},
			}
			for _, tc := range cases {
				By("broken-imports-inline " + tc.version)
				waitAppGone(ctx, testNS, appName, reconcileWait)
				Expect(k8sClient.Create(ctx, addonApplication(appName, scope.Text("broken-imports-inline"), tc.version, nil))).Should(Succeed())
				waitAppStatusContains(ctx, testNS, appName, tc.fragment, reconcileWait)
				if tc.version == "1.0.3" {
					// Names both colliding sources, not just the generic fragment.
					text := appStatusText(mustGetApp(ctx, testNS, appName))
					Expect(text).Should(SatisfyAll(
						ContainSubstring(scope.Text(`"widget-kit"`)), ContainSubstring("crates/_imports.cue"), ContainSubstring(scope.Text("crates/widget-kit"))))
				}
				Expect(mustGetApp(ctx, testNS, appName).Status.Phase).ShouldNot(Equal(common.ApplicationRunning))
				Expect(isNotFound(ctx, &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: scope.Text("addon-broken-imports-inline"), Namespace: systemNS}})).Should(BeTrue())
				Expect(isNotFound(ctx, configMapObj(systemNS, scope.Text("broken-imports-inline-marker")))).Should(BeTrue())
				deleteApp(ctx, testNS, appName)
				waitAppGone(ctx, testNS, appName, shortWait)
			}
		})
	})

	// --- Scenario 16i ---
	Context("vela addon enable installs the same addon with its inline crate (scenario 16i)", Ordered, Label("addon-crate-scenario-16i"), func() {
		scope := scenarioScopes["16i"]
		BeforeAll(func() {
			scope.prepare(ctx)
			// The legacy installer downloads the addon in the CLI process,
			// through the stored registry record.
			skipUnlessHostReachesCluster(addonRegistry, "vela addon enable")
		})

		AfterAll(func() {
			_, _ = runVela("addon", "disable", scope.Text("widget-platform-inline"), "-f")
			waitAppGone(ctx, systemNS, scope.Text("addon-widget-platform-inline"), reconcileWait)
		})

		It("the CLI installs the inline crate as a k8s-objects component", func() {
			runVelaSucceed("addon", "enable", addonRegistryName+scope.Text("/widget-platform-inline"), "--version", "1.0.0", "-y")
			app := mustGetApp(ctx, systemNS, scope.Text("addon-widget-platform-inline"))
			Expect(componentNames(app)).Should(ContainElement(scope.Text("crate-widget-kit-inline")))
			for _, c := range app.Spec.Components {
				if c.Name == scope.Text("crate-widget-kit-inline") {
					Expect(c.Type).Should(Equal("k8s-objects"))
				}
			}
			waitAppRunning(ctx, systemNS, scope.Text("addon-widget-platform-inline"), reconcileWait)
			waitAppRunning(ctx, systemNS, scope.Text("crate-widget-kit-inline"), reconcileWait)
			Expect(crateDefinitionNames(ctx, systemNS, scope.Text("widget-kit-inline"))).ShouldNot(BeEmpty())

			By("vela addon disable removes the crate with the addon")
			runVelaSucceed("addon", "disable", scope.Text("widget-platform-inline"))
			waitAppGone(ctx, systemNS, scope.Text("addon-widget-platform-inline"), reconcileWait)
			waitAppGone(ctx, systemNS, scope.Text("crate-widget-kit-inline"), reconcileWait)
		})
	})

	// --- Scenario 19 ---
	Context("inline and imported crates in one addon (scenario 19)", Ordered, Label("addon-crate-scenario-19"), func() {
		scope := scenarioScopes["19"]
		var appName, addonApp, crateInline, crateImported string
		var testNS string
		BeforeAll(func() {
			appName = scope.Text("inline-mixed")
			addonApp = scope.Text("addon-inline-mixed")
			crateInline = scope.Text("crate-inline-kit")
			crateImported = scope.Text(fixtureCrateWidgetKit)
			testNS = scope.Namespace
			scope.prepare(ctx)
		})

		It("renders an inline k8s-objects component and an imported type: crate component side by side", func() {
			Expect(k8sClient.Create(ctx, scope.addonApplication(appName, scope.Text("inline-mixed"), "1.0.0", nil))).Should(Succeed())
			waitAppRunning(ctx, testNS, appName, installWait)
			waitAppRunning(ctx, systemNS, addonApp, shortWait)
			waitAppRunning(ctx, systemNS, crateInline, shortWait)
			waitAppRunning(ctx, systemNS, crateImported, shortWait)

			app := mustGetApp(ctx, systemNS, addonApp)
			Expect(findComponent(app, crateImported).Type).Should(Equal("crate"))
			Expect(findComponent(app, crateInline).Type).Should(Equal("k8s-objects"))
			for _, name := range []string{crateImported, crateInline} {
				Expect(findComponent(app, name).DependsOn).Should(ContainElement(scope.Text("inline-mixed-resources")), name)
			}
		})

		It("deleting the user Application garbage-collects both nested crate Applications", func() {
			scope.uninstall(ctx, appName, addonApp, crateInline, crateImported)
		})
	})
})
