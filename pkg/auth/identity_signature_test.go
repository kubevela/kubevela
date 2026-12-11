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
	"fmt"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	"k8s.io/component-base/featuregate"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/features"
	"github.com/oam-dev/kubevela/pkg/oam"
)

// gate sets feature to on for the spec it is called in, and puts back what it was after.
func gate(feature featuregate.Feature, on bool) {
	was := utilfeature.DefaultMutableFeatureGate.Enabled(feature)
	Expect(utilfeature.DefaultMutableFeatureGate.Set(fmt.Sprintf("%s=%t", feature, on))).To(Succeed())
	DeferCleanup(func() {
		Expect(utilfeature.DefaultMutableFeatureGate.Set(fmt.Sprintf("%s=%t", feature, was))).To(Succeed())
	})
}

var _ = Describe("The identity read from an Application, with signatures", func() {
	stored := func(username, groups string) *metav1.ObjectMeta {
		return &metav1.ObjectMeta{Name: "example", Namespace: "team-a", Annotations: map[string]string{
			oam.AnnotationApplicationUsername: username,
			oam.AnnotationApplicationGroup:    groups,
		}}
	}

	BeforeEach(func() {
		withUser, pattern, defaultUser, verify := AuthenticationWithUser, AuthenticationGroupPattern, AuthenticationDefaultUser, VerifyIdentity
		AuthenticationWithUser, AuthenticationGroupPattern, AuthenticationDefaultUser = true, DefaultAuthenticateGroupPattern, "kubevela:vela-core"
		DeferCleanup(func() {
			AuthenticationWithUser, AuthenticationGroupPattern, AuthenticationDefaultUser, VerifyIdentity = withUser, pattern, defaultUser, verify
		})
	})

	Describe("with AuthenticateApplication and VerifyApplicationIdentity on", func() {
		BeforeEach(func() {
			gate(features.AuthenticateApplication, true)
			gate(features.VerifyApplicationIdentity, true)
		})

		It("is the stamped identity when the webhook's signature verifies", func() {
			VerifyIdentity = func(*metav1.ObjectMeta) bool { return true }
			got := GetUserInfoInAnnotation(stored("alice", "kubevela:team-a"))
			Expect(got.GetName()).To(Equal("alice"))
			Expect(got.GetGroups()).To(Equal([]string{"kubevela:team-a"}))
		})

		It("is the default user, without groups, when the signature does not verify", func() {
			VerifyIdentity = func(*metav1.ObjectMeta) bool { return false }
			got := GetUserInfoInAnnotation(stored("alice", "kubevela:team-a"))
			Expect(got.GetName()).To(Equal("kubevela:vela-core"))
			Expect(got.GetGroups()).To(BeEmpty())
		})

		It("is the default user when nothing can verify signatures", func() {
			VerifyIdentity = nil
			got := GetUserInfoInAnnotation(stored("alice", "kubevela:team-a"))
			Expect(got.GetName()).To(Equal("kubevela:vela-core"))
			Expect(got.GetGroups()).To(BeEmpty())
		})

		It("is reported by RecordedUser as the default user, so that checks are made against what it runs as", func() {
			VerifyIdentity = func(*metav1.ObjectMeta) bool { return false }
			author, ok := RecordedUser(stored("alice", "kubevela:team-a"))
			Expect(ok).To(BeTrue())
			Expect(author.Username).To(Equal("kubevela:vela-core"))
			Expect(author.Groups).To(BeEmpty())
		})
	})

	It("does not ask for a signature while VerifyApplicationIdentity is off", func() {
		gate(features.AuthenticateApplication, true)
		gate(features.VerifyApplicationIdentity, false)
		VerifyIdentity = func(*metav1.ObjectMeta) bool { return false }
		Expect(GetUserInfoInAnnotation(stored("alice", "kubevela:team-a")).GetName()).To(Equal("alice"))
	})

	It("is read as written, signature or not, while AuthenticateApplication is off", func() {
		gate(features.AuthenticateApplication, false)
		gate(features.VerifyApplicationIdentity, true)
		VerifyIdentity = func(*metav1.ObjectMeta) bool { return false }
		Expect(GetUserInfoInAnnotation(stored("alice", "kubevela:team-a")).GetName()).To(Equal("alice"))

		app := &v1beta1.Application{
			ObjectMeta: *stored("alice", "kubevela:team-a"),
			Spec:       v1beta1.ApplicationSpec{Components: []common.ApplicationComponent{{Name: "web", Type: "webservice"}}},
		}
		app.Annotations[oam.AnnotationApplicationIdentitySignature] = "0123456789abcdef.AAAA"
		Expect(DropUnboundIdentity(app)).To(BeFalse())
		Expect(app.Annotations).To(HaveKey(oam.AnnotationApplicationIdentitySignature))
	})

	It("is carried from the live Application to a copy of it, absent annotations included", func() {
		live := stored("bob", "kubevela:team-b")
		live.Annotations[oam.AnnotationApplicationIdentitySignature] = "0123456789abcdef.AAAA"
		delete(live.Annotations, oam.AnnotationApplicationGroup)
		copied := stored("alice", "kubevela:team-a")
		copied.Annotations[oam.AnnotationApplicationServiceAccountName] = "deployer"
		copied.Annotations["note"] = "kept"

		CarryIdentity(live, copied)
		Expect(copied.Annotations).To(Equal(map[string]string{
			oam.AnnotationApplicationUsername:          "bob",
			oam.AnnotationApplicationIdentitySignature: "0123456789abcdef.AAAA",
			"note": "kept",
		}))
	})
})
