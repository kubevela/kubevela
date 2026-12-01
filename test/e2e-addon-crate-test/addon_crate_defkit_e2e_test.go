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
	k8stypes "k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	veltypes "github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/definition/cachekey"
)

var _ = Describe("DefKit crates, compiled to CUE by the vela CLI", func() {
	ctx := context.Background()

	// --- Scenario 30 ---
	// dk-kit is a DefKit crate that vela crate publish compiles to CUE and
	// pushes without its Go; dk-suite imports it and carries dk-inline, an
	// inline DefKit crate that vela addon push compiles the same way.
	// vela-core builds no Go: it installs what was compiled under the crate
	// identity it stamps. dk-kit's v1 also holds a source, whose cache key is
	// re-keyed for its installed name.
	Context("a published and an inline DefKit crate, compiled by the vela CLI (scenario 30)", Ordered, Label("addon-crate-scenario-30"), func() {
		scope := scenarioScopes["30"]
		var appName, testNS string
		crates := map[string]string{}
		BeforeAll(func() {
			appName, testNS = scope.Text("dk-suite"), scope.Namespace
			for _, crate := range []string{"dk-kit", "dk-inline"} {
				crates[crate] = scope.Text(crate)
			}
			scope.prepare(ctx)
			Expect(k8sClient.Create(ctx, scope.addonApplication(appName, scope.Text("dk-suite"), "1.0.0", nil))).Should(Succeed())
			waitAppRunning(ctx, testNS, appName, installWait)
			waitAppRunning(ctx, systemNS, scope.Text("addon-dk-suite"), installWait)
			waitAppRunning(ctx, systemNS, "crate-"+crates["dk-kit"], installWait)
		})

		It("installs each compiled definition under the identity vela-core stamps", func() {
			component, inline := &v1beta1.ComponentDefinition{}, &v1beta1.ComponentDefinition{}
			source := &v1beta1.SourceDefinition{}
			for _, def := range []struct {
				obj          client.Object
				crate        string
				short        string
				crateOf      func() string
				apiVersionOf func() string
			}{
				{component, crates["dk-kit"], "kitweb", func() string { return component.Spec.Crate }, func() string { return component.Spec.APIVersion }},
				{source, crates["dk-kit"], "lookup", func() string { return source.Spec.Crate }, func() string { return source.Spec.APIVersion }},
				{inline, crates["dk-inline"], "kitweb", func() string { return inline.Spec.Crate }, func() string { return inline.Spec.APIVersion }},
			} {
				name := def.crate + "-v1-" + def.short
				Expect(k8sClient.Get(ctx, k8stypes.NamespacedName{Namespace: testNS, Name: name}, def.obj)).Should(Succeed(), name)
				Expect(def.obj.GetLabels()).Should(SatisfyAll(
					HaveKeyWithValue(veltypes.LabelDefinitionCrate, def.crate),
					HaveKeyWithValue(veltypes.LabelDefinitionCrateAPIVersion, "v1"),
					HaveKeyWithValue(veltypes.LabelDefinitionName, def.short),
				), name)
				Expect(def.obj.GetAnnotations()).Should(HaveKeyWithValue(veltypes.AnnoDefinitionCrateFullName, name), name)
				Expect(def.crateOf()).Should(Equal(def.crate), name)
				Expect(def.apiVersionOf()).Should(Equal("v1"), name)
			}
		})

		It("keys the DefKit source's cache by its installed name", func() {
			name := crates["dk-kit"] + "-v1-lookup"
			source := &v1beta1.SourceDefinition{}
			Expect(k8sClient.Get(ctx, k8stypes.NamespacedName{Namespace: testNS, Name: name}, source)).Should(Succeed())
			template := source.Spec.Schematic.CUE.Template
			// lookup's key reads no inputs, so the key is the installed name itself.
			Expect(sourceCacheKey(template)).Should(Equal(name), template)
			Expect(source.Annotations).Should(HaveKey(cachekey.RulesVersionAnnotation))
			Expect(cachekey.Verify(name, template, source.Annotations[cachekey.RulesAnnotation])).Should(Succeed())
		})

		It("runs an Application using a definition from each crate", func() {
			name := scope.Text("dk-app")
			app := &v1beta1.Application{
				ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: testNS},
				Spec: v1beta1.ApplicationSpec{Components: []common.ApplicationComponent{
					{Name: name + "-kit", Type: crates["dk-kit"] + "/v1/kitweb", Properties: rawExtension(map[string]interface{}{"message": "published"})},
					{Name: name + "-inline", Type: crates["dk-inline"] + "/v1/kitweb", Properties: rawExtension(map[string]interface{}{"message": "inline"})},
				}},
			}
			// The webhook reads definitions from a cache that can lag the crate install.
			Eventually(func() error { return k8sClient.Create(ctx, app.DeepCopy()) }, shortWait, pollInterval).Should(Succeed())
			waitAppRunning(ctx, testNS, name, reconcileWait)
			for component, want := range map[string][2]string{"-kit": {"published", "dk-kit"}, "-inline": {"inline", "dk-inline"}} {
				cm, err := getConfigMap(ctx, testNS, name+component)
				Expect(err).ShouldNot(HaveOccurred(), name+component)
				Expect(cm.Data).Should(HaveKeyWithValue("message", want[0]), name+component)
				Expect(cm.Data).Should(HaveKeyWithValue("compiled", want[1]), name+component, "the crate's Go compiled it")
			}
		})
	})
})
