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
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	authenticationv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	ktesting "k8s.io/client-go/testing"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
)

var _ = Describe("generateServiceAccountKubeConfig token source", func() {
	const (
		saName = "ci-bot"
		saNS   = "team-a"
		saUID  = types.UID("11111111-2222-3333-4444-555555555555")
	)

	var (
		ctx         context.Context
		secretReads []string
	)

	newSA := func(refs ...corev1.ObjectReference) *corev1.ServiceAccount {
		return &corev1.ServiceAccount{
			ObjectMeta: metav1.ObjectMeta{Name: saName, Namespace: saNS, UID: saUID},
			Secrets:    refs,
		}
	}

	tokenSecret := func(namespace, name, owner string, uid types.UID) *corev1.Secret {
		annotations := map[string]string{corev1.ServiceAccountNameKey: owner}
		if uid != "" {
			annotations[corev1.ServiceAccountUIDKey] = string(uid)
		}
		return &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace, Annotations: annotations},
			Type:       corev1.SecretTypeServiceAccountToken,
			Data:       map[string][]byte{"token": []byte("tok-" + name), "ca.crt": []byte("CA-" + name)},
		}
	}

	// newClient returns a fake clientset that records every Secret GET as
	// "<namespace>/<name>" in secretReads.
	newClient := func(objs ...runtime.Object) *fake.Clientset {
		cli := fake.NewSimpleClientset(objs...)
		cli.Fake.PrependReactor("get", "secrets", func(action ktesting.Action) (bool, runtime.Object, error) {
			get := action.(ktesting.GetAction)
			secretReads = append(secretReads, get.GetNamespace()+"/"+get.GetName())
			return false, nil, nil
		})
		return cli
	}

	generate := func(cli *fake.Clientset) (*clientcmdapi.AuthInfo, *clientcmdapi.Cluster, error) {
		cfg := &clientcmdapi.Config{
			Clusters:       map[string]*clientcmdapi.Cluster{"c": {Server: "https://example"}},
			Contexts:       map[string]*clientcmdapi.Context{"ctx": {Cluster: "c", AuthInfo: "ai"}},
			CurrentContext: "ctx",
		}
		got, err := generateServiceAccountKubeConfig(ctx, cli, cfg, &bytes.Buffer{}, &KubeConfigGenerateServiceAccountOptions{
			ServiceAccountName: saName, ServiceAccountNamespace: saNS, ExpireTime: time.Hour,
		})
		if err != nil {
			return nil, nil, err
		}
		return got.AuthInfos["ai"], got.Clusters["c"], nil
	}

	BeforeEach(func() {
		ctx = context.Background()
		secretReads = nil
	})

	It("embeds the ServiceAccount's own legacy token Secret", func() {
		cli := newClient(newSA(corev1.ObjectReference{Name: "ci-bot-token"}), tokenSecret(saNS, "ci-bot-token", saName, saUID))
		ai, cl, err := generate(cli)
		Expect(err).NotTo(HaveOccurred())
		Expect(ai.Token).To(Equal("tok-ci-bot-token"))
		Expect(string(cl.CertificateAuthorityData)).To(Equal("CA-ci-bot-token"))
	})

	It("accepts the own token Secret when the UID annotation is absent", func() {
		cli := newClient(newSA(corev1.ObjectReference{Name: "ci-bot-token"}), tokenSecret(saNS, "ci-bot-token", saName, ""))
		ai, _, err := generate(cli)
		Expect(err).NotTo(HaveOccurred())
		Expect(ai.Token).To(Equal("tok-ci-bot-token"))
	})

	It("accepts a reference that names the ServiceAccount's own namespace", func() {
		cli := newClient(newSA(corev1.ObjectReference{Name: "ci-bot-token", Namespace: saNS}), tokenSecret(saNS, "ci-bot-token", saName, saUID))
		ai, _, err := generate(cli)
		Expect(err).NotTo(HaveOccurred())
		Expect(ai.Token).To(Equal("tok-ci-bot-token"))
	})

	It("refuses a reference to another namespace without reading that Secret", func() {
		foreign := tokenSecret("vela-system", "cluster-creds", saName, saUID)
		cli := newClient(newSA(corev1.ObjectReference{Name: "cluster-creds", Namespace: "vela-system"}), foreign)
		_, _, err := generate(cli)
		Expect(err).To(MatchError(ContainSubstring("namespace")))
		Expect(secretReads).To(BeEmpty())
	})

	It("refuses an Opaque Secret that has a token key", func() {
		opaque := tokenSecret(saNS, "opaque", saName, saUID)
		opaque.Type = corev1.SecretTypeOpaque
		cli := newClient(newSA(corev1.ObjectReference{Name: "opaque"}), opaque)
		_, _, err := generate(cli)
		Expect(err).To(MatchError(ContainSubstring(string(corev1.SecretTypeServiceAccountToken))))
	})

	It("refuses the token Secret of another ServiceAccount", func() {
		cli := newClient(newSA(corev1.ObjectReference{Name: "other-token"}), tokenSecret(saNS, "other-token", "other-sa", ""))
		_, _, err := generate(cli)
		Expect(err).To(MatchError(ContainSubstring("other-sa")))
	})

	It("refuses a token Secret whose UID annotation does not match", func() {
		cli := newClient(newSA(corev1.ObjectReference{Name: "ci-bot-token"}), tokenSecret(saNS, "ci-bot-token", saName, "stale-uid"))
		_, _, err := generate(cli)
		Expect(err).To(MatchError(ContainSubstring("uid")))
	})

	It("still requests a token when the ServiceAccount has no Secrets", func() {
		cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "kube-root-ca.crt", Namespace: saNS}, Data: map[string]string{"ca.crt": "ROOT-CA"}}
		cli := newClient(newSA(), cm)
		cli.Fake.PrependReactor("create", "serviceaccounts/token", func(action ktesting.Action) (bool, runtime.Object, error) {
			return true, &authenticationv1.TokenRequest{Status: authenticationv1.TokenRequestStatus{Token: "requested"}}, nil
		})
		ai, cl, err := generate(cli)
		Expect(err).NotTo(HaveOccurred())
		Expect(ai.Token).To(Equal("requested"))
		Expect(string(cl.CertificateAuthorityData)).To(Equal("ROOT-CA"))
		Expect(secretReads).To(BeEmpty())
	})
})
