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

package spokecluster

import (
	"context"
	"strings"

	clustercommon "github.com/oam-dev/cluster-gateway/pkg/common"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/multicluster"
	"github.com/oam-dev/kubevela/pkg/spokecluster/credential"
)

// Every gateway Secret this controller writes carries ownership labels, so the Secrets
// can be selected with a label selector. Labels that others set stay on the Secret.
var _ = Describe("Gateway Secret ownership labels", func() {
	expectOwnerLabels := func(secret *corev1.Secret, sc *v1beta1.SpokeCluster) {
		Expect(secret.Labels).To(HaveKeyWithValue(multicluster.SpokeClusterManagedByLabel, multicluster.SpokeClusterManagedByValue))
		Expect(secret.Labels).To(HaveKeyWithValue(multicluster.SpokeClusterNameLabel, sc.Name))
		Expect(secret.Labels).To(HaveKeyWithValue(multicluster.SpokeClusterNamespaceLabel, sc.Namespace))
	}

	registerProvider := func(r *Reconciler, sc *v1beta1.SpokeCluster) (registerOutcome, *corev1.Secret) {
		ref, err := credential.ProviderRefFor(sc.Spec.Credential)
		Expect(err).NotTo(HaveOccurred())
		outcome, err := r.registerProvider(context.Background(), sc, ref)
		Expect(err).NotTo(HaveOccurred())
		return outcome, readGatewaySecret(GinkgoT(), r.Client, sc.Name)
	}

	It("are set on the Secret of a provider spoke", func() {
		sc := providerSpoke("spoke-p")
		r := providerReconciler(GinkgoT(), sc, nil)

		_, secret := registerProvider(r, sc)
		expectOwnerLabels(secret, sc)
		Expect(secret.Labels).To(HaveKeyWithValue(clustercommon.LabelKeyClusterCredentialType, credential.GatewayCredentialTypeProvider))
		Expect(secret.Labels).To(HaveKeyWithValue(clustercommon.LabelKeyClusterEndpointType, credential.GatewayEndpointTypeConst))
		Expect(secret.Annotations).To(HaveKeyWithValue(secretOwnerAnnotation, sc.Namespace+"/"+sc.Name))
	})

	It("are set on the Secret of a kubeconfig spoke in a tenant namespace", func() {
		sc := spokeIn("spoke-k", "tenant-a", v1beta1.SpokeDeletionPolicyDetach)
		r := newTestReconciler(GinkgoT(), sc)

		_, err := r.register(context.Background(), sc, tokenCredential())
		Expect(err).NotTo(HaveOccurred())
		secret := readGatewaySecret(GinkgoT(), r.Client, sc.Name)
		expectOwnerLabels(secret, sc)
		Expect(secret.Labels).To(HaveKeyWithValue(multicluster.SpokeClusterNamespaceLabel, "tenant-a"))
		Expect(secret.Labels).To(HaveKeyWithValue(clustercommon.LabelKeyClusterCredentialType, "ServiceAccountToken"))
		Expect(secret.Annotations).To(HaveKeyWithValue(secretOwnerAnnotation, "tenant-a/spoke-k"))
		Expect(secret.Annotations).To(HaveKeyWithValue(secretDeletionPolicyAnnotation, string(v1beta1.SpokeDeletionPolicyDetach)))
	})

	It("keep labels that others set on the Secret", func() {
		sc := providerSpoke("spoke-p")
		r := providerReconciler(GinkgoT(), sc, nil)
		_, secret := registerProvider(r, sc)

		secret.Labels["gwcp.guidewire.com/tenant"] = "keep"
		secret.Labels["example.com/added-by-someone"] = "keep"
		Expect(r.Update(context.Background(), secret)).To(Succeed())

		outcome, secret := registerProvider(r, sc)
		Expect(outcome).To(Equal(registerUnchanged), "a second write with the same content is not a rewrite")
		expectOwnerLabels(secret, sc)
		Expect(secret.Labels).To(HaveKeyWithValue("gwcp.guidewire.com/tenant", "keep"))
		Expect(secret.Labels).To(HaveKeyWithValue("example.com/added-by-someone", "keep"))
	})

	It("are added to a pre-existing Secret that lacks them", func() {
		sc := spoke("spoke-old", v1beta1.SpokeDeletionPolicyDetach)
		// A Secret written before this change: owner annotations and the type label,
		// no ownership labels.
		existing := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name:      sc.Name,
				Namespace: multicluster.ClusterGatewaySecretNamespace,
				Labels: map[string]string{
					clustercommon.LabelKeyClusterCredentialType: "ServiceAccountToken",
					"gwcp.guidewire.com/tenant":                 "keep",
				},
				Annotations: map[string]string{
					secretOwnerAnnotation:          sc.Namespace + "/" + sc.Name,
					secretDeletionPolicyAnnotation: string(v1beta1.SpokeDeletionPolicyDetach),
				},
			},
			Type: corev1.SecretTypeOpaque,
			Data: map[string][]byte{
				secretKeyEndpoint: []byte("https://spoke.example.com"),
				secretKeyCACert:   []byte("ca-pem"),
				secretKeyToken:    []byte("tok"),
			},
		}
		r := newTestReconciler(GinkgoT(), sc, existing)

		outcome, err := r.register(context.Background(), sc, tokenCredential())
		Expect(err).NotTo(HaveOccurred())
		Expect(outcome).To(Equal(registerUpdated), "adding the labels is a rewrite")
		secret := readGatewaySecret(GinkgoT(), r.Client, sc.Name)
		expectOwnerLabels(secret, sc)
		Expect(secret.Labels).To(HaveKeyWithValue("gwcp.guidewire.com/tenant", "keep"))
		Expect(secret.Data).To(Equal(existing.Data))

		outcome, err = r.register(context.Background(), sc, tokenCredential())
		Expect(err).NotTo(HaveOccurred())
		Expect(outcome).To(Equal(registerUnchanged), "once the labels are there, the next write is not a rewrite")
	})

	It("leave the name label off when the name is too long for a label value", func() {
		sc := spoke(strings.Repeat("a", 70), v1beta1.SpokeDeletionPolicyDetach)
		r := newTestReconciler(GinkgoT(), sc)

		_, err := r.register(context.Background(), sc, tokenCredential())
		Expect(err).NotTo(HaveOccurred())
		secret := readGatewaySecret(GinkgoT(), r.Client, sc.Name)
		Expect(secret.Labels).To(HaveKeyWithValue(multicluster.SpokeClusterManagedByLabel, multicluster.SpokeClusterManagedByValue))
		Expect(secret.Labels).To(HaveKeyWithValue(multicluster.SpokeClusterNamespaceLabel, sc.Namespace))
		Expect(secret.Labels).NotTo(HaveKey(multicluster.SpokeClusterNameLabel))
		Expect(secret.Annotations).To(HaveKeyWithValue(secretOwnerAnnotation, sc.Namespace+"/"+sc.Name),
			"the owner annotation is then the only record of the name")
	})
})
