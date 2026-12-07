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

package app

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"helm.sh/helm/v3/pkg/chart/loader"
	"helm.sh/helm/v3/pkg/chartutil"
	"helm.sh/helm/v3/pkg/engine"

	"github.com/oam-dev/kubevela/pkg/auth"
)

// renderChart renders the vela-core chart with values.
func renderChart(values map[string]interface{}) error {
	chart, err := loader.Load("../../../charts/vela-core")
	Expect(err).NotTo(HaveOccurred())
	vals, err := chartutil.ToRenderValues(chart, values,
		chartutil.ReleaseOptions{Name: "kubevela", Namespace: "vela-system", IsInstall: true}, chartutil.DefaultCapabilities)
	Expect(err).NotTo(HaveOccurred())
	_, err = engine.Render(chart, vals)
	return err
}

var _ = Describe("Authentication needs the webhook that stamps identities", func() {
	DescribeTable("at controller start",
		func(authenticate, useWebhook, workerShard, starts bool) {
			err := checkAuthentication(authenticate, useWebhook, workerShard)
			if starts {
				Expect(err).NotTo(HaveOccurred())
				return
			}
			Expect(err).To(MatchError(ContainSubstring("--use-webhook")))
			Expect(err).To(MatchError(ContainSubstring("AuthenticateApplication")))
		},
		Entry("authentication off, webhook off", false, false, false, true),
		Entry("authentication off, webhook on", false, true, false, true),
		Entry("authentication on, webhook on", true, true, false, true),
		Entry("authentication on, webhook off", true, false, false, false),
		Entry("authentication on, webhook off, in a worker shard, which serves no webhook", true, false, true, true),
		Entry("authentication on, webhook on, in a worker shard", true, true, true, true),
	)

	Describe("at controller start, with a group pattern groups cannot be matched against", func() {
		BeforeEach(func() {
			pattern := auth.AuthenticationGroupPattern
			auth.AuthenticationGroupPattern = "kubevela:("
			DeferCleanup(func() { auth.AuthenticationGroupPattern = pattern })
		})

		It("refuses authentication", func() {
			Expect(checkAuthentication(true, true, false)).To(MatchError(ContainSubstring("--authentication-group-pattern")))
		})

		It("starts without authentication, which does not read the pattern", func() {
			Expect(checkAuthentication(false, true, false)).To(Succeed())
		})
	})

	Describe("in the chart", func() {
		It("refuses authentication without admission webhooks", func() {
			err := renderChart(map[string]interface{}{
				"authentication":    map[string]interface{}{"enabled": true},
				"admissionWebhooks": map[string]interface{}{"enabled": false},
			})
			Expect(err).To(MatchError(ContainSubstring("authentication.enabled needs admissionWebhooks.enabled")))
		})

		It("renders authentication with admission webhooks", func() {
			Expect(renderChart(map[string]interface{}{"authentication": map[string]interface{}{"enabled": true}})).To(Succeed())
		})

		It("renders without admission webhooks while authentication is off", func() {
			Expect(renderChart(map[string]interface{}{"admissionWebhooks": map[string]interface{}{"enabled": false}})).To(Succeed())
		})
	})
})
