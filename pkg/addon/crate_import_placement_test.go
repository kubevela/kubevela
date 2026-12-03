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

package addon

import (
	"encoding/json"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"k8s.io/apimachinery/pkg/runtime"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	featuregatetesting "k8s.io/component-base/featuregate/testing"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/features"
)

// importWithPlacement is an _imports.cue with one import whose
// runtimeClusters field is the given CUE.
func importWithPlacement(placement string) string {
	return `imports: [{
    crate: "store"
    registry: "crates"
    version: "1.0.5"
    runtimeClusters: ` + placement + `
}]`
}

// addonPolicy is one of the addon Application's rendered policies.
func addonPolicy(name, typ string, properties map[string]interface{}) v1beta1.AppPolicy {
	raw, err := json.Marshal(properties)
	Expect(err).NotTo(HaveOccurred())
	return v1beta1.AppPolicy{Name: name, Type: typ, Properties: &runtime.RawExtension{Raw: raw}}
}

// renderedPlacement renders one import and returns its placement property, or
// nil and false when the component carries none.
func renderedPlacement(place *ImportPlacement, policies []v1beta1.AppPolicy) (interface{}, bool) {
	addon := &InstallPackage{Imports: []CrateImport{{Crate: "store", Enabled: true, RuntimeClusters: place}}}
	comps, err := RenderCrateComponents(addon, nil, nil, policies, nil)
	Expect(err).NotTo(HaveOccurred())
	Expect(comps).To(HaveLen(1))
	var props map[string]interface{}
	Expect(json.Unmarshal(comps[0].Properties.Raw, &props)).To(Succeed())
	got, ok := props["runtimeClusters"]
	return got, ok
}

var _ = Describe("parseCrateImports placement", func() {
	It("keeps a literal placement", func() {
		imports, err := parseCrateImports(importWithPlacement(`{ clusters: ["spoke-a", "spoke-b"] }`))
		Expect(err).NotTo(HaveOccurred())
		Expect(imports).To(HaveLen(1))
		Expect(imports[0].RuntimeClusters).To(Equal(&ImportPlacement{Clusters: []string{"spoke-a", "spoke-b"}}))
	})

	It("accepts fromPolicy and leaves it for the render to resolve", func() {
		imports, err := parseCrateImports(importWithPlacement(`{ fromPolicy: "topo-runtime" }`))
		Expect(err).NotTo(HaveOccurred())
		Expect(imports[0].RuntimeClusters).To(Equal(&ImportPlacement{FromPolicy: "topo-runtime"}))
	})

	It("leaves RuntimeClusters nil when the entry sets none", func() {
		imports, err := parseCrateImports(`imports: [{ crate: "store", registry: "crates" }]`)
		Expect(err).NotTo(HaveOccurred())
		Expect(imports[0].RuntimeClusters).To(BeNil())
	})

	It("still reads the alpha.3 placement as runtimeClusters", func() {
		imports, err := parseCrateImports(`imports: [{crate: "store", registry: "crates", placement: fromPolicy: "topo-runtime"}]`)
		Expect(err).NotTo(HaveOccurred())
		Expect(imports[0].RuntimeClusters).To(Equal(&ImportPlacement{FromPolicy: "topo-runtime"}))
	})

	It("still reads an alpha.3 import that sets both sources and placement", func() {
		imports, err := parseCrateImports(`imports: [{crate: "store", sources: [{registry: "crates", version: "1.0.5"}], placement: clusters: ["spoke"]}]`)
		Expect(err).NotTo(HaveOccurred())
		Expect(imports).To(Equal([]CrateImport{{Crate: "store", Enabled: true, Registry: "crates", Version: "1.0.5",
			RuntimeClusters: &ImportPlacement{Clusters: []string{"spoke"}}}}))
	})

	It("refuses placement beside runtimeClusters", func() {
		_, err := parseCrateImports(`imports: [{crate: "store", placement: clusters: ["a"], runtimeClusters: clusters: ["b"]}]`)
		Expect(err).To(MatchError(ContainSubstring(`crate "store": placement is the older spelling of runtimeClusters; set runtimeClusters only`)))
	})

	DescribeTable("rejects a bad placement",
		func(placement, want string) {
			_, err := parseCrateImports(importWithPlacement(placement))
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("crates/_imports.cue: " + want))
		},
		Entry("fromPolicy with clusters", `{ fromPolicy: "topo-runtime", clusters: ["spoke"] }`,
			`crate "store": runtimeClusters.fromPolicy cannot be combined with clusters, clusterLabelSelector or allowEmpty`),
		Entry("fromPolicy with allowEmpty", `{ fromPolicy: "topo-runtime", allowEmpty: true }`,
			`crate "store": runtimeClusters.fromPolicy cannot be combined with clusters, clusterLabelSelector or allowEmpty`),
		Entry("clusters and a selector", `{ clusters: ["spoke"], clusterLabelSelector: { tier: "runtime" } }`,
			`crate "store": runtimeClusters must set clusters or clusterLabelSelector, not both`),
		Entry("an empty placement", `{}`,
			`crate "store": runtimeClusters must set clusters or clusterLabelSelector`),
		Entry("an empty cluster list", `{ clusters: [] }`,
			`crate "store": runtimeClusters must list at least one cluster in clusters`),
	)
})

var _ = Describe("RenderCrateComponents placement", func() {
	It("writes a literal placement exactly", func() {
		got, ok := renderedPlacement(&ImportPlacement{Clusters: []string{"spoke-a", "spoke-b"}}, nil)
		Expect(ok).To(BeTrue())
		Expect(got).To(Equal(map[string]interface{}{"clusters": []interface{}{"spoke-a", "spoke-b"}}))

		got, ok = renderedPlacement(&ImportPlacement{ClusterLabelSelector: map[string]string{}, AllowEmpty: true}, nil)
		Expect(ok).To(BeTrue())
		Expect(got).To(Equal(map[string]interface{}{"clusterLabelSelector": map[string]interface{}{}, "allowEmpty": true}),
			"an empty selector matches every cluster and is kept")
	})

	It("copies the named topology policy's clusters and allowEmpty, never its namespace", func() {
		policies := []v1beta1.AppPolicy{
			addonPolicy("override-all", "override", map[string]interface{}{"components": []interface{}{}}),
			addonPolicy("topo-runtime", "topology", map[string]interface{}{
				"clusters": []interface{}{"spoke"}, "namespace": "addon-ns", "allowEmpty": true,
			}),
		}
		got, ok := renderedPlacement(&ImportPlacement{FromPolicy: "topo-runtime"}, policies)
		Expect(ok).To(BeTrue())
		Expect(got).To(Equal(map[string]interface{}{"clusters": []interface{}{"spoke"}, "allowEmpty": true}))
	})

	// The topology policy reads the deprecated clusterSelector spelling only
	// while the DeprecatedPolicySpec gate is on. fromPolicy reads it the same
	// way, so the crate never goes to clusters the addon itself does not.
	It("reads the deprecated clusterSelector spelling while the DeprecatedPolicySpec gate is on", func() {
		featuregatetesting.SetFeatureGateDuringTest(GinkgoT(), utilfeature.DefaultMutableFeatureGate, features.DeprecatedPolicySpec, true)
		policies := []v1beta1.AppPolicy{
			addonPolicy("by-label", "topology", map[string]interface{}{"clusterSelector": map[string]interface{}{"tier": "runtime"}}),
		}
		got, ok := renderedPlacement(&ImportPlacement{FromPolicy: "by-label"}, policies)
		Expect(ok).To(BeTrue())
		Expect(got).To(Equal(map[string]interface{}{"clusterLabelSelector": map[string]interface{}{"tier": "runtime"}}))
	})

	It("refuses the deprecated clusterSelector spelling while the DeprecatedPolicySpec gate is off", func() {
		featuregatetesting.SetFeatureGateDuringTest(GinkgoT(), utilfeature.DefaultMutableFeatureGate, features.DeprecatedPolicySpec, false)
		policies := []v1beta1.AppPolicy{
			addonPolicy("by-label", "topology", map[string]interface{}{"clusterSelector": map[string]interface{}{"tier": "runtime"}}),
		}
		addon := &InstallPackage{Imports: []CrateImport{{Crate: "store", Enabled: true, RuntimeClusters: &ImportPlacement{FromPolicy: "by-label"}}}}
		_, err := RenderCrateComponents(addon, nil, nil, policies, nil)
		Expect(err).To(MatchError(`crates/_imports.cue: crate "store": runtimeClusters.fromPolicy "by-label": the policy sets the deprecated clusterSelector, which is ignored unless the DeprecatedPolicySpec feature gate is on; use clusterLabelSelector`))
	})

	DescribeTable("rejects a fromPolicy that cannot be resolved",
		func(policy, want string) {
			policies := []v1beta1.AppPolicy{
				addonPolicy("override-all", "override", map[string]interface{}{"components": []interface{}{}}),
				addonPolicy("ns-only", "topology", map[string]interface{}{"namespace": "addon-ns"}),
			}
			addon := &InstallPackage{Imports: []CrateImport{{Crate: "store", Enabled: true, RuntimeClusters: &ImportPlacement{FromPolicy: policy}}}}
			_, err := RenderCrateComponents(addon, nil, nil, policies, nil)
			Expect(err).To(MatchError(want))
		},
		Entry("a missing policy", "does-not-exist",
			`crates/_imports.cue: crate "store": runtimeClusters.fromPolicy "does-not-exist": no such policy`),
		Entry("not a topology policy", "override-all",
			`crates/_imports.cue: crate "store": runtimeClusters.fromPolicy "override-all" is a override policy, not topology`),
		Entry("a policy that selects no clusters", "ns-only",
			`crates/_imports.cue: crate "store": runtimeClusters.fromPolicy "ns-only": the policy must set clusters or clusterLabelSelector`),
	)

	DescribeTable("sends an import with no placement where the addon goes",
		func(policies []v1beta1.AppPolicy, want map[string]interface{}) {
			got, ok := renderedPlacement(nil, policies)
			Expect(ok).To(BeTrue())
			Expect(got).To(Equal(want))
		},
		Entry("no topology policy: the addon is on the hub", nil,
			map[string]interface{}{"clusters": []interface{}{"local"}}),
		Entry("an override policy only", []v1beta1.AppPolicy{
			addonPolicy("override-all", "override", map[string]interface{}{"components": []interface{}{}}),
		}, map[string]interface{}{"clusters": []interface{}{"local"}}),
		Entry("one topology policy naming clusters", []v1beta1.AppPolicy{
			addonPolicy("topo-runtime", "topology", map[string]interface{}{"clusters": []interface{}{"spoke"}, "namespace": "addon-ns"}),
		}, map[string]interface{}{"clusters": []interface{}{"spoke"}}),
		Entry("one topology policy selecting every cluster", []v1beta1.AppPolicy{
			addonPolicy("deploy-addon-to-all-clusters", "topology", map[string]interface{}{"clusterLabelSelector": map[string]interface{}{}}),
		}, map[string]interface{}{"clusterLabelSelector": map[string]interface{}{}}),
		Entry("one topology policy selecting nothing, which is the hub", []v1beta1.AppPolicy{
			addonPolicy("ns-only", "topology", map[string]interface{}{"namespace": "addon-ns"}),
		}, map[string]interface{}{"clusters": []interface{}{"local"}}),
	)

	It("refuses an import with no placement when the addon has several topology policies", func() {
		policies := []v1beta1.AppPolicy{
			addonPolicy("topo-hub", "topology", map[string]interface{}{"clusters": []interface{}{"local"}}),
			addonPolicy("topo-spokes", "topology", map[string]interface{}{"clusters": []interface{}{"spoke"}}),
		}
		addon := &InstallPackage{Meta: Meta{Name: "storage"}, Imports: []CrateImport{{Crate: "store", Enabled: true}}}
		_, err := RenderCrateComponents(addon, nil, nil, policies, nil)
		Expect(err).To(MatchError(`addon "storage" places itself with several topology policies ("topo-hub", "topo-spokes"), so crate "store" must name one with runtimeClusters.fromPolicy in crates/_imports.cue`))

		got, ok := renderedPlacement(&ImportPlacement{FromPolicy: "topo-spokes"}, policies)
		Expect(ok).To(BeTrue())
		Expect(got).To(Equal(map[string]interface{}{"clusters": []interface{}{"spoke"}}))
	})
})
