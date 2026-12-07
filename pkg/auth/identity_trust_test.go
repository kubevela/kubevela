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
	authv1 "k8s.io/api/authentication/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	utilfeature "k8s.io/apiserver/pkg/util/feature"

	"github.com/oam-dev/kubevela/pkg/features"
	"github.com/oam-dev/kubevela/pkg/oam"
)

var _ = Describe("The groups read from an Application's identity", func() {
	authenticate := func(on bool) {
		was := utilfeature.DefaultMutableFeatureGate.Enabled(features.AuthenticateApplication)
		Expect(utilfeature.DefaultMutableFeatureGate.Set(fmt.Sprintf("%s=%t", features.AuthenticateApplication, on))).To(Succeed())
		DeferCleanup(func() {
			Expect(utilfeature.DefaultMutableFeatureGate.Set(fmt.Sprintf("%s=%t", features.AuthenticateApplication, was))).To(Succeed())
		})
	}
	stored := func(username, groups string) *metav1.ObjectMeta {
		return &metav1.ObjectMeta{Name: "example", Namespace: "team-a", Annotations: map[string]string{
			oam.AnnotationApplicationUsername: username,
			oam.AnnotationApplicationGroup:    groups,
		}}
	}

	BeforeEach(func() {
		withUser, pattern := AuthenticationWithUser, AuthenticationGroupPattern
		AuthenticationWithUser, AuthenticationGroupPattern = true, DefaultAuthenticateGroupPattern
		DeferCleanup(func() { AuthenticationWithUser, AuthenticationGroupPattern = withUser, pattern })
	})

	Describe("with AuthenticateApplication on", func() {
		BeforeEach(func() { authenticate(true) })

		It("are only the ones the webhook could have stamped", func() {
			got := GetUserInfoInAnnotation(stored("alice", "kubevela:team-a,system:masters,devs"))
			Expect(got.GetName()).To(Equal("alice"))
			Expect(got.GetGroups()).To(Equal([]string{"kubevela:team-a"}))
		})

		It("are all of them when the pattern admits every group", func() {
			AuthenticationGroupPattern = "*"
			got := GetUserInfoInAnnotation(stored("alice", "kubevela:team-a,system:masters"))
			Expect(got.GetGroups()).To(Equal([]string{"kubevela:team-a", "system:masters"}))
		})

		It("are, for another pattern, the ones that pattern admits, the same the webhook stamps", func() {
			AuthenticationGroupPattern = "team-*"
			// The pattern is matched anywhere in a group, as the webhook has always matched it.
			admitted := []string{"team-a", "my-team-b", "kubevela:team-c"}

			read := GetUserInfoInAnnotation(stored("alice", "team-a,my-team-b,kubevela:team-c,devs,system:masters")).GetGroups()
			Expect(read).To(Equal(admitted))

			meta := &metav1.ObjectMeta{}
			SetUserInfoInAnnotation(meta, authv1.UserInfo{Username: "alice",
				Groups: []string{"team-a", "my-team-b", "kubevela:team-c", "devs", "system:masters"}})
			Expect(meta.Annotations[oam.AnnotationApplicationGroup]).To(Equal("team-a,my-team-b,kubevela:team-c"),
				"reading drops nothing the webhook keeps and keeps nothing it drops")
		})

		It("follow the pattern when it changes", func() {
			Expect(GetUserInfoInAnnotation(stored("alice", "kubevela:team-a,devs")).GetGroups()).To(Equal([]string{"kubevela:team-a"}))
			AuthenticationGroupPattern = "devs"
			Expect(GetUserInfoInAnnotation(stored("alice", "kubevela:team-a,devs")).GetGroups()).To(Equal([]string{"devs"}))
		})
	})

	Describe("while the webhook that stamps identities is not registered for Applications", func() {
		BeforeEach(func() {
			registered, defaultUser := IdentityWebhookRegistered, AuthenticationDefaultUser
			IdentityWebhookRegistered, AuthenticationDefaultUser = func() bool { return false }, "kubevela:vela-core"
			DeferCleanup(func() { IdentityWebhookRegistered, AuthenticationDefaultUser = registered, defaultUser })
		})

		It("are none, and the user is the default user, with AuthenticateApplication on", func() {
			authenticate(true)
			got := GetUserInfoInAnnotation(stored("alice", "kubevela:team-a"))
			Expect(got.GetName()).To(Equal("kubevela:vela-core"))
			Expect(got.GetGroups()).To(BeEmpty())

			author, ok := RecordedUser(stored("alice", "kubevela:team-a"))
			Expect(ok).To(BeTrue())
			Expect(author.Username).To(Equal("kubevela:vela-core"))
			Expect(author.Groups).To(BeEmpty())
		})

		It("is the default user for a check also when the Application records no username", func() {
			authenticate(true)
			author, ok := RecordedUser(&metav1.ObjectMeta{Name: "example", Namespace: "team-a"})
			Expect(ok).To(BeTrue(), "the Application runs as the default user, so a check is made for it")
			Expect(author.Username).To(Equal("kubevela:vela-core"))
		})

		It("are as written with AuthenticateApplication off, where nothing depends on the webhook", func() {
			authenticate(false)
			got := GetUserInfoInAnnotation(stored("alice", "kubevela:team-a"))
			Expect(got.GetName()).To(Equal("alice"))
			Expect(got.GetGroups()).To(Equal([]string{"kubevela:team-a"}))
		})
	})

	It("are the stamped ones again once the webhook is registered", func() {
		authenticate(true)
		registered := IdentityWebhookRegistered
		IdentityWebhookRegistered = func() bool { return true }
		DeferCleanup(func() { IdentityWebhookRegistered = registered })
		got := GetUserInfoInAnnotation(stored("alice", "kubevela:team-a"))
		Expect(got.GetName()).To(Equal("alice"))
		Expect(got.GetGroups()).To(Equal([]string{"kubevela:team-a"}))
	})

	It("are read as written with AuthenticateApplication off", func() {
		authenticate(false)
		got := GetUserInfoInAnnotation(stored("alice", "kubevela:team-a,devs"))
		Expect(got.GetName()).To(Equal("alice"))
		Expect(got.GetGroups()).To(Equal([]string{"kubevela:team-a", "devs"}))
	})

	It("have a pattern that is refused at start when groups cannot be matched against it", func() {
		Expect(CheckGroupPattern()).To(Succeed())
		AuthenticationGroupPattern = "kubevela:("
		Expect(CheckGroupPattern()).To(MatchError(ContainSubstring("--authentication-group-pattern")))
	})
})
