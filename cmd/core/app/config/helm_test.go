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
	"context"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/pflag"

	"github.com/oam-dev/kubevela/pkg/cue/cuex/providers/helm"
)

var _ = Describe("HelmConfig chart download cap", func() {
	It("defaults to the Helm provider's default", func() {
		Expect(NewHelmConfig().ChartMaxBytes).To(Equal(helm.DefaultChartMaxBytes))
	})

	It("passes --helm-chart-max-bytes to the Helm provider", func() {
		DeferCleanup(helm.InitChartFetch, helm.ChartMaxBytes())
		c := NewHelmConfig()
		fs := pflag.NewFlagSet("test", pflag.ContinueOnError)
		c.AddFlags(fs)

		Expect(fs.Parse([]string{"--helm-chart-max-bytes=4096"})).To(Succeed())
		c.SyncToHelmGlobals(context.Background())
		Expect(helm.ChartMaxBytes()).To(Equal(int64(4096)))
	})
})
