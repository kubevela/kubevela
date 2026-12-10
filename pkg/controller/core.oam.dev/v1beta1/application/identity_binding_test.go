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

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	"k8s.io/component-base/featuregate"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/auth"
	"github.com/oam-dev/kubevela/pkg/auth/signature"
	"github.com/oam-dev/kubevela/pkg/features"
	"github.com/oam-dev/kubevela/pkg/oam"
)

// A status write decodes the stored Application into the one the reconcile holds, and with it
// the stored signature. The verdict on that signature is kept in memory and holds for every copy,
// so the workflow does not act as an identity whose signature is not bound to the Application
// once the copy has the signature back. The stored Application is not changed.
var _ = Describe("An identity signature that is not bound to the stored Application", func() {
	const namespace = "identity-binding"
	var (
		ctx     = context.Background()
		keyring *signature.Keyring
	)

	BeforeEach(func() {
		for _, gate := range []featuregate.Feature{features.AuthenticateApplication, features.VerifyApplicationIdentity} {
			was := utilfeature.DefaultMutableFeatureGate.Enabled(gate)
			Expect(utilfeature.DefaultMutableFeatureGate.Set(fmt.Sprintf("%s=true", gate))).To(Succeed())
			DeferCleanup(func() {
				Expect(utilfeature.DefaultMutableFeatureGate.Set(fmt.Sprintf("%s=%t", gate, was))).To(Succeed())
			})
		}
		withUser, verify := auth.AuthenticationWithUser, auth.VerifyIdentity
		auth.AuthenticationWithUser = true
		DeferCleanup(func() { auth.AuthenticationWithUser, auth.VerifyIdentity = withUser, verify })

		var err error
		keyring, err = signature.New(k8sClient, "vela-system", true)
		Expect(err).NotTo(HaveOccurred())
		Expect(keyring.Publish(ctx)).To(Succeed())
		auth.VerifyIdentity = func(meta *metav1.ObjectMeta) bool { return keyring.Verify(ctx, meta) }
		Expect(client.IgnoreAlreadyExists(k8sClient.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: namespace}}))).To(Succeed())
	})

	// signed is alice's Application as the webhook stores it at a create, then read back.
	signed := func(name string) *v1beta1.Application {
		app := &v1beta1.Application{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace, Annotations: map[string]string{
				oam.AnnotationApplicationUsername: "alice", oam.AnnotationApplicationGroup: "kubevela:team-a"}},
			Spec: v1beta1.ApplicationSpec{Components: []common.ApplicationComponent{{Name: "web", Type: "worker",
				Properties: &runtime.RawExtension{Raw: []byte(`{"image":"nginx"}`)}}}},
		}
		keyring.Sign(&app.ObjectMeta, &app.Spec, "")
		Expect(k8sClient.Create(ctx, app)).To(Succeed())
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(app), app)).To(Succeed())
		Expect(keyring.VerifyApplication(ctx, app)).To(BeTrue())
		return app
	}
	// changedPastTheWebhook is app with its spec changed by a write the webhook did not stamp.
	changedPastTheWebhook := func(app *v1beta1.Application) *v1beta1.Application {
		app.Spec.Components[0].Properties.Raw = []byte(`{"image":"attacker/miner"}`)
		Expect(k8sClient.Update(ctx, app)).To(Succeed())
		return app
	}
	// reconciled runs a reconcile for app and returns app as stored after it. What the reconcile
	// renders is beside the point here (this suite has no definition of the component type):
	// the identity is decided at its start.
	reconciled := func(app *v1beta1.Application) *v1beta1.Application {
		_, _ = reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(app)})
		got := &v1beta1.Application{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(app), got)).To(Succeed())
		return got
	}
	actsAs := func(app *v1beta1.Application) string {
		identity, ok := auth.ApplicationIdentityFrom(auth.WithApplicationIdentity(ctx, app))
		Expect(ok).To(BeTrue())
		return identity.User.GetName()
	}

	It("is not acted as after a status write decodes the stored signature back into the reconcile's copy", func() {
		app := changedPastTheWebhook(signed("status-write"))
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(app), app)).To(Succeed())
		Expect(auth.CheckIdentityBinding(app)).To(BeTrue())

		app.Status.Phase = "running"
		Expect(k8sClient.Status().Update(ctx, app)).To(Succeed())
		Expect(app.Annotations).To(HaveKey(oam.AnnotationApplicationIdentitySignature), "decoded back from the stored object")
		Expect(actsAs(app)).To(Equal(auth.AuthenticationDefaultUser))
		Expect(auth.GetUserInfoInAnnotation(&app.ObjectMeta).GetName()).To(Equal(auth.AuthenticationDefaultUser))
	})

	It("is left on the stored Application, which runs as the default user while it is not bound", func() {
		app := changedPastTheWebhook(signed("spec-changed"))

		got := reconciled(app)
		Expect(got.Annotations).To(HaveKeyWithValue(oam.AnnotationApplicationIdentitySignature, app.Annotations[oam.AnnotationApplicationIdentitySignature]))
		Expect(got.Annotations).To(HaveKeyWithValue(oam.AnnotationApplicationUsername, "alice"))
		Expect(actsAs(got)).To(Equal(auth.AuthenticationDefaultUser))
	})

	It("is acted as again once a later reconcile finds it bound", func() {
		app := signed("bound-again")
		signedSpec := app.Spec.DeepCopy()
		app = changedPastTheWebhook(app)
		Expect(actsAs(reconciled(app))).To(Equal(auth.AuthenticationDefaultUser))

		// The spec the identity was signed for, back again: the stored signature is bound once more.
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(app), app)).To(Succeed())
		app.Spec = *signedSpec
		Expect(k8sClient.Update(ctx, app)).To(Succeed())
		Expect(actsAs(reconciled(app))).To(Equal("alice"))
	})

	It("is kept on an Application whose spec is the one signed, its metadata changed or not", func() {
		app := signed("bound")
		app.Labels = map[string]string{"team": "a"}
		Expect(k8sClient.Update(ctx, app)).To(Succeed())

		got := reconciled(app)
		Expect(got.Annotations).To(HaveKey(oam.AnnotationApplicationIdentitySignature))
		Expect(keyring.VerifyApplication(ctx, got)).To(BeTrue())
		Expect(actsAs(got)).To(Equal("alice"))
	})

	It("is forgotten once the Application is gone", func() {
		app := &v1beta1.Application{
			ObjectMeta: metav1.ObjectMeta{Name: "gone", Namespace: namespace, UID: "uid-1", Annotations: map[string]string{
				oam.AnnotationApplicationUsername: "alice", oam.AnnotationApplicationGroup: "kubevela:team-a"}},
			Spec: v1beta1.ApplicationSpec{Components: []common.ApplicationComponent{{Name: "web", Type: "worker"}}},
		}
		keyring.Sign(&app.ObjectMeta, &app.Spec, "uid-0")
		Expect(auth.CheckIdentityBinding(app)).To(BeTrue())
		Expect(actsAs(app)).To(Equal(auth.AuthenticationDefaultUser))

		_, err := reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(app)})
		Expect(err).NotTo(HaveOccurred())
		// The signature verifies on the metadata alone; only the verdict on its binding refused it.
		Expect(actsAs(app)).To(Equal("alice"))
	})
})
