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

package webhookguard

import (
	"context"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

const configurationName = "kubevela-vela-core-admission"

// applicationWebhook is the entry the chart renders for Applications.
func applicationWebhook() admissionregistrationv1.MutatingWebhook {
	return admissionregistrationv1.MutatingWebhook{
		Name: ApplicationWebhookName,
		ClientConfig: admissionregistrationv1.WebhookClientConfig{
			CABundle: []byte("ca-1"),
			Service: &admissionregistrationv1.ServiceReference{Name: "vela-core-webhook", Namespace: "vela-system",
				Path: ptr.To("/mutating-core-oam-dev-v1beta1-applications")},
		},
		FailurePolicy: ptr.To(admissionregistrationv1.Fail),
		Rules: []admissionregistrationv1.RuleWithOperations{{
			Operations: []admissionregistrationv1.OperationType{admissionregistrationv1.Create, admissionregistrationv1.Update},
			Rule: admissionregistrationv1.Rule{APIGroups: []string{"core.oam.dev"}, APIVersions: []string{"v1beta1"},
				Resources: []string{"applications"}},
		}},
		SideEffects:             ptr.To(admissionregistrationv1.SideEffectClassNone),
		AdmissionReviewVersions: []string{"v1beta1", "v1"},
		TimeoutSeconds:          ptr.To(int32(10)),
	}
}

// otherWebhook is another entry of the same configuration, which the guard leaves alone.
func otherWebhook() admissionregistrationv1.MutatingWebhook {
	hook := applicationWebhook()
	hook.Name = "mutating.core.oam-dev.v1beta1.componentdefinitions"
	hook.Rules[0].Resources = []string{"componentdefinitions"}
	return hook
}

var _ = Describe("The guard of the webhook that stamps identities", func() {
	var (
		ctx   context.Context
		cli   client.WithWatch
		guard *Guard
	)

	newClient := func(funcs interceptor.Funcs) client.WithWatch {
		scheme := runtime.NewScheme()
		Expect(admissionregistrationv1.AddToScheme(scheme)).To(Succeed())
		return fake.NewClientBuilder().WithScheme(scheme).WithInterceptorFuncs(funcs).Build()
	}
	install := func(hooks ...admissionregistrationv1.MutatingWebhook) {
		Expect(cli.Create(ctx, &admissionregistrationv1.MutatingWebhookConfiguration{
			ObjectMeta: metav1.ObjectMeta{Name: configurationName}, Webhooks: hooks})).To(Succeed())
	}
	stored := func() *admissionregistrationv1.MutatingWebhookConfiguration {
		configuration := &admissionregistrationv1.MutatingWebhookConfiguration{}
		Expect(cli.Get(ctx, client.ObjectKey{Name: configurationName}, configuration)).To(Succeed())
		return configuration
	}
	// change rewrites the stored configuration as someone other than vela-core would.
	change := func(mutate func(configuration *admissionregistrationv1.MutatingWebhookConfiguration)) {
		configuration := stored()
		mutate(configuration)
		Expect(cli.Update(ctx, configuration)).To(Succeed())
	}
	// entry is the Application webhook as stored, or nil.
	entry := func() *admissionregistrationv1.MutatingWebhook {
		for i, hook := range stored().Webhooks {
			if hook.Name == ApplicationWebhookName {
				return &stored().Webhooks[i]
			}
		}
		return nil
	}

	BeforeEach(func() {
		ctx = context.Background()
		cli = newClient(interceptor.Funcs{})
		guard = New(cli, configurationName)
	})

	It("takes identities as stamped once it has seen the webhook registered for Applications", func() {
		Expect(guard.Enforcing()).To(BeFalse(), "not before it has looked")
		install(applicationWebhook(), otherWebhook())
		guard.Check(ctx)
		Expect(guard.Enforcing()).To(BeTrue())
	})

	It("does not take identities as stamped while the webhook was never registered for Applications", func() {
		install(otherWebhook())
		guard.Check(ctx)
		Expect(guard.Enforcing()).To(BeFalse())
	})

	Describe("after it has seen the webhook registered", func() {
		BeforeEach(func() {
			install(applicationWebhook(), otherWebhook())
			guard.Check(ctx)
			Expect(guard.Enforcing()).To(BeTrue())
		})

		DescribeTable("puts the registration back as it was when a change makes the webhook miss Applications",
			func(mutate func(configuration *admissionregistrationv1.MutatingWebhookConfiguration)) {
				change(mutate)
				guard.Check(ctx)

				Expect(guard.Enforcing()).To(BeTrue())
				restored := entry()
				Expect(restored).NotTo(BeNil())
				want := applicationWebhook()
				Expect(restored.Rules).To(Equal(want.Rules))
				Expect(restored.ClientConfig.Service).To(Equal(want.ClientConfig.Service))
				Expect(restored.ClientConfig.URL).To(BeNil())
				Expect(restored.NamespaceSelector).To(BeNil())
				Expect(restored.ObjectSelector).To(BeNil())
				Expect(restored.MatchConditions).To(BeEmpty())
				Expect(stored().Webhooks).To(HaveLen(2), "the other webhook is kept")
			},
			Entry("the entry for Applications is removed", func(c *admissionregistrationv1.MutatingWebhookConfiguration) {
				c.Webhooks = c.Webhooks[1:]
			}),
			Entry("every entry is removed", func(c *admissionregistrationv1.MutatingWebhookConfiguration) {
				c.Webhooks = []admissionregistrationv1.MutatingWebhook{otherWebhook()}
			}),
			Entry("updates are no longer sent to it", func(c *admissionregistrationv1.MutatingWebhookConfiguration) {
				c.Webhooks[0].Rules[0].Operations = []admissionregistrationv1.OperationType{admissionregistrationv1.Create}
			}),
			Entry("its rules name another resource", func(c *admissionregistrationv1.MutatingWebhookConfiguration) {
				c.Webhooks[0].Rules[0].Resources = []string{"workflows"}
			}),
			Entry("a namespace selector is added", func(c *admissionregistrationv1.MutatingWebhookConfiguration) {
				c.Webhooks[0].NamespaceSelector = &metav1.LabelSelector{MatchLabels: map[string]string{"webhook": "on"}}
			}),
			Entry("an object selector is added", func(c *admissionregistrationv1.MutatingWebhookConfiguration) {
				c.Webhooks[0].ObjectSelector = &metav1.LabelSelector{MatchLabels: map[string]string{"webhook": "on"}}
			}),
			Entry("a match condition is added", func(c *admissionregistrationv1.MutatingWebhookConfiguration) {
				c.Webhooks[0].MatchConditions = []admissionregistrationv1.MatchCondition{{Name: "skip", Expression: "false"}}
			}),
			Entry("it is pointed at another service", func(c *admissionregistrationv1.MutatingWebhookConfiguration) {
				c.Webhooks[0].ClientConfig.Service.Name = "elsewhere"
			}),
			Entry("it is pointed at a URL", func(c *admissionregistrationv1.MutatingWebhookConfiguration) {
				c.Webhooks[0].ClientConfig.Service = nil
				c.Webhooks[0].ClientConfig.URL = ptr.To("https://elsewhere.example/mutate")
			}),
		)

		It("leaves alone what vela-core and the chart keep up to date, and restores with the newest of it", func() {
			change(func(c *admissionregistrationv1.MutatingWebhookConfiguration) {
				c.Webhooks[0].ClientConfig.CABundle = []byte("ca-2")
				c.Webhooks[0].FailurePolicy = ptr.To(admissionregistrationv1.Ignore)
				c.Webhooks[0].TimeoutSeconds = ptr.To(int32(20))
			})
			before := stored().ResourceVersion
			guard.Check(ctx)
			Expect(guard.Enforcing()).To(BeTrue())
			Expect(stored().ResourceVersion).To(Equal(before), "nothing is written")

			change(func(c *admissionregistrationv1.MutatingWebhookConfiguration) { c.Webhooks = c.Webhooks[1:] })
			guard.Check(ctx)
			Expect(entry().ClientConfig.CABundle).To(Equal([]byte("ca-2")))
			Expect(entry().TimeoutSeconds).To(Equal(ptr.To(int32(20))))
		})

		It("stops taking identities as stamped while the registration is gone, and takes them again when it is back", func() {
			Expect(cli.Delete(ctx, stored())).To(Succeed())
			guard.Check(ctx)
			Expect(guard.Enforcing()).To(BeFalse(), "vela-core may not create a webhook configuration")

			install(applicationWebhook(), otherWebhook())
			guard.Check(ctx)
			Expect(guard.Enforcing()).To(BeTrue())
		})

		It("keeps what it last knew when the registration cannot be read", func() {
			failing := newClient(interceptor.Funcs{Get: func(context.Context, client.WithWatch, client.ObjectKey, client.Object, ...client.GetOption) error {
				return apierrors.NewServiceUnavailable("the API server is away")
			}})
			guard.client = failing
			guard.Check(ctx)
			Expect(guard.Enforcing()).To(BeTrue())
		})

		It("puts the registration back when a watch reports the change", func() {
			watchCtx, cancel := context.WithCancel(ctx)
			defer cancel()
			go func() {
				defer GinkgoRecover()
				_ = guard.Start(watchCtx)
			}()
			change(func(c *admissionregistrationv1.MutatingWebhookConfiguration) { c.Webhooks = c.Webhooks[1:] })
			Eventually(entry, 5*time.Second, 20*time.Millisecond).ShouldNot(BeNil())
			Expect(guard.Enforcing()).To(BeTrue())
		})
	})

	It("stops taking identities as stamped when it may not put the registration back", func() {
		refuseUpdates := false
		cli = newClient(interceptor.Funcs{Update: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
			if refuseUpdates {
				return apierrors.NewForbidden(schema.GroupResource{Resource: "mutatingwebhookconfigurations"}, obj.GetName(), nil)
			}
			return c.Update(ctx, obj, opts...)
		}})
		guard = New(cli, configurationName)
		install(applicationWebhook(), otherWebhook())
		guard.Check(ctx)
		Expect(guard.Enforcing()).To(BeTrue())

		change(func(c *admissionregistrationv1.MutatingWebhookConfiguration) { c.Webhooks = c.Webhooks[1:] })
		refuseUpdates = true
		guard.Check(ctx)
		Expect(guard.Enforcing()).To(BeFalse())
	})
})
