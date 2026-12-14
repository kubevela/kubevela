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

package auth

import (
	"context"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/auth/signature"
	"github.com/oam-dev/kubevela/pkg/features"
	"github.com/oam-dev/kubevela/pkg/oam"
)

var _ = Describe("An Application whose identity signature is not bound to it", func() {
	var keyring *signature.Keyring

	BeforeEach(func() {
		gate(features.AuthenticateApplication, true)
		gate(features.VerifyApplicationIdentity, true)
		withUser, defaultUser, verify := AuthenticationWithUser, AuthenticationDefaultUser, VerifyIdentity
		AuthenticationWithUser, AuthenticationDefaultUser = true, "kubevela:vela-core"
		DeferCleanup(func() {
			AuthenticationWithUser, AuthenticationDefaultUser, VerifyIdentity = withUser, defaultUser, verify
			ForgetIdentityBinding("team-a", "example")
		})
		scheme := runtime.NewScheme()
		Expect(corev1.AddToScheme(scheme)).To(Succeed())
		var err error
		keyring, err = signature.New(fake.NewClientBuilder().WithScheme(scheme).Build(), "vela-system", true)
		Expect(err).NotTo(HaveOccurred())
		Expect(keyring.Publish(context.Background())).To(Succeed())
		VerifyIdentity = func(meta *metav1.ObjectMeta) bool { return keyring.Verify(context.Background(), meta) }
	})

	// signed is alice's Application, signed by the webhook at an update, as stored.
	signed := func() *v1beta1.Application {
		app := &v1beta1.Application{
			ObjectMeta: metav1.ObjectMeta{Name: "example", Namespace: "team-a", UID: "uid-1",
				CreationTimestamp: metav1.NewTime(time.Now()),
				Annotations:       map[string]string{oam.AnnotationApplicationUsername: "alice", oam.AnnotationApplicationGroup: "kubevela:team-a"}},
			Spec: v1beta1.ApplicationSpec{Components: []common.ApplicationComponent{{Name: "web", Type: "webservice"}}},
		}
		keyring.Sign(&app.ObjectMeta, &app.Spec, app.UID)
		return app
	}
	runsAs := func(app *v1beta1.Application) string {
		DropUnboundIdentity(app)
		return GetUserInfoInAnnotation(&app.ObjectMeta).GetName()
	}

	It("runs as the identity when the signature is bound to it", func() {
		Expect(runsAs(signed())).To(Equal("alice"))
	})

	It("runs as the default user once the spec changed past the webhook, also from a copy made later", func() {
		app := signed()
		app.Spec.Components[0].Type = "privileged-job"
		Expect(runsAs(app)).To(Equal("kubevela:vela-core"))
		Expect(app.Annotations).NotTo(HaveKey(oam.AnnotationApplicationIdentitySignature))

		// A pinned revision's copy carries the live identity: with the signature gone it carries
		// no trust either.
		revisionCopy := &metav1.ObjectMeta{Name: app.Name, Namespace: app.Namespace}
		CarryIdentity(&app.ObjectMeta, revisionCopy)
		Expect(GetUserInfoInAnnotation(revisionCopy).GetName()).To(Equal("kubevela:vela-core"))
	})

	It("runs as the default user when created again with the signature pasted", func() {
		app := signed()
		app.UID = "uid-2"
		Expect(runsAs(app)).To(Equal("kubevela:vela-core"))
	})

	It("is left alone with VerifyApplicationIdentity off, and the identity still applies", func() {
		gate(features.VerifyApplicationIdentity, false)
		app := signed()
		app.Spec.Components[0].Type = "privileged-job"
		Expect(DropUnboundIdentity(app)).To(BeFalse())
		Expect(app.Annotations).To(HaveKey(oam.AnnotationApplicationIdentitySignature))
		Expect(GetUserInfoInAnnotation(&app.ObjectMeta).GetName()).To(Equal("alice"))
	})
	Describe("as CheckIdentityBinding decides it", func() {
		It("refuses the identity in every copy that carries the signature, and leaves the Application as it is", func() {
			app := signed()
			app.Spec.Components[0].Type = "privileged-job"
			before := app.DeepCopy()
			Expect(CheckIdentityBinding(app)).To(BeTrue())
			Expect(app).To(Equal(before), "the Application is not changed")
			Expect(GetUserInfoInAnnotation(&app.DeepCopy().ObjectMeta).GetName()).To(Equal("kubevela:vela-core"))
		})

		It("trusts the identity again once a check finds the signature bound", func() {
			app := signed()
			spec := app.Spec.DeepCopy()
			app.Spec.Components[0].Type = "privileged-job"
			Expect(CheckIdentityBinding(app)).To(BeTrue())
			app.Spec = *spec
			Expect(CheckIdentityBinding(app)).To(BeFalse())
			Expect(GetUserInfoInAnnotation(&app.ObjectMeta).GetName()).To(Equal("alice"))
		})

		It("does not refuse another signature, such as one the webhook made since", func() {
			app := signed()
			app.Spec.Components[0].Type = "privileged-job"
			Expect(CheckIdentityBinding(app)).To(BeTrue())
			keyring.Sign(&app.ObjectMeta, &app.Spec, app.UID)
			Expect(GetUserInfoInAnnotation(&app.ObjectMeta).GetName()).To(Equal("alice"))
		})

		It("decides nothing with VerifyApplicationIdentity off", func() {
			app := signed()
			app.Spec.Components[0].Type = "privileged-job"
			gate(features.VerifyApplicationIdentity, false)
			Expect(CheckIdentityBinding(app)).To(BeFalse())
			gate(features.VerifyApplicationIdentity, true)
			Expect(GetUserInfoInAnnotation(&app.ObjectMeta).GetName()).To(Equal("alice"))
		})
	})
})
