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

package application

import (
	"context"
	"fmt"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	"k8s.io/client-go/rest"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	"sigs.k8s.io/controller-runtime/pkg/webhook"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/auth"
	"github.com/oam-dev/kubevela/pkg/features"
	"github.com/oam-dev/kubevela/pkg/oam"
)

// The specs here send real requests, as different users, to an API server that calls the
// mutating handler the way a cluster does: for CREATE and UPDATE of applications, with the
// old and new object the API server built.
var _ = Describe("The identity an Application runs as, through the API server", Ordered, func() {
	const (
		namespace        = "identity-apiserver"
		creator          = "alice"
		creatorGroup     = "kubevela:team-a"
		garbageCollector = "system:serviceaccount:kube-system:generic-garbage-collector"
		otherController  = "system:serviceaccount:backup:agent"
	)

	// as is a client whose requests the API server sees as coming from user.
	as := func(user string, groups ...string) client.Client {
		GinkgoHelper()
		userCfg := rest.CopyConfig(cfg)
		userCfg.Impersonate = rest.ImpersonationConfig{UserName: user, Groups: groups}
		c, err := client.New(userCfg, client.Options{Scheme: testScheme})
		Expect(err).NotTo(HaveOccurred())
		return c
	}

	identity := func(g Gomega, name string) (string, string) {
		app := &v1beta1.Application{}
		g.Expect(k8sClient.Get(ctx, types.NamespacedName{Namespace: namespace, Name: name}, app)).To(Succeed())
		return app.Annotations[oam.AnnotationApplicationUsername], app.Annotations[oam.AnnotationApplicationGroup]
	}

	application := func(name string) *v1beta1.Application {
		return &v1beta1.Application{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
			Spec:       v1beta1.ApplicationSpec{Components: []common.ApplicationComponent{{Name: "web", Type: "worker"}}},
		}
	}

	// created is an Application alice created, once the API server shows her identity on it.
	created := func(name string, change ...func(*v1beta1.Application)) *v1beta1.Application {
		GinkgoHelper()
		app := application(name)
		for _, c := range change {
			c(app)
		}
		Expect(as(creator, creatorGroup).Create(ctx, app)).To(Succeed())
		user, groups := identity(Default, name)
		Expect(user).To(Equal(creator))
		Expect(groups).To(Equal(creatorGroup))
		return app
	}

	BeforeAll(func() {
		gate := map[string]bool{string(features.AuthenticateApplication): utilfeature.DefaultMutableFeatureGate.Enabled(features.AuthenticateApplication)}
		Expect(utilfeature.DefaultMutableFeatureGate.Set(fmt.Sprintf("%s=true", features.AuthenticateApplication))).To(Succeed())
		DeferCleanup(func() { Expect(utilfeature.DefaultMutableFeatureGate.SetFromMap(gate)).To(Succeed()) })
		withUser := auth.AuthenticationWithUser
		auth.AuthenticationWithUser = true
		DeferCleanup(func() { auth.AuthenticationWithUser = withUser })

		ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: namespace, Labels: map[string]string{"identity-spec": "true"}}}
		Expect(k8sClient.Create(ctx, ns)).To(Succeed())

		binding := &rbacv1.ClusterRoleBinding{
			ObjectMeta: metav1.ObjectMeta{Name: "identity-apiserver-spec"},
			RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: "cluster-admin"},
		}
		for _, user := range []string{creator, "bob", "mallory", garbageCollector, otherController} {
			binding.Subjects = append(binding.Subjects, rbacv1.Subject{APIGroup: rbacv1.GroupName, Kind: rbacv1.UserKind, Name: user})
		}
		Expect(k8sClient.Create(ctx, binding)).To(Succeed())
		DeferCleanup(func() { Expect(k8sClient.Delete(ctx, binding)).To(Succeed()) })

		// The rule is the one the chart registers for this handler, held to the spec's namespace.
		install := &envtest.WebhookInstallOptions{MutatingWebhooks: []*admissionregistrationv1.MutatingWebhookConfiguration{{
			ObjectMeta: metav1.ObjectMeta{Name: "identity-apiserver-spec"},
			Webhooks: []admissionregistrationv1.MutatingWebhook{{
				Name:                    "mutating.core.oam.dev.v1beta1.applications",
				ClientConfig:            admissionregistrationv1.WebhookClientConfig{Service: &admissionregistrationv1.ServiceReference{Path: ptr.To("/mutating-core-oam-dev-v1beta1-applications")}},
				FailurePolicy:           ptr.To(admissionregistrationv1.Fail),
				SideEffects:             ptr.To(admissionregistrationv1.SideEffectClassNone),
				AdmissionReviewVersions: []string{"v1"},
				NamespaceSelector:       &metav1.LabelSelector{MatchLabels: ns.Labels},
				Rules: []admissionregistrationv1.RuleWithOperations{{
					Operations: []admissionregistrationv1.OperationType{admissionregistrationv1.Create, admissionregistrationv1.Update},
					Rule: admissionregistrationv1.Rule{
						APIGroups: []string{v1beta1.Group}, APIVersions: []string{v1beta1.Version}, Resources: []string{"applications"},
					},
				}},
			}},
		}}}
		Expect(install.Install(cfg)).To(Succeed())
		DeferCleanup(func() { Expect(install.Cleanup()).To(Succeed()) })

		server := webhook.NewServer(webhook.Options{Host: install.LocalServingHost, Port: install.LocalServingPort, CertDir: install.LocalServingCertDir})
		server.Register("/mutating-core-oam-dev-v1beta1-applications", &webhook.Admission{Handler: &MutatingHandler{Decoder: decoder}})
		serverCtx, stop := context.WithCancel(ctx)
		DeferCleanup(stop)
		go func() {
			defer GinkgoRecover()
			Expect(server.Start(serverCtx)).To(Succeed())
		}()

		// The API server starts calling a webhook a moment after its configuration is written.
		probe := 0
		Eventually(func(g Gomega) {
			probe++
			name := fmt.Sprintf("probe-%d", probe)
			g.Expect(as(creator, creatorGroup).Create(ctx, application(name))).To(Succeed())
			user, _ := identity(g, name)
			g.Expect(user).To(Equal(creator))
		}).WithTimeout(30 * time.Second).WithPolling(500 * time.Millisecond).Should(Succeed())
	})

	It("stays the creator's when the garbage collector drops an owner reference", func() {
		owner := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "owner", Namespace: namespace}}
		Expect(k8sClient.Create(ctx, owner)).To(Succeed())
		app := created("owned", func(app *v1beta1.Application) {
			app.OwnerReferences = []metav1.OwnerReference{{APIVersion: "v1", Kind: "ConfigMap", Name: owner.Name, UID: owner.UID}}
		})

		// The garbage collector drops an owner that is gone with a patch. A custom resource takes
		// no strategic merge patch, so it sends this JSON merge patch: the owners that remain,
		// under the object's UID.
		patch := fmt.Sprintf(`{"metadata":{"ownerReferences":[],"uid":%q}}`, app.UID)
		Expect(as(garbageCollector, "system:serviceaccounts", "system:serviceaccounts:kube-system").
			Patch(ctx, app, client.RawPatch(types.MergePatchType, []byte(patch)))).To(Succeed())

		stored := &v1beta1.Application{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(app), stored)).To(Succeed())
		Expect(stored.OwnerReferences).To(BeEmpty())
		Expect(stored.Annotations).To(HaveKeyWithValue(oam.AnnotationApplicationUsername, creator))
		Expect(stored.Annotations).To(HaveKeyWithValue(oam.AnnotationApplicationGroup, creatorGroup))
	})

	It("stays the creator's when a controller adds and removes a finalizer", func() {
		app := created("finalized")
		controller := as(otherController, "system:serviceaccounts", "system:serviceaccounts:backup")

		Expect(controller.Patch(ctx, app, client.RawPatch(types.MergePatchType, []byte(`{"metadata":{"finalizers":["backup.example/hold"]}}`)))).To(Succeed())
		user, groups := identity(Default, app.Name)
		Expect(user).To(Equal(creator))
		Expect(groups).To(Equal(creatorGroup))

		Expect(controller.Patch(ctx, app, client.RawPatch(types.MergePatchType, []byte(`{"metadata":{"finalizers":null}}`)))).To(Succeed())
		user, _ = identity(Default, app.Name)
		Expect(user).To(Equal(creator))
	})

	It("stays the creator's when another user writes the identity annotations by hand", func() {
		app := created("forged")
		forged := fmt.Sprintf(`{"metadata":{"annotations":{%q:"system:admin",%q:"system:masters"}}}`, oam.AnnotationApplicationUsername, oam.AnnotationApplicationGroup)
		Expect(as("mallory", "kubevela:team-m").Patch(ctx, app, client.RawPatch(types.MergePatchType, []byte(forged)))).To(Succeed())

		user, groups := identity(Default, app.Name)
		Expect(user).To(Equal(creator))
		Expect(groups).To(Equal(creatorGroup))
	})

	// The chart's rule names applications, not applications/status, so the API server does not
	// call the handler for a status write: the identity is out of its reach there.
	It("stays the creator's when the status is written, which the handler is not asked about", func() {
		app := created("reported")
		stored := &v1beta1.Application{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(app), stored)).To(Succeed())
		stored.Status.Phase = common.ApplicationRunning
		Expect(as(otherController, "system:serviceaccounts").Status().Update(ctx, stored)).To(Succeed())

		user, _ := identity(Default, app.Name)
		Expect(user).To(Equal(creator))
	})

	It("becomes the modifier's when the spec changes", func() {
		app := created("respecced")
		Expect(as("bob", "kubevela:team-b").Patch(ctx, app, client.RawPatch(types.MergePatchType, []byte(`{"spec":{"components":[{"name":"api","type":"worker"}]}}`)))).To(Succeed())

		user, groups := identity(Default, app.Name)
		Expect(user).To(Equal("bob"))
		Expect(groups).To(Equal("kubevela:team-b"))
	})
})
