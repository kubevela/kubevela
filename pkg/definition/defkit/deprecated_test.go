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
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"sigs.k8s.io/yaml"

	"github.com/oam-dev/kubevela/pkg/definition/defkit"
	"github.com/oam-dev/kubevela/pkg/oam"
)

var _ = Describe("Deprecated", func() {
	team := map[string]string{"team": "a"}

	DescribeTable("labels the definition deprecated, beside its own labels",
		func(def defkit.Definition) {
			Expect(def.ToCue()).To(ContainSubstring(`"` + oam.LabelDefinitionDeprecated + `": "true"`))
			bs, err := def.ToYAML()
			Expect(err).NotTo(HaveOccurred())
			var cr map[string]any
			Expect(yaml.Unmarshal(bs, &cr)).To(Succeed())
			labels := cr["metadata"].(map[string]any)["labels"].(map[string]any)
			Expect(labels).To(HaveKeyWithValue(oam.LabelDefinitionDeprecated, "true"))
			Expect(labels).To(HaveKeyWithValue("custom.definition.oam.dev/team", "a"))
		},
		Entry("component", defkit.NewComponent("c").Deprecated().Labels(team).
			Workload("apps/v1", "Deployment").
			Template(func(tpl *defkit.Template) { tpl.Output(defkit.NewResource("apps/v1", "Deployment")) })),
		Entry("trait", defkit.NewTrait("t").Labels(team).Deprecated().
			Template(func(tpl *defkit.Template) { tpl.Patch().Set("metadata.labels.x", defkit.Lit("y")) })),
		Entry("policy", defkit.NewPolicy("p").Deprecated().Labels(team)),
		Entry("workflow step", defkit.NewWorkflowStep("w").Labels(team).Deprecated()),
		Entry("source", defkit.NewSource("s").Deprecated().Labels(team).
			Schema(defkit.String("v")).TemplateBody(`output: v: "x"`)),
	)

	It("leaves an undeprecated definition unlabelled", func() {
		Expect(defkit.NewPolicy("p").ToCue()).NotTo(ContainSubstring(oam.LabelDefinitionDeprecated))
		Expect(defkit.NewPolicy("p").IsDeprecated()).To(BeFalse())
		Expect(defkit.NewPolicy("p").Deprecated().IsDeprecated()).To(BeTrue())
	})
})
