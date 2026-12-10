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
	"fmt"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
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
		for _, feature := range []string{string(features.AuthenticateApplication), string(features.VerifyApplicationIdentity)} {
			Expect(utilfeature.DefaultMutableFeatureGate.Set(feature + "=true")).To(Succeed())
		}
		withUser, defaultUser, verify := AuthenticationWithUser, AuthenticationDefaultUser, VerifyIdentity
		AuthenticationWithUser, AuthenticationDefaultUser = true, "kubevela:vela-core"
		DeferCleanup(func() {
			AuthenticationWithUser, AuthenticationDefaultUser, VerifyIdentity = withUser, defaultUser, verify
			for _, feature := range []string{string(features.AuthenticateApplication), string(features.VerifyApplicationIdentity)} {
				Expect(utilfeature.DefaultMutableFeatureGate.Set(feature + "=false")).To(Succeed())
			}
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

	It("is left alone with VerifyApplicationIdentity off", func() {
		Expect(utilfeature.DefaultMutableFeatureGate.Set(fmt.Sprintf("%s=false", features.VerifyApplicationIdentity))).To(Succeed())
		app := signed()
		app.Spec.Components[0].Type = "privileged-job"
		DropUnboundIdentity(app)
		Expect(app.Annotations).To(HaveKey(oam.AnnotationApplicationIdentitySignature))
	})
})
