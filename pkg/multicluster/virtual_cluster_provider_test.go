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

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clusterv1 "open-cluster-management.io/api/cluster/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	clustercommon "github.com/oam-dev/cluster-gateway/pkg/common"
)

// providerGatewaySecret is the gateway Secret vela-cluster-core writes for a provider
// spoke: the Provider credential type, the Const endpoint type, the provider name and its
// config, and no endpoint key, CA or credential.
func providerGatewaySecret(namespace string) *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "spoke-b",
			Namespace: namespace,
			Labels: map[string]string{
				clustercommon.LabelKeyClusterCredentialType: "Provider",
				clustercommon.LabelKeyClusterEndpointType:   "Const",
				// A user label, as `vela cluster labels add` writes on the Secret.
				"region": "us-west-2",
			},
		},
		Type: corev1.SecretTypeOpaque,
		Data: map[string][]byte{
			"provider":        []byte("aws"),
			"provider-config": []byte(`{"clusterName":"atmos-spoke-b","region":"us-west-2"}`),
		},
	}
}

func providerTestClient(namespace string) client.Client {
	scheme := runtime.NewScheme()
	Expect(corev1.AddToScheme(scheme)).To(Succeed())
	Expect(clusterv1.AddToScheme(scheme)).To(Succeed())
	static := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "spoke-a",
			Namespace: namespace,
			Labels:    map[string]string{clustercommon.LabelKeyClusterCredentialType: "ServiceAccountToken"},
		},
		Data: map[string][]byte{"endpoint": []byte("https://10.0.0.12:6443"), "token": []byte("tok")},
	}
	return fake.NewClientBuilder().WithScheme(scheme).WithObjects(providerGatewaySecret(namespace), static).Build()
}

var _ = Describe("Provider spoke gateway Secret", func() {
	const namespace = "vela-system"

	// A provider Secret carries no endpoint key. kubevela's own reader must not fail on it.
	// It shows the endpoint-type label value where the endpoint would be, as it does for any
	// Secret with that label.
	It("is read by NewVirtualClusterFromSecret", func() {
		vc, err := NewVirtualClusterFromSecret(providerGatewaySecret(namespace))
		Expect(err).NotTo(HaveOccurred())
		Expect(vc.Name).To(Equal("spoke-b"))
		Expect(string(vc.Type)).To(Equal("Provider"))
		Expect(vc.EndPoint).To(Equal("Const"))
		Expect(vc.Accepted).To(BeTrue())
	})

	Context("through the cluster client", func() {
		var (
			cli   client.Client
			oldNS string
		)

		BeforeEach(func() {
			cli = providerTestClient(namespace)
			oldNS = ClusterGatewaySecretNamespace
			ClusterGatewaySecretNamespace = namespace
		})

		AfterEach(func() {
			ClusterGatewaySecretNamespace = oldNS
		})

		// `vela cluster list`, addon cluster selection and shell completion list clusters through
		// cluster-gateway's VirtualClusterClient at the module version pinned in go.mod, which
		// predates the Provider type. It refuses a Secret that has neither an endpoint key nor
		// the endpoint-type label, and List skips what it refuses. The Const label is what gets a
		// provider spoke listed.
		It("is listed", func() {
			clusters, err := NewClusterClient(cli).List(context.Background())
			Expect(err).NotTo(HaveOccurred())
			endpoints := map[string]string{}
			credTypes := map[string]string{}
			for _, cluster := range clusters.Items {
				endpoints[cluster.Name] = cluster.Spec.Endpoint
				credTypes[cluster.Name] = string(cluster.Spec.CredentialType)
			}
			Expect(endpoints).To(HaveKeyWithValue("spoke-a", "https://10.0.0.12:6443"))
			Expect(endpoints).To(HaveKey("spoke-b"), "the provider spoke must be listed")
			Expect(endpoints["spoke-b"]).To(Equal("Const"), "no endpoint key: the ENDPOINT column shows the endpoint type")
			Expect(credTypes["spoke-b"]).To(Equal("Provider"))

			// A label selector, as a topology policy with clusterLabelSelector uses.
			selected, err := NewClusterClient(cli).List(context.Background(),
				client.MatchingLabels{"region": "us-west-2"})
			Expect(err).NotTo(HaveOccurred())
			var names []string
			for _, cluster := range selected.Items {
				names = append(names, cluster.Name)
			}
			Expect(names).To(Equal([]string{"spoke-b"}))

			// kubevela's own reader lists it too.
			vcs, err := ListVirtualClusters(context.Background(), cli)
			Expect(err).NotTo(HaveOccurred())
			own := map[string]bool{}
			for _, vc := range vcs {
				own[vc.Name] = true
			}
			Expect(own["spoke-b"]).To(BeTrue())
		})

		// A topology policy that names its clusters checks each one with
		// NewClusterClient(cli).Get(name) (pkg/policy/topology.go). That must find a provider
		// spoke, or an Application could not be dispatched to it.
		It("is found by name", func() {
			cluster, err := NewClusterClient(cli).Get(context.Background(), "spoke-b")
			Expect(err).NotTo(HaveOccurred())
			Expect(cluster.Name).To(Equal("spoke-b"))
			Expect(string(cluster.Spec.CredentialType)).To(Equal("Provider"))

			vc, err := GetVirtualCluster(context.Background(), cli, "spoke-b")
			Expect(err).NotTo(HaveOccurred())
			Expect(vc.Name).To(Equal("spoke-b"))

			// Without the label the pinned client refuses the Secret. This is the reason the
			// controller writes it.
			bare := providerGatewaySecret(namespace)
			bare.Name = "spoke-c"
			delete(bare.Labels, clustercommon.LabelKeyClusterEndpointType)
			Expect(cli.Create(context.Background(), bare)).To(Succeed())
			_, err = NewClusterClient(cli).Get(context.Background(), "spoke-c")
			Expect(err).To(HaveOccurred())
		})
	})
})
