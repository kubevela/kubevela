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

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
)

var _ = Describe("ResourceConfig decompressed spec ceiling", func() {
	It("defaults to the built-in ceiling", func() {
		Expect(NewResourceConfig().MaxDecompressedSpecBytes.Value()).To(Equal(v1beta1.DefaultMaxDecompressedSpecBytes))
	})

	It("passes --max-decompressed-spec-bytes to the decoder", func() {
		DeferCleanup(v1beta1.SetMaxDecompressedSpecBytes, v1beta1.DefaultMaxDecompressedSpecBytes)
		c := NewResourceConfig()
		fs := pflag.NewFlagSet("test", pflag.ContinueOnError)
		c.AddFlags(fs)
		Expect(fs.Parse([]string{"--max-decompressed-spec-bytes=128Mi"})).To(Succeed())
		c.SyncToResourceGlobals()
		Expect(v1beta1.MaxDecompressedSpecBytes()).To(Equal(int64(128 << 20)))
		Expect(fs.Lookup("max-decompressed-spec-bytes").DefValue).To(Equal("64Mi"))
	})

	It("refuses a ceiling below the zstd decoder's 8Mi window, or past an int64", func() {
		for _, v := range []string{"1Mi", "8388607", "4M", "99999999999999999999999"} {
			c := NewResourceConfig()
			fs := pflag.NewFlagSet("test", pflag.ContinueOnError)
			c.AddFlags(fs)
			Expect(fs.Parse([]string{"--max-decompressed-spec-bytes=" + v})).To(HaveOccurred(), v)
		}
		c := NewResourceConfig()
		fs := pflag.NewFlagSet("test", pflag.ContinueOnError)
		c.AddFlags(fs)
		Expect(fs.Parse([]string{"--max-decompressed-spec-bytes=8Mi"})).To(Succeed())
		Expect(c.MaxDecompressedSpecBytes.Value()).To(Equal(int64(8 << 20)))
	})

	It("refuses a ceiling that is not positive", func() {
		for _, v := range []string{"0", "-1", "-64Mi"} {
			c := NewResourceConfig()
			fs := pflag.NewFlagSet("test", pflag.ContinueOnError)
			c.AddFlags(fs)
			Expect(fs.Parse([]string{"--max-decompressed-spec-bytes=" + v})).To(MatchError(ContainSubstring("must be positive")), v)
		}
	})
})
