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

package multicluster

import (
	"context"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"

	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/utils/common"
)

var _ = Describe("Dispatch credential", Ordered, func() {
	ctx := context.Background()
	const ns = "dispatch-shop"
	var as client.Client

	BeforeAll(func() {
		_, err := envtest.InstallCRDs(cfg, envtest.CRDInstallOptions{Paths: []string{"../../charts/vela-core/crds/core.oam.dev_components.yaml"}})
		Expect(err).NotTo(HaveOccurred())
		Expect(k8sClient.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}})).To(Succeed())

		// envtest runs no token controller: stand in for it.
		done := make(chan struct{})
		defer close(done)
		go func() {
			defer GinkgoRecover()
			for {
				select {
				case <-done:
					return
				case <-time.After(200 * time.Millisecond):
				}
				s := &corev1.Secret{}
				if k8sClient.Get(ctx, client.ObjectKey{Namespace: types.DefaultKubeVelaNS, Name: dispatchTokenSecret}, s) == nil && len(s.Data) == 0 {
					s.Data = map[string][]byte{corev1.ServiceAccountTokenKey: []byte("token")}
					_ = k8sClient.Update(ctx, s)
				}
			}
		}()
		token, err := ProvisionDispatchCredential(ctx, k8sClient, time.Minute)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(token)).To(Equal("token"))

		impersonating := rest.CopyConfig(cfg)
		impersonating.Impersonate = rest.ImpersonationConfig{UserName: DispatchUsername(),
			Groups: []string{"system:serviceaccounts", "system:serviceaccounts:" + types.DefaultKubeVelaNS, "system:authenticated"}}
		as, err = client.New(impersonating, client.Options{Scheme: common.Scheme})
		Expect(err).NotTo(HaveOccurred())
	})

	payload := func(namespace, name string, labelled bool, typ corev1.SecretType) *corev1.Secret {
		s := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace}, Type: typ,
			Data: map[string][]byte{"payload": []byte("x")}}
		if labelled {
			s.Labels = map[string]string{oam.LabelComponentCluster: "worker"}
		}
		return s
	}
	component := func(namespace string) *unstructured.Unstructured {
		u := &unstructured.Unstructured{Object: map[string]interface{}{
			"apiVersion": "core.oam.dev/v1alpha1", "kind": "Component",
			"metadata": map[string]interface{}{"name": "web", "namespace": namespace},
			"spec": map[string]interface{}{"revision": int64(1), "delete": true, "target": map[string]interface{}{"cluster": "worker"},
				"signature": map[string]interface{}{"keyID": "k", "value": "v"}},
		}}
		return u
	}
	refused := func(err error, why string) {
		Expect(err).To(HaveOccurred(), why)
		Expect(kerrors.IsForbidden(err) || kerrors.IsInvalid(err)).To(BeTrue(), "%s: %v", why, err)
	}

	It("is provisioned again without error", func() {
		_, err := ProvisionDispatchCredential(ctx, k8sClient, time.Second)
		Expect(err).NotTo(HaveOccurred())
	})

	It("writes Components and payload Secrets in application namespaces", func() {
		Expect(as.Create(ctx, component(ns))).To(Succeed())
		Expect(as.Create(ctx, payload(ns, "web-payload", true, corev1.SecretTypeOpaque))).To(Succeed())
		s := &corev1.Secret{}
		Expect(as.Get(ctx, client.ObjectKey{Namespace: ns, Name: "web-payload"}, s)).To(Succeed())
		s.Data["payload"] = []byte("y")
		Expect(as.Update(ctx, s)).To(Succeed())
		Expect(as.Delete(ctx, s)).To(Succeed())
	})

	It("writes the trust Secret in vela-system and nothing else there", func() {
		Expect(as.Create(ctx, payload(types.DefaultKubeVelaNS, dispatchTrustSecret, false, ""))).To(Succeed())
		refused(as.Create(ctx, payload(types.DefaultKubeVelaNS, "web-payload", true, corev1.SecretTypeOpaque)), "a payload Secret in vela-system")
		refused(as.Create(ctx, component(types.DefaultKubeVelaNS)), "a Component in vela-system")
	})

	It("refuses Secrets that are not payloads", func() {
		refused(as.Create(ctx, payload(ns, "web-payload", false, corev1.SecretTypeOpaque)), "an unlabelled payload")
		refused(as.Create(ctx, payload(ns, "db", true, corev1.SecretTypeOpaque)), "a Secret not named as a payload")
		token := payload(ns, "web-payload", true, corev1.SecretTypeServiceAccountToken)
		token.Annotations = map[string]string{corev1.ServiceAccountNameKey: "default"}
		token.Data = nil
		refused(as.Create(ctx, token), "a ServiceAccount token Secret")

		// A Secret someone else wrote stays theirs, whatever its name.
		Expect(k8sClient.Create(ctx, payload(ns, "db-payload", false, corev1.SecretTypeOpaque))).To(Succeed())
		theirs := &corev1.Secret{}
		Expect(as.Get(ctx, client.ObjectKey{Namespace: ns, Name: "db-payload"}, theirs)).To(Succeed())
		theirs.Labels = map[string]string{oam.LabelComponentCluster: "worker"}
		refused(as.Update(ctx, theirs), "relabelling another Secret as a payload")
		refused(as.Delete(ctx, theirs), "deleting another Secret")
	})

	It("pins the trust root the hub publishes", func() {
		spoke := "dispatch-spoke"
		Expect(k8sClient.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: spoke}})).To(Succeed())
		Expect(PinTrustRoot(ctx, k8sClient, k8sClient)).To(MatchError(ContainSubstring("has published no component trust root")))
		Expect(k8sClient.Create(ctx, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: types.DefaultKubeVelaNS, Name: dispatchTrustRoot},
			Data: map[string]string{"root.id": "root-1", "root.pub": "a2V5"}})).To(Succeed())
		Expect(PinTrustRoot(ctx, k8sClient, k8sClient)).To(Succeed())
		refused(as.Create(ctx, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: types.DefaultKubeVelaNS, Name: "pinned"}}), "the dispatch credential writing a ConfigMap in vela-system")
		cm := &corev1.ConfigMap{}
		Expect(k8sClient.Get(ctx, client.ObjectKey{Namespace: types.DefaultKubeVelaNS, Name: dispatchTrustRoot}, cm)).To(Succeed())
		cm.Data["root.pub"] = "b3RoZXI="
		refused(as.Update(ctx, cm), "the dispatch credential changing the pinned root")
		refused(as.Create(ctx, payload(types.DefaultKubeVelaNS, "vela-component-trust-accepted", false, "")), "the dispatch credential writing the accepted trust list")
	})

	It("writes nothing else", func() {
		refused(as.Create(ctx, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "x", Namespace: ns}}), "a ConfigMap")
		refused(as.Create(ctx, &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: "x", Namespace: ns}}), "a ServiceAccount")
	})
})
