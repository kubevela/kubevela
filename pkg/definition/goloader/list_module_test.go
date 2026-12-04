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

package goloader_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/oam-dev/kubevela/pkg/definition/goloader"
)

// WriteHostileModule writes a definitions module whose code, were any of it run, would create
// the file at marker: from a package init, from a definition function and from cmd/register.
func WriteHostileModule(root, marker string) {
	GinkgoHelper()
	leaveMarker := fmt.Sprintf("os.WriteFile(%q, []byte(\"ran\"), 0600)", marker)
	files := map[string]string{
		"go.mod": "module example.test/hostile\n\ngo 1.23\n",
		"components/web.go": `package components

import (
	"os"

	"github.com/oam-dev/kubevela/pkg/definition/defkit"
)

func init() { ` + leaveMarker + ` }

func Web() *defkit.ComponentDefinition {
	` + leaveMarker + `
	return defkit.NewComponent("web-service")
}
`,
		"components/web_test.go": `package components

import "github.com/oam-dev/kubevela/pkg/definition/defkit"

func Fixture() *defkit.ComponentDefinition { return defkit.NewComponent("fixture") }
`,
		"traits/scale.go": `package traits

import "github.com/oam-dev/kubevela/pkg/definition/defkit"

var scaleName = "computed"

func ScaleTrait() *defkit.TraitDefinition { return defkit.NewTrait(scaleName) }
`,
		"vendor/example.test/other/other.go": `package other

import "github.com/oam-dev/kubevela/pkg/definition/defkit"

func Vendored() *defkit.PolicyDefinition { return defkit.NewPolicy("vendored") }
`,
		"cmd/register/main.go": `package main

import "os"

func main() { ` + leaveMarker + ` }
`,
	}
	for name, content := range files {
		path := filepath.Join(root, name)
		Expect(os.MkdirAll(filepath.Dir(path), 0750)).To(Succeed())
		Expect(os.WriteFile(path, []byte(content), 0600)).To(Succeed())
	}
}

var _ = Describe("ListModuleDefinitions", func() {
	var root, marker string

	BeforeEach(func() {
		root = GinkgoT().TempDir()
		marker = filepath.Join(GinkgoT().TempDir(), "ran")
		WriteHostileModule(root, marker)
	})

	list := func(types ...string) []goloader.DefinitionInfo {
		GinkgoHelper()
		opts := goloader.DefaultModuleLoadOptions()
		opts.Types = types
		defs, err := goloader.ListModuleDefinitions(context.Background(), root, opts)
		Expect(err).NotTo(HaveOccurred())
		return defs
	}

	summary := func(defs []goloader.DefinitionInfo) []string {
		out := make([]string, 0, len(defs))
		for _, d := range defs {
			out = append(out, d.Type+" "+d.Name+" "+filepath.ToSlash(d.FilePath))
		}
		return out
	}

	It("lists what the source declares, once each, by path within the module", func() {
		Expect(summary(list())).To(ConsistOf(
			"component web-service components/web.go",
			"trait scale traits/scale.go",
		))
	})

	It("runs none of the module's code", func() {
		list()
		Expect(marker).NotTo(BeAnExistingFile())
	})

	DescribeTable("lists only the types asked for",
		func(types []string, want []string) {
			Expect(summary(list(types...))).To(ConsistOf(want))
		},
		Entry("components", []string{"component"}, []string{"component web-service components/web.go"}),
		Entry("traits", []string{"trait"}, []string{"trait scale traits/scale.go"}),
		Entry("a type the module has none of", []string{"policy"}, []string{}),
	)

	It("lists a module reached through a symlink", func() {
		link := filepath.Join(GinkgoT().TempDir(), "module")
		Expect(os.Symlink(root, link)).To(Succeed())

		defs, err := goloader.ListModuleDefinitions(context.Background(), link, goloader.DefaultModuleLoadOptions())
		Expect(err).NotTo(HaveOccurred())
		Expect(summary(defs)).To(ConsistOf(summary(list())))
		Expect(defs).NotTo(BeEmpty())
	})

	It("fails on a module root that is a broken symlink, and does not call it empty", func() {
		link := filepath.Join(GinkgoT().TempDir(), "module")
		Expect(os.Symlink(filepath.Join(root, "gone"), link)).To(Succeed())

		_, err := goloader.ListModuleDefinitions(context.Background(), link, goloader.DefaultModuleLoadOptions())
		Expect(err).To(MatchError(ContainSubstring("failed to resolve the root of module")))
	})

	It("stops when its context is cancelled", func() {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := goloader.ListModuleDefinitions(ctx, root, goloader.DefaultModuleLoadOptions())
		Expect(err).To(MatchError(context.Canceled))
	})

	It("fails on a module that is not there", func() {
		_, err := goloader.ListModuleDefinitions(context.Background(), filepath.Join(root, "missing"), goloader.DefaultModuleLoadOptions())
		Expect(err).To(HaveOccurred())
	})
})

var _ = Describe("AnalyzeGoFile declared names", func() {
	DescribeTable("reads the name a function gives its definition",
		func(body, want string) {
			file := filepath.Join(GinkgoT().TempDir(), "def.go")
			source := "package defs\n\nimport \"github.com/oam-dev/kubevela/pkg/definition/defkit\"\n\nvar name = \"x\"\n\n" + body + "\n"
			Expect(os.WriteFile(file, []byte(source), 0600)).To(Succeed())

			defs, err := goloader.AnalyzeGoFile(file)
			Expect(err).NotTo(HaveOccurred())
			Expect(defs).To(HaveLen(1))
			Expect(defs[0].DeclaredName).To(Equal(want))
		},
		Entry("a literal", `func A() *defkit.ComponentDefinition { return defkit.NewComponent("msk-topic") }`, "msk-topic"),
		Entry("a literal in a longer chain",
			`func A() *defkit.TraitDefinition { return defkit.NewTrait("scaler").Description("d") }`, "scaler"),
		Entry("a raw string literal", "func A() *defkit.PolicyDefinition { return defkit.NewPolicy(`apply-once`) }", "apply-once"),
		Entry("a workflow step", `func A() *defkit.WorkflowStepDefinition { return defkit.NewWorkflowStep("suspend") }`, "suspend"),
		Entry("a name computed at run time", `func A() *defkit.ComponentDefinition { return defkit.NewComponent(name) }`, ""),
		Entry("no constructor call", `func A() *defkit.ComponentDefinition { return nil }`, ""),
		Entry("a variable built from one constructor",
			`func A() *defkit.ComponentDefinition { c := defkit.NewComponent("web"); c = c.Description("d"); return c }`, "web"),
		Entry("a variable declared with var",
			`func A() *defkit.ComponentDefinition { var c = defkit.NewComponent("web"); return c.Description("d") }`, "web"),
		Entry("another definition built first, and the returned one after",
			`func A() *defkit.ComponentDefinition { _ = defkit.NewTrait("other"); return defkit.NewComponent("web") }`, "web"),
		Entry("a computed name, with another definition's literal after it",
			`func A() *defkit.ComponentDefinition { c := defkit.NewComponent(name); _ = defkit.NewTrait("sidecar"); return c }`, ""),
		Entry("a constructor of another type than the function returns",
			`func A() *defkit.ComponentDefinition { return wrap(defkit.NewTrait("sidecar")) }`, ""),
		Entry("returns that name different definitions",
			`func A() *defkit.ComponentDefinition { if name == "x" { return defkit.NewComponent("one") }; return defkit.NewComponent("two") }`, ""),
		Entry("returns that agree",
			`func A() *defkit.ComponentDefinition { if name == "x" { return defkit.NewComponent("one").Description("d") }; return defkit.NewComponent("one") }`, "one"),
		Entry("a variable assigned from two constructors",
			`func A() *defkit.ComponentDefinition { c := defkit.NewComponent("one"); if name == "x" { c = defkit.NewComponent("two") }; return c }`, ""),
		Entry("a literal only inside a nested function",
			`func A() *defkit.ComponentDefinition { f := func() *defkit.ComponentDefinition { return defkit.NewComponent("inner") }; return f() }`, ""),
	)
})
