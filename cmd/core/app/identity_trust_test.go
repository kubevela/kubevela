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
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"helm.sh/helm/v3/pkg/chart/loader"
	"helm.sh/helm/v3/pkg/chartutil"
	"helm.sh/helm/v3/pkg/engine"

	"github.com/oam-dev/kubevela/cmd/core/app/config"
	"github.com/oam-dev/kubevela/pkg/auth"
)

// renderChart renders the vela-core chart with values.
func renderChart(values map[string]interface{}) error {
	_, err := renderedChart(values)
	return err
}

// renderedChart renders the vela-core chart with values and returns the manifest of the
// controller template.
func renderedChart(values map[string]interface{}) (string, error) {
	chart, err := loader.Load("../../../charts/vela-core")
	Expect(err).NotTo(HaveOccurred())
	vals, err := chartutil.ToRenderValues(chart, values,
		chartutil.ReleaseOptions{Name: "kubevela", Namespace: "vela-system", IsInstall: true}, chartutil.DefaultCapabilities)
	Expect(err).NotTo(HaveOccurred())
	rendered, err := engine.Render(chart, vals)
	return rendered["vela-core/templates/kubevela-controller.yaml"], err
}

var _ = Describe("Authentication needs the webhook that stamps identities", func() {
	// webhook is the webhook configuration of a controller the chart deploys with
	// authentication on.
	webhook := func(change func(*config.WebhookConfig)) *config.WebhookConfig {
		c := &config.WebhookConfig{UseWebhook: true, ConfigurationName: "kubevela-vela-core-admission", FailurePolicy: "Fail"}
		if change != nil {
			change(c)
		}
		return c
	}

	DescribeTable("at controller start",
		func(authenticate, workerShard bool, change func(*config.WebhookConfig), refusal string) {
			err := checkAuthentication(authenticate, workerShard, webhook(change))
			if refusal == "" {
				Expect(err).NotTo(HaveOccurred())
				return
			}
			Expect(err).To(MatchError(ContainSubstring(refusal)))
			Expect(err).To(MatchError(ContainSubstring("AuthenticateApplication")))
		},
		Entry("authentication on, as the chart deploys it", true, false, nil, ""),
		Entry("authentication on, webhook off", true, false, func(c *config.WebhookConfig) { c.UseWebhook = false }, "--use-webhook"),
		Entry("authentication on, webhook off, in a worker shard, which serves no webhook", true, true,
			func(c *config.WebhookConfig) { c.UseWebhook = false }, ""),
		Entry("authentication on, in a worker shard", true, true, nil, ""),
		Entry("authentication on, the registration of the webhook not named", true, false,
			func(c *config.WebhookConfig) { c.ConfigurationName = "" }, "--webhook-configuration"),
		Entry("authentication on, the registration not named, in a worker shard, which reads the same identities", true, true,
			func(c *config.WebhookConfig) { c.UseWebhook, c.ConfigurationName = false, "" }, "--webhook-configuration"),
		Entry("authentication on, the webhook letting Applications in when it cannot be reached", true, false,
			func(c *config.WebhookConfig) { c.FailurePolicy = "Ignore" }, "--webhook-failure-policy=Ignore"),
		Entry("authentication on, no failure policy for vela-core to set", true, false,
			func(c *config.WebhookConfig) { c.FailurePolicy = "" }, ""),
		Entry("authentication off, webhook off", false, false,
			func(c *config.WebhookConfig) { c.UseWebhook, c.ConfigurationName, c.FailurePolicy = false, "", "" }, ""),
		Entry("authentication off, the webhook letting requests in when it cannot be reached", false, false,
			func(c *config.WebhookConfig) { c.FailurePolicy = "Ignore" }, ""),
	)

	Describe("at controller start, with a group pattern groups cannot be matched against", func() {
		BeforeEach(func() {
			pattern := auth.AuthenticationGroupPattern
			auth.AuthenticationGroupPattern = "kubevela:("
			DeferCleanup(func() { auth.AuthenticationGroupPattern = pattern })
		})

		It("refuses authentication", func() {
			Expect(checkAuthentication(true, false, webhook(nil))).To(MatchError(ContainSubstring("--authentication-group-pattern")))
		})

		It("starts without authentication, which does not read the pattern", func() {
			Expect(checkAuthentication(false, false, webhook(nil))).To(Succeed())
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

		DescribeTable("names the webhook registration for the controller to watch, and lets it repair the entry",
			func(admissionWebhooks map[string]interface{}, failurePolicyFlags int) {
				manifest, err := renderedChart(map[string]interface{}{
					"authentication":    map[string]interface{}{"enabled": true},
					"admissionWebhooks": admissionWebhooks,
				})
				Expect(err).NotTo(HaveOccurred())
				Expect(strings.Count(manifest, `--webhook-configuration=kubevela-vela-core-admission`)).To(Equal(1))
				Expect(strings.Count(manifest, `--webhook-failure-policy=`)).To(Equal(failurePolicyFlags))
				Expect(manifest).To(MatchRegexp(`resources: \["mutatingwebhookconfigurations"[^\n]*\n\s+resourceNames: \["kubevela-vela-core-admission"\]\n\s+verbs: \["update"`))
			},
			Entry("with the serving cert vela-core makes, where vela-core also sets the failure policy", map[string]interface{}{}, 1),
			Entry("with a serving cert from cert-manager", map[string]interface{}{"certManager": map[string]interface{}{"enabled": true}}, 0),
			Entry("with a serving cert the operator supplies", map[string]interface{}{"patch": map[string]interface{}{"enabled": false}}, 0),
		)

		It("refuses authentication with a failure policy that lets Applications in when the webhook cannot be reached", func() {
			err := renderChart(map[string]interface{}{
				"authentication":    map[string]interface{}{"enabled": true},
				"admissionWebhooks": map[string]interface{}{"failurePolicy": "Ignore"},
			})
			Expect(err).To(MatchError(ContainSubstring("authentication.enabled does not go with admissionWebhooks.failurePolicy=Ignore")))
		})

		It("renders that failure policy while authentication is off", func() {
			Expect(renderChart(map[string]interface{}{"admissionWebhooks": map[string]interface{}{"failurePolicy": "Ignore"}})).To(Succeed())
		})

		It("renders without admission webhooks while authentication is off", func() {
			Expect(renderChart(map[string]interface{}{"admissionWebhooks": map[string]interface{}{"enabled": false}})).To(Succeed())
		})
	})
})
