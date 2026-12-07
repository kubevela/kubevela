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

package utils

import (
	"context"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/cuecontext"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/oam-dev/kubevela/pkg/definition/inherit"
)

const finalParent = `
output: {
	apiVersion: "apps/v1"
	kind:       "Deployment"
	metadata: name: context.name
	spec: template: spec: {
		// +final
		securityContext: {runAsNonRoot: true}
		containers: [{name: context.name, image: parameter.image}]
	}
}
parameter: image: string
`

var _ = Describe("ValidateInheritedTemplate and +final", func() {
	parent := []inherit.Level{{Name: "secure-web", Template: finalParent}}

	It("accepts a child that adds next to a final field", func() {
		child := "$super: properties: {image: parameter.image}\nparameter: image: *\"nginx\" | string\n" +
			"output: metadata: labels: team: \"a\"\n"
		_, err := ValidateInheritedTemplate(context.Background(), "team-web", child, parent, inherit.ComponentSurface)
		Expect(err).NotTo(HaveOccurred())
	})

	It("refuses a child that adds to a final field when it is written", func() {
		child := "$super: properties: {image: parameter.image}\nparameter: image: *\"nginx\" | string\n" +
			"output: spec: template: spec: securityContext: runAsUser: 0\n"
		_, err := ValidateInheritedTemplate(context.Background(), "team-web", child, parent, inherit.ComponentSurface)
		Expect(err).To(MatchError(ContainSubstring(
			"component team-web adds to output.spec.template.spec.securityContext, which secure-web marks +final")))
	})

	It("refuses a grandchild that adds to the root's final field", func() {
		ancestors := []inherit.Level{
			{Name: "middle-web", Template: "$super: properties: {image: parameter.image}\nparameter: image: string\n"},
			{Name: "secure-web", Template: finalParent},
		}
		child := "$super: properties: {image: \"nginx\"}\n" +
			"output: spec: template: spec: securityContext: runAsUser: 0\n"
		_, err := ValidateInheritedTemplate(context.Background(), "leaf-web", child, ancestors, inherit.ComponentSurface)
		Expect(err).To(MatchError(ContainSubstring("which secure-web marks +final")))
	})

	Context("a field that appears only once $super is filled", func() {
		const head = "$super: properties: {image: parameter.image}\nparameter: image: *\"nginx\" | string\n"

		It("refuses one under a condition on a constant the parent writes", func() {
			child := head + "output: {\n\tif $super.output.kind == \"Deployment\" {\n" +
				"\t\tspec: template: spec: securityContext: runAsUser: 0\n\t}\n}\n"
			_, err := ValidateInheritedTemplate(context.Background(), "team-web", child, parent, inherit.ComponentSurface)
			Expect(err).To(MatchError(ContainSubstring(
				"component team-web adds to output.spec.template.spec.securityContext, which secure-web marks +final")))
		})

		It("accepts a copy of the parent's output", func() {
			_, err := ValidateInheritedTemplate(context.Background(), "team-web", head+"output: $super.output\n",
				parent, inherit.ComponentSurface)
			Expect(err).NotTo(HaveOccurred())
		})

		It("leaves one under a condition on a parameter to the render", func() {
			child := head + "output: {\n\tif $super.output.spec.template.spec.containers[0].image == \"nginx\" {\n" +
				"\t\tspec: template: spec: securityContext: runAsUser: 0\n\t}\n}\n"
			_, err := ValidateInheritedTemplate(context.Background(), "team-web", child, parent, inherit.ComponentSurface)
			Expect(err).NotTo(HaveOccurred())

			compile := func(_ context.Context, src string) (cue.Value, error) {
				v := cuecontext.New().CompileString(src)
				return v, v.Err()
			}
			_, err = inherit.Render(context.Background(),
				append([]inherit.Level{{Name: "team-web", Template: child}}, parent...),
				"parameter: {}", "context: name: \"web\"\n", inherit.ComponentSurface, inherit.SameCompiler(compile))
			Expect(err).To(MatchError(ContainSubstring(
				"component team-web adds to output.spec.template.spec.securityContext, which secure-web marks +final")))

			_, err = inherit.Render(context.Background(),
				append([]inherit.Level{{Name: "team-web", Template: child}}, parent...),
				"parameter: image: \"busybox\"", "context: name: \"web\"\n", inherit.ComponentSurface, inherit.SameCompiler(compile))
			Expect(err).NotTo(HaveOccurred())
		})
	})
})
