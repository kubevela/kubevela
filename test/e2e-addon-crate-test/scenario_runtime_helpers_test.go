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
	"os"
	"path/filepath"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	pkgaddon "github.com/oam-dev/kubevela/pkg/addon"
	pkgcrate "github.com/oam-dev/kubevela/pkg/crate"
)

func (s *scenarioScope) prepare(ctx context.Context) {
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{
		Name: s.Namespace, Labels: map[string]string{"e2e.oam.dev/addon-crate-scope": s.Namespace},
	}}
	Expect(k8sClient.Create(ctx, ns)).To(Succeed(), "scenario namespace must be fresh")
	// Registered before scenario-specific cleanup, so it runs last and also
	// handles failures in a scenario's installation BeforeAll.
	DeferCleanup(func() { s.cleanup(ctx) })
}

func (s *scenarioScope) cleanup(ctx context.Context) {
	namespace := &corev1.Namespace{}
	err := k8sClient.Get(ctx, client.ObjectKey{Name: s.Namespace}, namespace)
	if apierrors.IsNotFound(err) {
		return
	}
	Expect(err).To(Succeed())
	if namespace.Labels["e2e.oam.dev/addon-crate-scope"] != s.Namespace {
		return // Never clean up a namespace whose creation collided.
	}
	var apps v1beta1.ApplicationList
	err = k8sClient.List(ctx, &apps, client.InNamespace(s.Namespace))
	Expect(err == nil || apierrors.IsNotFound(err)).To(BeTrue(), "list scenario Applications: %v", err)
	for i := range apps.Items {
		deleteApp(ctx, s.Namespace, apps.Items[i].Name)
	}
	for _, addon := range fixtureAddons {
		waitAppGone(ctx, systemNS, "addon-"+s.Text(addon), reconcileWait)
	}
	for _, crate := range fixtureCrates {
		waitAppGone(ctx, systemNS, "crate-"+s.Text(crate), reconcileWait)
	}
	Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, namespace))).To(Succeed())
	waitGone(ctx, namespace, reconcileWait)
	for _, ns := range []string{s.Text("widget-platform-system"), s.Text("widget-platform-inline-system")} {
		// Their owning addon Applications remove these namespaces. Do not
		// forcibly delete an unrelated namespace if addon creation collided.
		waitGone(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}}, reconcileWait)
	}
}

func (s *scenarioScope) addonApplication(name, addon, version string, props map[string]interface{}) *v1beta1.Application {
	return addonApplication(s.Namespace, name, addon, version, props)
}

func (s *scenarioScope) setAddonVersion(ctx context.Context, name, version string) {
	setAddonVersion(ctx, s.Namespace, name, version)
}

func (s *scenarioScope) expectConsumerOfRemovedDefinition(ctx context.Context, name, definition, widget, publishVersion string) {
	expectConsumerOfRemovedDefinition(ctx, s.Namespace, s.GVK("Widget"), name, definition, widget, publishVersion)
}

func (s *scenarioScope) expectInlineConsumerOfRemovedDefinition(ctx context.Context, name, definition, widget, publishVersion string) {
	expectConsumerOfRemovedDefinition(ctx, s.Namespace, s.InlineGVK("Widget"), name, definition, widget, publishVersion)
}

func (s *scenarioScope) publishCrateFixture(dir string, extra ...string) string {
	args := append([]string{"crate", "publish", s.Path("crates", dir), crateRegistry.host, "--force"}, extra...)
	return runVelaSucceed(args...)
}

// pushCrateToChartMuseum publishes testdata/crates/<dir> to the ChartMuseum
// the addons are pushed to. The suite registers that registry after every
// fixture is published, so this uploads to the endpoint this process reaches
// rather than through vela crate publish --registry. The registry is marked as
// an addon registry, as a stored one is: an http:// URL outside the addon list
// is a plain-HTTP OCI registry, not a chart repository.
func (s *scenarioScope) pushCrateToChartMuseum(dir string) {
	artifact, err := pkgcrate.PackageCrate(s.Path("crates", dir), "")
	Expect(err).NotTo(HaveOccurred())
	museum := pkgaddon.Registry{Name: addonRegistryName, Helm: &pkgaddon.HelmSource{URL: addonRegistry.host}}.AddedTo(pkgaddon.AddonRegistries)
	Expect(pkgaddon.PushChartRepository(context.Background(), museum, artifact.Crate.Name, artifact.Tag, artifact.Archive, true)).To(Succeed())
}

// publishModuleFixture publishes testdata/modules/<dir> as a definition module
// at version, to the crate registry its crate lines read it from.
func (s *scenarioScope) publishModuleFixture(dir, version string) string {
	return runVelaSucceed("def", "publish-module", s.Path("modules", dir), crateRegistry.host, "--version", version, "--force")
}

func (s *scenarioScope) pushAddonFixture(dir string) string {
	tmp, err := os.MkdirTemp("", "addon-push-")
	Expect(err).NotTo(HaveOccurred())
	DeferCleanup(func() { _ = os.RemoveAll(tmp) })
	target := filepath.Join(tmp, dir)
	Expect(copyDir(s.Path("addons", dir), target)).To(Succeed())
	args := []string{"addon", "push", target, addonRegistry.host, "-f"}
	switch {
	case strings.HasPrefix(dir, "broken-imports"):
		// Refusing an unparsable _imports.cue is the controller's part under test.
		args = append(args, "--skip-lint")
	case strings.HasPrefix(dir, "mod-suite"):
		// The lint fetches the modules through the stored registry record,
		// which the test process may not reach; vela-core fetching them is
		// what the scenario checks.
		args = append(args, "--skip-lint")
	}
	return runVelaSucceed(args...)
}

func (s *scenarioScope) uninstall(ctx context.Context, appName, addonAppName string, crateApps ...string) {
	deleteApp(ctx, s.Namespace, appName)
	waitAppGone(ctx, s.Namespace, appName, shortWait)
	waitAppGone(ctx, systemNS, addonAppName, reconcileWait)
	for _, crate := range crateApps {
		waitAppGone(ctx, systemNS, crate, reconcileWait)
		name := ""
		switch crate {
		case s.Text("crate-widget-kit"):
			name = s.Text("widgets.kit.example.com")
		case s.Text("crate-gadget-kit"):
			name = s.Text("gadgets.kit.example.com")
		case s.Text("crate-widget-kit-inline"):
			name = s.Text("widgets.kitinline.example.com")
		case s.Text("crate-gadget-kit-inline"):
			name = s.Text("gadgets.kitinline.example.com")
		}
		if name != "" {
			waitGone(ctx, &apiextensionsv1.CustomResourceDefinition{ObjectMeta: metav1.ObjectMeta{Name: name}}, shortWait)
		}
	}
}

// Publish only what each scenario needs. All addon versions are available
// before rendering starts; crate upgrades remain actions in the 08/07 chain.
func (s *scenarioScope) publishInitialFixtures() {
	crates := []string{"widget-kit-1.0.0"}
	addons := []string{"widget-platform-1.0.0"}
	switch s.ID {
	case "01":
		crates = append(crates, "gadget-kit-1.0.0", "probe-kit-1.0.0-a")
		addons = []string{"widget-platform-1.0.0", "widget-platform-1.1.0", "widget-platform-1.2.0", "kit-suite-1.0.0", "kit-suite-2.0.0", "widget-latest-1.0.0", "import-options-1.0.0", "cache-probe-1.0.0-a"}
		for _, version := range []string{"1.0.1", "1.0.2", "1.0.3", "1.0.4", "1.0.5", "1.0.6", "1.0.7", "1.0.8"} {
			addons = append(addons, "broken-imports-"+version)
		}
	case "03", "10":
		crates = append(crates, "gadget-kit-1.0.0")
		addons = []string{"kit-suite-1.0.0", "kit-suite-2.0.0"}
	case "05":
		addons = []string{"import-options-1.0.0"}
	case "20":
		addons = []string{"placement-import-1.0.0"}
	case "21":
		addons = []string{"placement-plain-1.0.0", "placement-import-1.0.0"}
	case "22":
		crates, addons = nil, []string{"placement-inline-1.0.0"}
	// Inline crates ship inside the addon, so these publish no crate.
	case "02i", "04i", "11i", "12i", "16i":
		crates, addons = nil, []string{"widget-platform-inline-1.0.0"}
	case "07i":
		crates, addons = nil, []string{"widget-platform-inline-1.0.0", "widget-platform-inline-1.1.0", "widget-platform-inline-1.2.0"}
	case "03i", "10i":
		crates, addons = nil, []string{"kit-suite-inline-1.0.0", "kit-suite-inline-2.0.0"}
	case "13i":
		crates, addons = nil, []string{"widget-platform-inline-1.0.0", "kit-suite-inline-1.0.0"}
	case "14i":
		addons = []string{"broken-imports-inline-1.0.1", "broken-imports-inline-1.0.2", "broken-imports-inline-1.0.3"}
	case "19":
		addons = []string{"inline-mixed-1.0.0"}
	case "23":
		crates, addons = nil, []string{"cond-addon-1.0.0"}
	case "24":
		crates, addons = nil, []string{"flow-suite-1.0.0"}
	case "34":
		crates, addons = nil, []string{"drop-suite-1.0.0", "drop-suite-2.0.0"}
	case "35":
		crates, addons = nil, []string{"swap-suite-1.0.0", "swap-suite-1.1.0"}
	case "25":
		s.publishModuleFixture("mod-defs-1.0.0", "1.0.0")
		s.publishModuleFixture("mod-defs-2.0.0", "2.0.0")
		crates, addons = []string{"mod-kit-1.0.0"}, []string{"mod-suite-1.0.0"}
	case "26":
		crates, addons = []string{"widget-kit-1.0.0", "widget-kit-1.1.0", "widget-kit-1.2.0"}, []string{"range-suite-1.0.0"}
	case "30":
		crates, addons = []string{"dk-kit-1.0.0"}, []string{"dk-suite-1.0.0"}
	case "33":
		crates, addons = []string{"param-kit-1.0.0", "param-kit-2.0.0"}, []string{"param-suite-1.0.0", "param-suite-2.0.0"}
	case "31":
		for _, dir := range []string{"widget-kit-1.0.0", "widget-kit-1.1.0", "widget-kit-1.2.0"} {
			s.pushCrateToChartMuseum(dir)
		}
		crates, addons = nil, []string{"museum-suite-1.0.0"}
	case "32":
		addons = nil
	case "08":
		addons = []string{"widget-latest-1.0.0", "widget-platform-1.0.0", "widget-platform-1.1.0", "widget-platform-1.2.0"}
	case "09":
		crates, addons = []string{"probe-kit-1.0.0-a"}, []string{"cache-probe-1.0.0-a"}
	case "13", "18":
		crates = append(crates, "gadget-kit-1.0.0")
		if s.ID == "13" {
			addons = append(addons, "kit-suite-1.0.0")
		} else {
			addons = append(addons, "widget-platform-inline-1.0.0")
		}
	case "14":
		for _, version := range []string{"1.0.1", "1.0.2", "1.0.3", "1.0.4", "1.0.5", "1.0.6", "1.0.7", "1.0.8"} {
			addons = append(addons, "broken-imports-"+version)
		}
	}
	for _, dir := range crates {
		s.publishCrateFixture(dir)
	}
	for _, dir := range addons {
		s.pushAddonFixture(dir)
	}
}
