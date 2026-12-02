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
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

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
