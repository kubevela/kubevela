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
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/oam-dev/kubevela/cmd/core/app/config"
	"github.com/oam-dev/kubevela/pkg/utils/common"
	"github.com/oam-dev/kubevela/pkg/utils/servingcert"
	webhookcerts "github.com/oam-dev/kubevela/pkg/webhook/certs"
)

const testWebhookConfigName = "kubevela-vela-core-admission"

var _ = Describe("webhookTLSOptions", func() {
	valid := func() *config.WebhookConfig {
		cfg := config.NewWebhookConfig()
		cfg.TLSSecret = "vela-system/" + testWebhookConfigName
		cfg.ConfigurationName = testWebhookConfigName
		cfg.FailurePolicy = "Fail"
		cfg.ConversionCRDs = []string{"applications.core.oam.dev"}
		return cfg
	}

	It("turns the flags into Ensure options", func() {
		opts, err := webhookTLSOptions(valid())
		Expect(err).NotTo(HaveOccurred())
		Expect(opts).To(Equal(webhookcerts.Options{
			SecretNamespace:   "vela-system",
			SecretName:        testWebhookConfigName,
			ConfigurationName: testWebhookConfigName,
			FailurePolicy:     admissionregistrationv1.Fail,
			ConversionCRDs:    []string{"applications.core.oam.dev"},
		}))
	})

	DescribeTable("rejects bad flags", func(mutate func(*config.WebhookConfig)) {
		cfg := valid()
		mutate(cfg)
		_, err := webhookTLSOptions(cfg)
		Expect(err).To(HaveOccurred())
	},
		Entry("secret without a namespace", func(c *config.WebhookConfig) { c.TLSSecret = testWebhookConfigName }),
		Entry("no webhook configuration", func(c *config.WebhookConfig) { c.ConfigurationName = "" }),
		Entry("unknown failure policy", func(c *config.WebhookConfig) { c.FailurePolicy = "Sometimes" }),
	)
})

var _ = Describe("webhook serving cert", func() {
	var (
		ctx     context.Context
		c       ctrlclient.Client
		opts    webhookcerts.Options
		certDir string
	)

	BeforeEach(func() {
		ctx = context.Background()
		c = fake.NewClientBuilder().WithScheme(common.Scheme).WithObjects(&admissionregistrationv1.ValidatingWebhookConfiguration{
			ObjectMeta: metav1.ObjectMeta{Name: testWebhookConfigName},
			Webhooks: []admissionregistrationv1.ValidatingWebhook{{
				Name:          "validating.core.oam.dev.v1beta1.applications",
				FailurePolicy: ptr.To(admissionregistrationv1.Ignore),
				ClientConfig: admissionregistrationv1.WebhookClientConfig{
					Service: &admissionregistrationv1.ServiceReference{Namespace: "vela-system", Name: "vela-core-webhook"},
				},
			}},
		}).Build()
		opts = webhookcerts.Options{
			SecretNamespace:   "vela-system",
			SecretName:        testWebhookConfigName,
			ConfigurationName: testWebhookConfigName,
			FailurePolicy:     admissionregistrationv1.Fail,
		}
		certDir = filepath.Join(GinkgoT().TempDir(), "serving-certs")
	})

	getWebhook := func() admissionregistrationv1.ValidatingWebhook {
		v := &admissionregistrationv1.ValidatingWebhookConfiguration{}
		Expect(c.Get(ctx, ctrlclient.ObjectKey{Name: testWebhookConfigName}, v)).To(Succeed())
		return v.Webhooks[0]
	}

	It("writes the serving cert to the cert dir, signed by the CA the webhooks trust", func() {
		Expect(ensureWebhookTLS(ctx, c, opts, certDir, false)).To(Succeed())

		crt, err := os.ReadFile(filepath.Join(certDir, servingcert.CertKey))
		Expect(err).NotTo(HaveOccurred())
		key, err := os.ReadFile(filepath.Join(certDir, servingcert.KeyKey))
		Expect(err).NotTo(HaveOccurred())
		Expect(servingcert.Check(map[string][]byte{
			servingcert.CAKey: getWebhook().ClientConfig.CABundle, servingcert.CertKey: crt, servingcert.KeyKey: key,
		}, []string{"vela-core-webhook.vela-system.svc"}, time.Now())).To(Succeed())
		Expect(*getWebhook().FailurePolicy).To(Equal(admissionregistrationv1.Ignore), "not until asked")
	})

	It("sets failurePolicy only once the webhook server is serving", func() {
		orig := startupRetryInterval
		startupRetryInterval = 5 * time.Millisecond
		DeferCleanup(func() { startupRetryInterval = orig })
		var serving atomic.Bool
		ctx, cancel := context.WithCancel(ctx)
		DeferCleanup(cancel)
		go resyncWebhookTLS(ctx, c, opts, certDir, serving.Load)

		Eventually(func() []byte { return getWebhook().ClientConfig.CABundle }).ShouldNot(BeEmpty())
		Consistently(func() admissionregistrationv1.FailurePolicyType { return *getWebhook().FailurePolicy }, 50*time.Millisecond).
			Should(Equal(admissionregistrationv1.Ignore))
		serving.Store(true)
		Eventually(func() admissionregistrationv1.FailurePolicyType { return *getWebhook().FailurePolicy }).
			Should(Equal(admissionregistrationv1.Fail))
	})
})

var _ = Describe("parseNamespacedName", func() {
	It("splits <namespace>/<name>", func() {
		namespace, name, err := parseNamespacedName("some-flag", "vela-system/my-secret")
		Expect(err).NotTo(HaveOccurred())
		Expect(namespace).To(Equal("vela-system"))
		Expect(name).To(Equal("my-secret"))
	})

	DescribeTable("rejects malformed references", func(ref string) {
		_, _, err := parseNamespacedName("some-flag", ref)
		Expect(err).To(MatchError(ContainSubstring("--some-flag")))
	},
		Entry("no namespace", "my-secret"),
		Entry("empty namespace", "/my-secret"),
		Entry("empty name", "vela-system/"),
		Entry("empty", ""),
		Entry("extra segment", "vela-system/my-secret/extra"),
	)
})

var _ = Describe("retryStartup", func() {
	BeforeEach(func() {
		orig := startupRetryInterval
		startupRetryInterval = time.Millisecond
		DeferCleanup(func() { startupRetryInterval = orig })
	})

	It("retries until fn succeeds", func() {
		calls := 0
		Expect(retryStartup(context.Background(), "test", func(context.Context) error {
			calls++
			if calls < 3 {
				return errors.New("webhook configuration not found yet")
			}
			return nil
		})).To(Succeed())
		Expect(calls).To(Equal(3))
	})

	It("returns the last error after the timeout", func() {
		orig := startupRetryTimeout
		startupRetryTimeout = 20 * time.Millisecond
		DeferCleanup(func() { startupRetryTimeout = orig })

		Expect(retryStartup(context.Background(), "test", func(context.Context) error { return errors.New("never") })).
			To(MatchError("never"))
	})
})
