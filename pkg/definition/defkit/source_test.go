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

package defkit_test

import (
	"cuelang.org/go/cue/parser"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"sigs.k8s.io/yaml"

	"github.com/oam-dev/kubevela/pkg/definition/cachekey"
	"github.com/oam-dev/kubevela/pkg/definition/defkit"
	"github.com/oam-dev/kubevela/pkg/definition/defkit/placement"
)

// configMapSource is the shipped configmap-local source.
func configMapSource() *defkit.SourceDefinition {
	return defkit.NewSource("configmap-local").
		Description("Reads a ConfigMap's data from the Application's own namespace on the hub, or, with from: placement, from the cluster being rendered for. Values are strings, as Kubernetes stores them.").
		WithImports("vela/kube").
		Schema(defkit.Map("data").Of(defkit.ParamTypeString)).
		StorageTTL("5m").
		OnStaleFailure(defkit.StaleUseStale).
		Params(defkit.String("name").Description("Name of the ConfigMap"),
			defkit.String("from").Values("hub", "placement").Default("hub").Description("Where to read it. hub (the default) reads the Application's own namespace on the hub, wherever the component is placed. placement reads the cluster the component is rendered for: on the hub, the Application's own namespace; on another cluster, the namespace the Application's topology placed the component in.")).
		TemplateBody(`// On a managed cluster, the placement namespace is one the Application's topology deploys
// to, which the project is permitted to use. On the hub, a placement namespace could be
// another project's: the read runs as the controller, so it stays in the Application's own.
_onSpoke: parameter.from == "placement" && context.cluster != "local" && context.cluster != ""
_cluster: [if _onSpoke {context.cluster}, "local"][0]
_namespace: [if _onSpoke {context.namespace}, context.appNamespace][0]

_cm: kube.#Get & {
	$params: {
		cluster: _cluster
		resource: {
			apiVersion: "v1"
			kind:       "ConfigMap"
			metadata: {
				name:      parameter.name
				namespace: _namespace
			}
		}
	}
}

output: data: _cm.$returns.data`)
}

var _ = Describe("SourceDefinition", func() {
	It("identifies itself as a source", func() {
		src := defkit.NewSource("configmap-local")
		Expect(src.DefName()).To(Equal("configmap-local"))
		Expect(src.DefType()).To(Equal(defkit.DefinitionTypeSource))
	})

	It("carries its metadata", func() {
		src := defkit.NewSource("s").
			Description("d").
			Labels(map[string]string{"team": "a"}).
			Annotations(map[string]string{"owner": "b"}).
			Version("v1.2.0").
			StorageTTL("30s").
			OnStaleFailure(defkit.StaleFail)
		Expect(src.GetDescription()).To(Equal("d"))
		Expect(src.GetLabels()).To(HaveKeyWithValue("team", "a"))
		Expect(src.GetAnnotations()).To(HaveKeyWithValue("owner", "b"))
		Expect(src.GetVersion()).To(Equal("v1.2.0"))
		Expect(src.GetStorageTTL()).To(Equal("30s"))
		Expect(src.GetOnStaleFailure()).To(Equal(defkit.StaleFail))
	})

	It("writes the schema, storage, parameter and fetch inside the template", func() {
		out := configMapSource().ToCue()
		_, err := parser.ParseFile("-", out, parser.ParseComments)
		Expect(err).NotTo(HaveOccurred(), out)
		Expect(out).To(ContainSubstring(`type: "source"`))
		Expect(out).To(ContainSubstring(`"vela/kube"`))
		Expect(out).To(ContainSubstring("schema: {\n\t\tdata: [string]: string\n\t}"))
		Expect(out).To(ContainSubstring(`storageTTL:     "5m"`))
		Expect(out).To(ContainSubstring(`onStaleFailure: "use-stale"`))
		Expect(out).To(ContainSubstring("// +usage=Name of the ConfigMap"))
		Expect(out).To(ContainSubstring("\toutput: data: _cm.$returns.data"))
		Expect(out).NotTo(ContainSubstring("attributes"))
	})

	It("leaves storage out when nothing is set", func() {
		out := defkit.NewSource("s").Schema(defkit.String("v")).TemplateBody(`output: v: "x"`).ToCue()
		Expect(out).NotTo(ContainSubstring("storage"))
	})

	It("writes version and restrictions as attributes", func() {
		out := defkit.NewSource("s").Version("1.0.0").RestrictNamespaces("team-*").
			Schema(defkit.String("v")).TemplateBody(`output: v: "x"`).ToCue()
		Expect(out).To(ContainSubstring("attributes: {"))
		Expect(out).To(ContainSubstring(`version: "1.0.0"`))
		Expect(out).To(ContainSubstring(`"team-*"`))
	})

	It("detects imports its schema and parameters need", func() {
		out := defkit.NewSource("s").
			Schema(defkit.String("v")).
			Params(defkit.String("team").MinLen(3)).
			TemplateBody(`output: v: parameter.team`).ToCue()
		Expect(out).To(ContainSubstring(`"strings"`))
	})

	It("takes raw CUE whole, under its own name", func() {
		out := defkit.NewSource("renamed").RawCUE(`"old": {type: "source"}
template: {}`).ToCue()
		Expect(out).To(HavePrefix(`"renamed": {type: "source"}`))
	})

	It("places itself", func() {
		src := defkit.NewSource("s").RunOn(placement.Label("provider").Eq("aws"))
		Expect(src.HasPlacement()).To(BeTrue())
	})

	Describe("ToYAML", func() {
		It("builds a SourceDefinition with a generated cache key", func() {
			bs, err := configMapSource().ToYAML()
			Expect(err).NotTo(HaveOccurred())
			var cr map[string]any
			Expect(yaml.Unmarshal(bs, &cr)).To(Succeed())
			Expect(cr["kind"]).To(Equal("SourceDefinition"))
			md := cr["metadata"].(map[string]any)
			Expect(md["name"]).To(Equal("configmap-local"))
			annos := md["annotations"].(map[string]any)
			Expect(annos).To(HaveKey(cachekey.RulesAnnotation))
			Expect(annos).To(HaveKey(cachekey.RulesVersionAnnotation))
			tpl := cr["spec"].(map[string]any)["schematic"].(map[string]any)["cue"].(map[string]any)["template"].(string)
			Expect(tpl).To(ContainSubstring(cachekey.InternalField))
			Expect(tpl).To(ContainSubstring("schema:"))
		})

		It("sets version and restrictions on the spec", func() {
			bs, err := configMapSource().Version("1.0.0").RestrictNamespaces("team-a").ToYAML()
			Expect(err).NotTo(HaveOccurred())
			var cr map[string]any
			Expect(yaml.Unmarshal(bs, &cr)).To(Succeed())
			spec := cr["spec"].(map[string]any)
			Expect(spec["version"]).To(Equal("1.0.0"))
			Expect(spec).To(HaveKey("restrictions"))
		})
	})

	Describe("Register", func() {
		AfterEach(defkit.Clear)

		It("lists sources", func() {
			defkit.Register(configMapSource())
			Expect(defkit.Sources()).To(HaveLen(1))
			bs, err := defkit.ToJSON()
			Expect(err).NotTo(HaveOccurred())
			Expect(string(bs)).To(ContainSubstring(`"type":"source"`))
		})

		DescribeTable("refuses a source the controller would refuse",
			func(src *defkit.SourceDefinition, msg string) {
				Expect(func() { defkit.Register(src) }).To(PanicWith(ContainSubstring(msg)))
			},
			Entry("no schema", defkit.NewSource("s").TemplateBody(`output: {}`), "schema"),
			Entry("a TTL that is not a duration", configMapSource().StorageTTL("soon"), "storageTTL"),
			Entry("a TTL that is not positive", configMapSource().StorageTTL("0s"), "storageTTL"),
			Entry("an unknown stale policy", configMapSource().OnStaleFailure("retry"), "onStaleFailure"),
		)

		It("lets raw CUE through without a schema", func() {
			Expect(func() {
				defkit.Register(defkit.NewSource("s").RawCUE(`s: {type: "source"}
template: {}`))
			}).NotTo(Panic())
		})
	})
})
