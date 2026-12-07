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
	"slices"
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/watch"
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
		configuration := stored()
		for i, hook := range configuration.Webhooks {
			if hook.Name == ApplicationWebhookName {
				return &configuration.Webhooks[i]
			}
		}
		return nil
	}
	// sendsEveryApplication expects the stored entry to be the one the chart renders, in all
	// that decides which Applications reach the webhook.
	sendsEveryApplication := func() {
		restored := entry()
		Expect(restored).NotTo(BeNil())
		want := applicationWebhook()
		Expect(restored.Rules).To(Equal(want.Rules))
		Expect(restored.ClientConfig.Service).To(Equal(want.ClientConfig.Service))
		Expect(restored.ClientConfig.URL).To(BeNil())
		Expect(restored.NamespaceSelector).To(BeNil())
		Expect(restored.ObjectSelector).To(BeNil())
		Expect(restored.MatchConditions).To(BeEmpty())
		Expect(restored.FailurePolicy).To(Equal(ptr.To(admissionregistrationv1.Fail)))
	}
	removeEntry := func(c *admissionregistrationv1.MutatingWebhookConfiguration) {
		c.Webhooks = slices.DeleteFunc(c.Webhooks, func(hook admissionregistrationv1.MutatingWebhook) bool {
			return hook.Name == ApplicationWebhookName
		})
	}
	// weakenings are changes to the registration that let Applications past the webhook.
	weakenings := []TableEntry{
		Entry("updates are no longer sent to it", func(c *admissionregistrationv1.MutatingWebhookConfiguration) {
			c.Webhooks[0].Rules[0].Operations = []admissionregistrationv1.OperationType{admissionregistrationv1.Create}
		}),
		Entry("its rules name another resource", func(c *admissionregistrationv1.MutatingWebhookConfiguration) {
			c.Webhooks[0].Rules[0].Resources = []string{"workflows"}
		}),
		Entry("its rules cover cluster-scoped objects only", func(c *admissionregistrationv1.MutatingWebhookConfiguration) {
			c.Webhooks[0].Rules[0].Scope = ptr.To(admissionregistrationv1.ClusterScope)
		}),
		Entry("a namespace selector is added", func(c *admissionregistrationv1.MutatingWebhookConfiguration) {
			c.Webhooks[0].NamespaceSelector = &metav1.LabelSelector{MatchLabels: map[string]string{"webhook": "on"}}
		}),
		Entry("an object selector is added", func(c *admissionregistrationv1.MutatingWebhookConfiguration) {
			c.Webhooks[0].ObjectSelector = &metav1.LabelSelector{MatchExpressions: []metav1.LabelSelectorRequirement{
				{Key: "webhook", Operator: metav1.LabelSelectorOpExists}}}
		}),
		Entry("a match condition is added", func(c *admissionregistrationv1.MutatingWebhookConfiguration) {
			c.Webhooks[0].MatchConditions = []admissionregistrationv1.MatchCondition{{Name: "skip", Expression: "false"}}
		}),
		Entry("it is sent to a service in another namespace", func(c *admissionregistrationv1.MutatingWebhookConfiguration) {
			c.Webhooks[0].ClientConfig.Service.Namespace = "elsewhere"
		}),
		Entry("it is sent to another path", func(c *admissionregistrationv1.MutatingWebhookConfiguration) {
			c.Webhooks[0].ClientConfig.Service.Path = ptr.To("/healthz")
		}),
		Entry("it is sent to a URL", func(c *admissionregistrationv1.MutatingWebhookConfiguration) {
			c.Webhooks[0].ClientConfig.Service = nil
			c.Webhooks[0].ClientConfig.URL = ptr.To("https://elsewhere.example/mutate")
		}),
		Entry("it lets an Application in when the webhook cannot be reached", func(c *admissionregistrationv1.MutatingWebhookConfiguration) {
			c.Webhooks[0].FailurePolicy = ptr.To(admissionregistrationv1.Ignore)
		}),
		Entry("its failure policy is taken away", func(c *admissionregistrationv1.MutatingWebhookConfiguration) {
			c.Webhooks[0].FailurePolicy = nil
		}),
	}

	BeforeEach(func() {
		ctx = context.Background()
		cli = newClient(interceptor.Funcs{})
		guard = New(cli, configurationName, "vela-system")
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
		Expect(stored().Webhooks).To(HaveLen(1), "there is no entry it could put back")
	})

	It("takes identities as stamped once a registration that did not exist at first is created", func() {
		guard.Check(ctx)
		Expect(guard.Enforcing()).To(BeFalse())
		install(applicationWebhook(), otherWebhook())
		guard.Check(ctx)
		Expect(guard.Enforcing()).To(BeTrue())
	})

	DescribeTable("repairs a registration that it first sees letting Applications past the webhook",
		func(mutate func(configuration *admissionregistrationv1.MutatingWebhookConfiguration)) {
			configuration := &admissionregistrationv1.MutatingWebhookConfiguration{
				ObjectMeta: metav1.ObjectMeta{Name: configurationName},
				Webhooks:   []admissionregistrationv1.MutatingWebhook{applicationWebhook(), otherWebhook()}}
			mutate(configuration)
			Expect(cli.Create(ctx, configuration)).To(Succeed())

			guard.Check(ctx)

			if configuration.Webhooks[0].ClientConfig.Service == nil || !guard.served(configuration.Webhooks[0].ClientConfig) {
				Expect(guard.Enforcing()).To(BeFalse(), "it has never seen where the webhook is served")
				return
			}
			Expect(guard.Enforcing()).To(BeTrue())
			sendsEveryApplication()
		},
		weakenings,
	)

	Describe("after it has seen the webhook registered", func() {
		BeforeEach(func() {
			install(applicationWebhook(), otherWebhook())
			guard.Check(ctx)
			Expect(guard.Enforcing()).To(BeTrue())
		})

		DescribeTable("repairs the registration when a change lets Applications past the webhook",
			func(mutate func(configuration *admissionregistrationv1.MutatingWebhookConfiguration)) {
				change(mutate)
				guard.Check(ctx)

				Expect(guard.Enforcing()).To(BeTrue())
				sendsEveryApplication()
				Expect(stored().Webhooks).To(HaveLen(2), "the other webhook is kept")
			},
			append(weakenings,
				Entry("the entry for Applications is removed", removeEntry),
			),
		)

		It("leaves alone what vela-core and the chart keep up to date, and puts a removed entry back with the newest of it", func() {
			change(func(c *admissionregistrationv1.MutatingWebhookConfiguration) {
				c.Webhooks[0].ClientConfig.CABundle = []byte("ca-2")
				c.Webhooks[0].ClientConfig.Service.Name = "renamed-webhook"
				c.Webhooks[0].TimeoutSeconds = ptr.To(int32(20))
			})
			before := stored().ResourceVersion
			guard.Check(ctx)
			Expect(guard.Enforcing()).To(BeTrue())
			Expect(stored().ResourceVersion).To(Equal(before), "nothing is written")

			change(removeEntry)
			guard.Check(ctx)
			Expect(entry().ClientConfig.CABundle).To(Equal([]byte("ca-2")))
			Expect(entry().ClientConfig.Service.Name).To(Equal("renamed-webhook"))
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

		It("keeps what it last knew when the registration cannot be read for a moment, and not for long", func() {
			at := time.Now()
			guard.now = func() time.Time { return at }
			guard.Check(ctx) // read just now
			guard.client = newClient(interceptor.Funcs{Get: func(context.Context, client.WithWatch, client.ObjectKey, client.Object, ...client.GetOption) error {
				return apierrors.NewServiceUnavailable("the API server is away")
			}})

			guard.Check(ctx)
			Expect(guard.Enforcing()).To(BeTrue())

			at = at.Add(2 * readGrace)
			guard.Check(ctx)
			Expect(guard.Enforcing()).To(BeFalse(), "an unread registration is an unwatched one")

			guard.client = cli
			guard.Check(ctx)
			Expect(guard.Enforcing()).To(BeTrue())
		})

		It("stops taking identities as stamped when it is not allowed to read the registration", func() {
			guard.client = newClient(interceptor.Funcs{Get: func(_ context.Context, _ client.WithWatch, key client.ObjectKey, _ client.Object, _ ...client.GetOption) error {
				return apierrors.NewForbidden(schema.GroupResource{Resource: "mutatingwebhookconfigurations"}, key.Name, nil)
			}})
			guard.Check(ctx)
			Expect(guard.Enforcing()).To(BeFalse())
		})

		It("stops repairing, and taking identities as stamped, when something undoes the repair again and again", func() {
			at := time.Now()
			guard.now = func() time.Time { return at }
			for i := 0; i < restoreLimit; i++ {
				change(removeEntry)
				guard.Check(ctx)
				Expect(guard.Enforcing()).To(BeTrue(), "repair %d", i+1)
			}
			change(removeEntry)
			guard.Check(ctx)
			Expect(guard.Enforcing()).To(BeFalse())
			Expect(entry()).To(BeNil(), "it is left as the other writer wants it")

			at = at.Add(2 * restoreWindow)
			guard.Check(ctx)
			Expect(guard.Enforcing()).To(BeTrue(), "it repairs again once the window has passed")
			Expect(entry()).NotTo(BeNil())
		})

	})

	It("repairs the registration when a watch reports the change", func() {
		watching := make(chan struct{})
		cli = newClient(interceptor.Funcs{Watch: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) (watch.Interface, error) {
			watcher, err := c.Watch(ctx, list, opts...)
			if err != nil {
				return nil, err
			}
			// The guard checks once right after it starts to watch. Let that check pass
			// before the change, so that only the watch event can lead to the repair.
			return &announced{Interface: watcher, opened: watching}, nil
		}})
		guard = New(cli, configurationName, "vela-system")
		install(applicationWebhook(), otherWebhook())

		watchCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		go func() {
			defer GinkgoRecover()
			_ = guard.Start(watchCtx)
		}()
		Eventually(watching, 5*time.Second).Should(BeClosed())
		Eventually(guard.Enforcing, 5*time.Second, 10*time.Millisecond).Should(BeTrue(), "the check after the watch started")

		change(removeEntry)
		Eventually(entry, 5*time.Second, 20*time.Millisecond).ShouldNot(BeNil())
	})

	It("repairs the registration although another writer got in first", func() {
		conflicts := 0
		cli = newClient(interceptor.Funcs{Update: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
			if conflicts > 0 {
				conflicts--
				return apierrors.NewConflict(schema.GroupResource{Resource: "mutatingwebhookconfigurations"}, obj.GetName(), nil)
			}
			return c.Update(ctx, obj, opts...)
		}})
		guard = New(cli, configurationName, "vela-system")
		install(applicationWebhook(), otherWebhook())
		guard.Check(ctx)

		change(removeEntry)
		conflicts = 1
		guard.Check(ctx)
		Expect(guard.Enforcing()).To(BeTrue())
		Expect(entry()).NotTo(BeNil())
	})

	It("stops taking identities as stamped when it may not repair the registration", func() {
		refuseUpdates := false
		cli = newClient(interceptor.Funcs{Update: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
			if refuseUpdates {
				return apierrors.NewForbidden(schema.GroupResource{Resource: "mutatingwebhookconfigurations"}, obj.GetName(), nil)
			}
			return c.Update(ctx, obj, opts...)
		}})
		guard = New(cli, configurationName, "vela-system")
		install(applicationWebhook(), otherWebhook())
		guard.Check(ctx)
		Expect(guard.Enforcing()).To(BeTrue())

		change(removeEntry)
		refuseUpdates = true
		guard.Check(ctx)
		Expect(guard.Enforcing()).To(BeFalse())
	})
})

// announced is a watch that says when the guard starts to read its events.
type announced struct {
	watch.Interface
	opened chan struct{}
	once   sync.Once
}

func (a *announced) ResultChan() <-chan watch.Event {
	a.once.Do(func() { close(a.opened) })
	return a.Interface.ResultChan()
}
