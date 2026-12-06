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
	"os"
	"path/filepath"
	"sync/atomic"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/pflag"
	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	featuregatetesting "k8s.io/component-base/featuregate/testing"
	"k8s.io/utils/ptr"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/oam-dev/kubevela/pkg/features"
	"github.com/oam-dev/kubevela/pkg/utils/common"
	"github.com/oam-dev/kubevela/pkg/utils/servingcert"
	webhookcerts "github.com/oam-dev/kubevela/pkg/webhook/certs"
)

const testWebhookConfigName = "kubevela-vela-core-cluster-core-admission"

var _ = Describe("SpokeCluster webhook TLS flags", func() {
	valid := func() *options {
		o := defaultOptions()
		fs := pflag.NewFlagSet("test", pflag.ContinueOnError)
		addFlags(fs, o)
		Expect(fs.Parse([]string{
			"--use-webhook",
			"--webhook-tls-secret=vela-system/" + testWebhookConfigName,
			"--webhook-configuration=" + testWebhookConfigName,
			"--webhook-failure-policy=Fail",
		})).To(Succeed())
		return o
	}

	It("turns the flags into Ensure options", func() {
		opts, err := webhookTLSOptions(valid())
		Expect(err).NotTo(HaveOccurred())
		Expect(opts).To(Equal(webhookcerts.Options{
			SecretNamespace:   "vela-system",
			SecretName:        testWebhookConfigName,
			ConfigurationName: testWebhookConfigName,
			FailurePolicy:     admissionregistrationv1.Fail,
		}))
	})

	DescribeTable("rejects bad flags", func(mutate func(*options)) {
		o := valid()
		mutate(o)
		_, err := webhookTLSOptions(o)
		Expect(err).To(HaveOccurred())
	},
		Entry("secret without a namespace", func(o *options) { o.webhookTLSSecret = testWebhookConfigName }),
		Entry("secret with two slashes", func(o *options) { o.webhookTLSSecret = "a/b/c" }),
		Entry("no webhook configuration", func(o *options) { o.webhookConfiguration = "" }),
		Entry("unknown failure policy", func(o *options) { o.webhookFailurePolicy = "Sometimes" }),
	)

	It("manages the cert only when the webhooks are served and a Secret is named", func() {
		featuregatetesting.SetFeatureGateDuringTest(GinkgoT(), utilfeature.DefaultFeatureGate, features.EnableClusterInfrastructure, true)
		o := valid()
		Expect(webhookCertsManaged(o)).To(BeTrue())
		o.useWebhook = false
		Expect(webhookCertsManaged(o)).To(BeFalse())
		o = valid()
		o.webhookTLSSecret = ""
		Expect(webhookCertsManaged(o)).To(BeFalse())
		featuregatetesting.SetFeatureGateDuringTest(GinkgoT(), utilfeature.DefaultFeatureGate, features.EnableClusterInfrastructure, false)
		Expect(webhookCertsManaged(valid())).To(BeFalse())
	})
})

var _ = Describe("SpokeCluster webhook serving cert", func() {
	var (
		ctx     context.Context
		c       ctrlclient.Client
		opts    webhookcerts.Options
		certDir string
	)

	BeforeEach(func() {
		ctx = context.Background()
		svc := &admissionregistrationv1.ServiceReference{Namespace: "vela-system", Name: "kubevela-vela-core-cluster-core-webhook"}
		c = fake.NewClientBuilder().WithScheme(common.Scheme).WithObjects(
			&admissionregistrationv1.ValidatingWebhookConfiguration{
				ObjectMeta: metav1.ObjectMeta{Name: testWebhookConfigName},
				Webhooks: []admissionregistrationv1.ValidatingWebhook{{
					Name:          "validating.core.oam.dev.v1beta1.spokeclusters",
					FailurePolicy: ptr.To(admissionregistrationv1.Ignore),
					ClientConfig:  admissionregistrationv1.WebhookClientConfig{Service: svc},
				}},
			},
			&admissionregistrationv1.MutatingWebhookConfiguration{
				ObjectMeta: metav1.ObjectMeta{Name: testWebhookConfigName},
				Webhooks: []admissionregistrationv1.MutatingWebhook{{
					Name:          "mutating.core.oam.dev.v1beta1.spokeclusters",
					FailurePolicy: ptr.To(admissionregistrationv1.Ignore),
					ClientConfig:  admissionregistrationv1.WebhookClientConfig{Service: svc},
				}},
			},
		).Build()
		opts = webhookcerts.Options{
			SecretNamespace:   "vela-system",
			SecretName:        testWebhookConfigName,
			ConfigurationName: testWebhookConfigName,
			FailurePolicy:     admissionregistrationv1.Fail,
		}
		certDir = filepath.Join(GinkgoT().TempDir(), "serving-certs")
	})

	validating := func() admissionregistrationv1.ValidatingWebhook {
		v := &admissionregistrationv1.ValidatingWebhookConfiguration{}
		Expect(c.Get(ctx, ctrlclient.ObjectKey{Name: testWebhookConfigName}, v)).To(Succeed())
		return v.Webhooks[0]
	}
	mutating := func() admissionregistrationv1.MutatingWebhook {
		m := &admissionregistrationv1.MutatingWebhookConfiguration{}
		Expect(c.Get(ctx, ctrlclient.ObjectKey{Name: testWebhookConfigName}, m)).To(Succeed())
		return m.Webhooks[0]
	}

	It("writes a cert for the cluster-core webhook Service that both configurations trust", func() {
		Expect(setupWebhookTLS(ctx, c, opts, certDir)).To(Succeed())
		Expect(certFilesExist(certDir)).To(BeTrue())

		crt, err := os.ReadFile(filepath.Join(certDir, servingcert.CertKey))
		Expect(err).NotTo(HaveOccurred())
		key, err := os.ReadFile(filepath.Join(certDir, servingcert.KeyKey))
		Expect(err).NotTo(HaveOccurred())
		for _, ca := range [][]byte{validating().ClientConfig.CABundle, mutating().ClientConfig.CABundle} {
			Expect(servingcert.Check(map[string][]byte{
				servingcert.CAKey: ca, servingcert.CertKey: crt, servingcert.KeyKey: key,
			}, []string{"kubevela-vela-core-cluster-core-webhook.vela-system.svc"}, time.Now())).To(Succeed())
		}
		Expect(*validating().FailurePolicy).To(Equal(admissionregistrationv1.Ignore), "not until the server serves")
	})

	It("sets failurePolicy only once the webhook server is serving", func() {
		orig := webhookCertStartupRetry
		webhookCertStartupRetry = 5 * time.Millisecond
		DeferCleanup(func() { webhookCertStartupRetry = orig })
		var serving atomic.Bool
		ctx, cancel := context.WithCancel(ctx)
		DeferCleanup(cancel)
		go resyncWebhookTLS(ctx, c, opts, certDir, serving.Load)

		Eventually(func() []byte { return validating().ClientConfig.CABundle }).ShouldNot(BeEmpty())
		Consistently(func() admissionregistrationv1.FailurePolicyType { return *validating().FailurePolicy }, 50*time.Millisecond).
			Should(Equal(admissionregistrationv1.Ignore))
		serving.Store(true)
		Eventually(func() admissionregistrationv1.FailurePolicyType { return *validating().FailurePolicy }).
			Should(Equal(admissionregistrationv1.Fail))
		Eventually(func() admissionregistrationv1.FailurePolicyType { return *mutating().FailurePolicy }).
			Should(Equal(admissionregistrationv1.Fail))
	})

	It("gives up after the startup timeout when the configurations are missing", func() {
		origRetry, origTimeout := webhookCertStartupRetry, webhookCertStartupTimeout
		webhookCertStartupRetry, webhookCertStartupTimeout = time.Millisecond, 20*time.Millisecond
		DeferCleanup(func() { webhookCertStartupRetry, webhookCertStartupTimeout = origRetry, origTimeout })
		opts.ConfigurationName = "missing"
		Expect(setupWebhookTLS(ctx, c, opts, certDir)).To(MatchError(ContainSubstring("no webhook with a service")))
	})
})
