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
	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	"sigs.k8s.io/yaml"

	"github.com/oam-dev/kubevela/cmd/core/app/config"
	"github.com/oam-dev/kubevela/pkg/auth"
)

// render renders the vela-core chart with values, as a tool without access to the cluster
// renders it, and returns the manifests by template name.
func render(values map[string]interface{}) (map[string]string, error) {
	return renderFor(values, chartutil.DefaultCapabilities.APIVersions)
}

// renderFor is render for a cluster that serves apiVersions.
func renderFor(values map[string]interface{}, apiVersions chartutil.VersionSet) (map[string]string, error) {
	chart, err := loader.Load("../../../charts/vela-core")
	Expect(err).NotTo(HaveOccurred())
	capabilities := *chartutil.DefaultCapabilities
	capabilities.APIVersions = apiVersions
	vals, err := chartutil.ToRenderValues(chart, values,
		chartutil.ReleaseOptions{Name: "kubevela", Namespace: "vela-system", IsInstall: true}, &capabilities)
	Expect(err).NotTo(HaveOccurred())
	return engine.Render(chart, vals)
}

// renderChart renders the vela-core chart with values.
func renderChart(values map[string]interface{}) error {
	_, err := render(values)
	return err
}

// applicationWebhookPolicies renders the vela-core chart with values and returns the failure
// policy of each mutating webhook.
func applicationWebhookPolicies(values map[string]interface{}) (map[string]string, error) {
	rendered, err := render(values)
	if err != nil {
		return nil, err
	}
	configuration := &admissionregistrationv1.MutatingWebhookConfiguration{}
	Expect(yaml.Unmarshal([]byte(rendered["vela-core/templates/admission-webhooks/mutatingWebhookConfiguration.yaml"]), configuration)).To(Succeed())
	policies := map[string]string{}
	for _, hook := range configuration.Webhooks {
		Expect(hook.FailurePolicy).NotTo(BeNil(), hook.Name)
		policies[hook.Name] = string(*hook.FailurePolicy)
	}
	return policies, nil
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
		Entry("authentication on, no name of the webhook registration (cert-manager)", true, false,
			func(c *config.WebhookConfig) { c.ConfigurationName, c.FailurePolicy = "", "" }, ""),
		Entry("authentication on, the webhook letting Applications in when it cannot be reached", true, false,
			func(c *config.WebhookConfig) { c.FailurePolicy = "Ignore" }, "--webhook-failure-policy=Ignore"),
		Entry("authentication on, failure policy Ignore, in a worker shard, which sets no failure policy", true, true,
			func(c *config.WebhookConfig) { c.UseWebhook, c.FailurePolicy = false, "Ignore" }, ""),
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

		DescribeTable("renders the webhook for Applications with failure policy Fail from the start",
			func(admissionWebhooks map[string]interface{}) {
				policies, err := applicationWebhookPolicies(map[string]interface{}{
					"authentication":    map[string]interface{}{"enabled": true},
					"admissionWebhooks": admissionWebhooks,
				})
				Expect(err).NotTo(HaveOccurred())
				Expect(policies).To(HaveKeyWithValue("mutating.core.oam.dev.v1beta1.applications", "Fail"))
			},
			Entry("with the serving cert vela-core makes, rendered without the cluster as GitOps tools render it", map[string]interface{}{}),
			Entry("with a serving cert from cert-manager", map[string]interface{}{"certManager": map[string]interface{}{"enabled": true}}),
			Entry("with a serving cert the operator supplies", map[string]interface{}{"patch": map[string]interface{}{"enabled": false}}),
		)

		It("leaves the other webhooks, and the webhook for Applications without authentication, as they were", func() {
			policies, err := applicationWebhookPolicies(map[string]interface{}{"authentication": map[string]interface{}{"enabled": true}})
			Expect(err).NotTo(HaveOccurred())
			Expect(policies).To(HaveKeyWithValue("mutating.core.oam-dev.v1beta1.componentdefinitions", "Ignore"),
				"vela-core sets it once its webhook server serves")

			policies, err = applicationWebhookPolicies(nil)
			Expect(err).NotTo(HaveOccurred())
			Expect(policies).To(HaveKeyWithValue("mutating.core.oam.dev.v1beta1.applications", "Ignore"))
		})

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
