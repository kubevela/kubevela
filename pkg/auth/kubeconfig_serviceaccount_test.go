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
	"bytes"
	"context"
	"errors"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	authenticationv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	ktesting "k8s.io/client-go/testing"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
)

var _ = Describe("generateServiceAccountKubeConfig token source", func() {
	const (
		saName   = "ci-bot"
		saNS     = "team-a"
		saUID    = types.UID("11111111-2222-3333-4444-555555555555")
		recovery = "kubectl create token ci-bot -n team-a --duration=8760h"
	)

	var (
		ctx         context.Context
		secretReads []string
		output      *bytes.Buffer
	)

	newSA := func(refs ...string) *corev1.ServiceAccount {
		sa := &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: saName, Namespace: saNS, UID: saUID}}
		for _, ref := range refs {
			sa.Secrets = append(sa.Secrets, corev1.ObjectReference{Name: ref})
		}
		return sa
	}

	tokenSecret := func(name, owner string, uid types.UID) *corev1.Secret {
		annotations := map[string]string{}
		if owner != "" {
			annotations[corev1.ServiceAccountNameKey] = owner
		}
		if uid != "" {
			annotations[corev1.ServiceAccountUIDKey] = string(uid)
		}
		return &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: saNS, Annotations: annotations},
			Type:       corev1.SecretTypeServiceAccountToken,
			Data:       map[string][]byte{"token": []byte("tok-" + name), "ca.crt": []byte("CA-" + name)},
		}
	}

	pullSecret := func(name string) *corev1.Secret {
		return &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: saNS},
			Type:       corev1.SecretTypeDockercfg,
			Data:       map[string][]byte{corev1.DockerConfigKey: []byte("{}")},
		}
	}

	opaqueSecret := func(name string) *corev1.Secret {
		return &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: saNS},
			Type:       corev1.SecretTypeOpaque,
			Data:       map[string][]byte{"token": []byte("stored-opaque-token"), "ca.crt": []byte("OPAQUE-CA")},
		}
	}

	// newClient returns a fake clientset that records every Secret GET as
	// "<namespace>/<name>" in secretReads, and answers TokenRequests with the
	// token "requested".
	newClient := func(objs ...runtime.Object) *fake.Clientset {
		objs = append(objs, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "kube-root-ca.crt", Namespace: saNS}, Data: map[string]string{"ca.crt": "ROOT-CA"}})
		cli := fake.NewSimpleClientset(objs...)
		cli.Fake.PrependReactor("get", "secrets", func(action ktesting.Action) (bool, runtime.Object, error) {
			get := action.(ktesting.GetAction)
			secretReads = append(secretReads, get.GetNamespace()+"/"+get.GetName())
			return false, nil, nil
		})
		cli.Fake.PrependReactor("create", "serviceaccounts/token", func(action ktesting.Action) (bool, runtime.Object, error) {
			return true, &authenticationv1.TokenRequest{Status: authenticationv1.TokenRequestStatus{Token: "requested"}}, nil
		})
		return cli
	}

	generate := func(cli *fake.Clientset) (*clientcmdapi.AuthInfo, *clientcmdapi.Cluster, error) {
		cfg := &clientcmdapi.Config{
			Clusters:       map[string]*clientcmdapi.Cluster{"c": {Server: "https://example"}},
			Contexts:       map[string]*clientcmdapi.Context{"ctx": {Cluster: "c", AuthInfo: "ai"}},
			CurrentContext: "ctx",
		}
		got, err := generateServiceAccountKubeConfig(ctx, cli, cfg, output, &KubeConfigGenerateServiceAccountOptions{
			ServiceAccountName: saName, ServiceAccountNamespace: saNS, ExpireTime: time.Hour,
		})
		if err != nil {
			return nil, nil, err
		}
		return got.AuthInfos["ai"], got.Clusters["c"], nil
	}

	expectRequestedToken := func(cli *fake.Clientset) {
		ai, cl, err := generate(cli)
		Expect(err).NotTo(HaveOccurred())
		Expect(ai.Token).To(Equal("requested"))
		Expect(string(cl.CertificateAuthorityData)).To(Equal("ROOT-CA"))
		Expect(output.String()).To(ContainSubstring("Warning: none of the secrets listed by ServiceAccount team-a/ci-bot is a token secret for it"))
	}

	BeforeEach(func() {
		ctx = context.Background()
		secretReads = nil
		output = &bytes.Buffer{}
	})

	Context("usable token Secret", func() {
		It("embeds the ServiceAccount's own legacy token Secret", func() {
			cli := newClient(newSA("ci-bot-token"), tokenSecret("ci-bot-token", saName, saUID))
			ai, cl, err := generate(cli)
			Expect(err).NotTo(HaveOccurred())
			Expect(ai.Token).To(Equal("tok-ci-bot-token"))
			Expect(string(cl.CertificateAuthorityData)).To(Equal("CA-ci-bot-token"))
		})

		It("accepts the own token Secret when the UID annotation is absent", func() {
			cli := newClient(newSA("ci-bot-token"), tokenSecret("ci-bot-token", saName, ""))
			ai, _, err := generate(cli)
			Expect(err).NotTo(HaveOccurred())
			Expect(ai.Token).To(Equal("tok-ci-bot-token"))
		})

		It("accepts a reference that names the ServiceAccount's own namespace", func() {
			sa := newSA()
			sa.Secrets = []corev1.ObjectReference{{Name: "ci-bot-token", Namespace: saNS}}
			cli := newClient(sa, tokenSecret("ci-bot-token", saName, saUID))
			ai, _, err := generate(cli)
			Expect(err).NotTo(HaveOccurred())
			Expect(ai.Token).To(Equal("tok-ci-bot-token"))
		})

		It("skips an image-pull Secret listed before the token Secret", func() {
			cli := newClient(newSA("ci-bot-dockercfg", "ci-bot-token"), pullSecret("ci-bot-dockercfg"), tokenSecret("ci-bot-token", saName, saUID))
			ai, _, err := generate(cli)
			Expect(err).NotTo(HaveOccurred())
			Expect(ai.Token).To(Equal("tok-ci-bot-token"))
			Expect(output.String()).To(ContainSubstring(`Skipping secret ci-bot-dockercfg: type "kubernetes.io/dockercfg" is not "kubernetes.io/service-account-token"`))
		})
	})

	Context("no usable entry", func() {
		It("requests a token when only an image-pull Secret is listed", func() {
			cli := newClient(newSA("ci-bot-dockercfg"), pullSecret("ci-bot-dockercfg"))
			expectRequestedToken(cli)
			Expect(output.String()).To(ContainSubstring("Skipping secret ci-bot-dockercfg:"))
		})

		It("skips an Opaque Secret with a token key and never embeds that value", func() {
			cli := newClient(newSA("stored"), opaqueSecret("stored"))
			expectRequestedToken(cli)
			Expect(output.String()).To(ContainSubstring(`Skipping secret stored: type "Opaque" is not "kubernetes.io/service-account-token"`))
		})

		It("skips a listed Secret that does not exist", func() {
			cli := newClient(newSA("deleted"))
			expectRequestedToken(cli)
			Expect(output.String()).To(ContainSubstring("Skipping secret deleted: not found"))
		})

		It("skips the own token Secret while it has no token yet", func() {
			empty := tokenSecret("ci-bot-token", saName, saUID)
			empty.Data = nil
			cli := newClient(newSA("ci-bot-token"), empty)
			expectRequestedToken(cli)
			Expect(output.String()).To(ContainSubstring("Skipping secret ci-bot-token: token secret has no token yet"))
		})

		It("still requests a token when the ServiceAccount has no Secrets", func() {
			cli := newClient(newSA())
			ai, cl, err := generate(cli)
			Expect(err).NotTo(HaveOccurred())
			Expect(ai.Token).To(Equal("requested"))
			Expect(string(cl.CertificateAuthorityData)).To(Equal("ROOT-CA"))
			Expect(secretReads).To(BeEmpty())
		})

		It("names the missing permission when the token request is forbidden", func() {
			cli := newClient(newSA("ci-bot-dockercfg"), pullSecret("ci-bot-dockercfg"))
			cli.Fake.PrependReactor("create", "serviceaccounts/token", func(action ktesting.Action) (bool, runtime.Object, error) {
				return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "serviceaccounts/token"}, saName, errors.New("denied"))
			})
			_, _, err := generate(cli)
			Expect(err).To(MatchError(ContainSubstring("needs permission to create serviceaccounts/token in namespace team-a")))
		})
	})

	Context("tampered entry", func() {
		It("refuses a reference to another namespace without reading any Secret", func() {
			sa := newSA()
			sa.Secrets = []corev1.ObjectReference{{Name: "cluster-creds", Namespace: "vela-system"}}
			foreign := tokenSecret("cluster-creds", saName, saUID)
			foreign.Namespace = "vela-system"
			cli := newClient(sa, foreign)
			_, _, err := generate(cli)
			Expect(err).To(MatchError(ContainSubstring(`is in namespace "vela-system"`)))
			Expect(err).To(MatchError(ContainSubstring(recovery)))
			Expect(secretReads).To(BeEmpty())
		})

		It("refuses the token Secret of another ServiceAccount", func() {
			cli := newClient(newSA("other-token"), tokenSecret("other-token", "other-sa", ""))
			_, _, err := generate(cli)
			Expect(err).To(MatchError(ContainSubstring(`lists secret "other-token", which is a token for ServiceAccount "other-sa"`)))
			Expect(err).To(MatchError(ContainSubstring(`remove "other-token" from the secrets list of ServiceAccount team-a/ci-bot`)))
			Expect(err).To(MatchError(ContainSubstring(recovery)))
		})

		It("refuses a token Secret whose UID annotation does not match", func() {
			cli := newClient(newSA("ci-bot-token"), tokenSecret("ci-bot-token", saName, "stale-uid"))
			_, _, err := generate(cli)
			Expect(err).To(MatchError(ContainSubstring(`has ServiceAccount UID "stale-uid"`)))
			Expect(err).To(MatchError(ContainSubstring(recovery)))
		})

		It("refuses a token Secret with no ServiceAccount name annotation", func() {
			cli := newClient(newSA("anon-token"), tokenSecret("anon-token", "", ""))
			_, _, err := generate(cli)
			Expect(err).To(MatchError(ContainSubstring("has no ServiceAccount name annotation")))
			Expect(err).NotTo(MatchError(ContainSubstring(`ServiceAccount ""`)))
		})

		It("refuses a tampered entry listed after skipped ones", func() {
			cli := newClient(newSA("ci-bot-dockercfg", "deleted", "other-token", "ci-bot-token"),
				pullSecret("ci-bot-dockercfg"), tokenSecret("other-token", "other-sa", ""), tokenSecret("ci-bot-token", saName, saUID))
			_, _, err := generate(cli)
			Expect(err).To(MatchError(ContainSubstring(`which is a token for ServiceAccount "other-sa"`)))
			Expect(err).To(MatchError(ContainSubstring(recovery)))
			Expect(output.String()).To(ContainSubstring("Skipping secret ci-bot-dockercfg:"))
			Expect(output.String()).To(ContainSubstring("Skipping secret deleted: not found"))
			Expect(secretReads).NotTo(ContainElement("team-a/ci-bot-token"))
		})
	})
})
