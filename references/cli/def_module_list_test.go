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

package cli

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/oam-dev/kubevela/pkg/utils/common"
	"github.com/oam-dev/kubevela/pkg/utils/util"
)

var _ = Describe("vela def list-module", func() {
	var (
		root, marker string
		out          *bytes.Buffer
		streams      util.IOStreams
	)

	BeforeEach(func() {
		root = GinkgoT().TempDir()
		marker = filepath.Join(GinkgoT().TempDir(), "ran")
		// were any of this module's code run, the marker file would exist
		leaveMarker := fmt.Sprintf("os.WriteFile(%q, []byte(\"ran\"), 0600)", marker)
		files := map[string]string{
			"go.mod": "module example.test/hostile\n\ngo 1.23\n",
			"components/web.go": `package components

import (
	"os"

	"github.com/oam-dev/kubevela/pkg/definition/defkit"
)

func init() { ` + leaveMarker + ` }

func Web() *defkit.ComponentDefinition { return defkit.NewComponent("web-service") }
`,
			"traits/scale.go": `package traits

import "github.com/oam-dev/kubevela/pkg/definition/defkit"

func Scale() *defkit.TraitDefinition { return defkit.NewTrait("scale") }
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
		out = &bytes.Buffer{}
		streams = util.IOStreams{In: os.Stdin, Out: out, ErrOut: out}
	})

	It("lists the module's definitions without running its code", func() {
		Expect(listModule(context.Background(), streams, root, listModuleOptions{})).To(Succeed())

		Expect(out.String()).To(MatchRegexp(`web-service\s+component\s+components/web\.go`))
		Expect(out.String()).To(MatchRegexp(`scale\s+trait\s+traits/scale\.go`))
		Expect(out.String()).To(ContainSubstring("the module's code was not run"))
		Expect(marker).NotTo(BeAnExistingFile())
	})

	It("lists only the types asked for", func() {
		Expect(listModule(context.Background(), streams, root, listModuleOptions{types: []string{"trait"}})).To(Succeed())

		Expect(out.String()).To(ContainSubstring("scale"))
		Expect(out.String()).NotTo(ContainSubstring("web-service"))
	})

	It("says so when the module declares nothing", func() {
		Expect(listModule(context.Background(), streams, GinkgoT().TempDir(), listModuleOptions{})).To(Succeed())
		Expect(out.String()).To(ContainSubstring("No definitions found."))
	})
})

var _ = Describe("Running a module's code", func() {
	const remote = "example.test/someone/definitions"

	var out *bytes.Buffer

	// streamsAnswering are streams whose input is what the user types at a prompt.
	streamsAnswering := func(answer string) util.IOStreams {
		return util.IOStreams{In: strings.NewReader(answer), Out: out, ErrOut: out}
	}

	BeforeEach(func() {
		out = &bytes.Buffer{}
		yes := assumeYes
		assumeYes = false
		DeferCleanup(func() { assumeYes = yes })
	})

	// atTerminal makes the command take its input for a terminal, or not.
	atTerminal := func(is bool) {
		was := isTerminal
		isTerminal = func(io.Reader) bool { return is }
		DeferCleanup(func() { isTerminal = was })
	}

	DescribeTable("is refused for a remote module nobody agreed to at the prompt",
		func(answer string) {
			atTerminal(true)
			err := confirmModuleCodeRuns(streamsAnswering(answer), remote, "v1.2.0")
			Expect(err).To(MatchError(ContainSubstring("was not run")))
			Expect(err).To(MatchError(ContainSubstring(remote + " (version v1.2.0)")))
			Expect(out.String()).To(ContainSubstring("Go code"))
		},
		Entry("the answer is no", "n\n"),
		Entry("the answer is something else", "maybe\n"),
		Entry("nothing is typed", ""),
	)

	DescribeTable("is refused without a prompt when the input is not a terminal",
		func(in func() io.Reader) {
			err := confirmModuleCodeRuns(util.IOStreams{In: in(), Out: out, ErrOut: out}, remote, "")
			Expect(err).To(MatchError(ContainSubstring("no terminal to ask at, pass --yes")))
			Expect(out.String()).NotTo(ContainSubstring("(y/n)"))
		},
		Entry("a pipe that says yes", func() io.Reader { return strings.NewReader("y\n") }),
		Entry("a pipe that never writes: nothing is read from it", func() io.Reader {
			read, write, err := os.Pipe()
			Expect(err).NotTo(HaveOccurred())
			DeferCleanup(func() { _ = read.Close(); _ = write.Close() })
			return read
		}),
		Entry("no input at all", func() io.Reader { return nil }),
	)

	DescribeTable("goes ahead for a remote module once agreed to",
		func(answer string, terminal, yes bool) {
			atTerminal(terminal)
			assumeYes = yes
			Expect(confirmModuleCodeRuns(streamsAnswering(answer), remote, "")).To(Succeed())
			Expect(out.String()).To(ContainSubstring(remote))
			Expect(out.String()).To(ContainSubstring("vela def list-module"))
		},
		Entry("y at the prompt", "y\n", true, false),
		Entry("yes at the prompt", "YES\n", true, false),
		Entry("--yes, with no terminal", "", false, true),
	)

	It("says so and does not ask for a module on this machine", func() {
		local := GinkgoT().TempDir()
		Expect(confirmModuleCodeRuns(streamsAnswering(""), local, "")).To(Succeed())
		Expect(out.String()).To(ContainSubstring("Running the Go code of module " + local))
		Expect(out.String()).NotTo(ContainSubstring("(y/n)"))
	})

	DescribeTable("stops each command before it downloads or runs anything",
		func(run func(streams util.IOStreams) error) {
			err := run(streamsAnswering("n\n"))
			Expect(err).To(MatchError(ContainSubstring("was not run")))
			Expect(out.String()).NotTo(ContainSubstring("Loading module"))
		},
		Entry("validate-module", func(streams util.IOStreams) error {
			return validateModule(context.Background(), common.Args{}, streams, remote, "")
		}),
		Entry("apply-module", func(streams util.IOStreams) error {
			return applyModule(context.Background(), common.Args{}, streams, remote, applyModuleOptions{dryRun: true})
		}),
		Entry("gen-module", func(streams util.IOStreams) error {
			return genModule(context.Background(), streams, remote, genModuleOptions{})
		}),
	)
})
