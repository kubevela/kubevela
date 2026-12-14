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

package config

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/pflag"

	"github.com/oam-dev/kubevela/pkg/oam"
)

var _ = Describe("Definition pin and auto-update flags", func() {
	BeforeEach(func() {
		legacy, crate, auto, ns := oam.LegacyDefinitionRevisionPins, oam.AllowCrateRevisionPins,
			oam.ApplicationDefaultAutoUpdate, oam.SystemDefinitionNamespace
		DeferCleanup(func() {
			oam.LegacyDefinitionRevisionPins, oam.AllowCrateRevisionPins = legacy, crate
			oam.ApplicationDefaultAutoUpdate, oam.SystemDefinitionNamespace = auto, ns
		})
	})

	It("are off by default", func() {
		o := NewOAMConfig()
		Expect(o.LegacyDefinitionRevisionPins).To(BeFalse())
		Expect(o.AllowCrateRevisionPins).To(BeFalse())
		Expect(NewApplicationConfig().DefaultAutoUpdate).To(BeFalse())
	})

	It("reach the oam globals after parsing", func() {
		o, a := NewOAMConfig(), NewApplicationConfig()
		fs := pflag.NewFlagSet("test", pflag.ContinueOnError)
		o.AddFlags(fs)
		a.AddFlags(fs)
		Expect(fs.Parse([]string{
			"--legacy-definition-revision-pins=true",
			"--allow-crate-revision-pins=true",
			"--application-default-auto-update=true",
		})).To(Succeed())

		o.SyncToOAMGlobals()
		a.SyncToApplicationGlobals()
		Expect(oam.LegacyDefinitionRevisionPins).To(BeTrue())
		Expect(oam.AllowCrateRevisionPins).To(BeTrue())
		Expect(oam.ApplicationDefaultAutoUpdate).To(BeTrue())
	})

	It("marks the legacy flag deprecated", func() {
		fs := pflag.NewFlagSet("test", pflag.ContinueOnError)
		NewOAMConfig().AddFlags(fs)
		Expect(fs.Lookup("legacy-definition-revision-pins").Deprecated).To(ContainSubstring("will be removed"))
	})
})
