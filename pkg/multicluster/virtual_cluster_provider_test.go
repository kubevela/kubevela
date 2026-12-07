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
	"testing"

	"github.com/stretchr/testify/require"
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

// A provider Secret carries no endpoint key. kubevela's own reader must not fail on it.
// It shows the endpoint-type label value where the endpoint would be, as it does for any
// Secret with that label.
func TestNewVirtualClusterFromProviderSecret(t *testing.T) {
	vc, err := NewVirtualClusterFromSecret(providerGatewaySecret("vela-system"))
	require.NoError(t, err)
	require.Equal(t, "spoke-b", vc.Name)
	require.Equal(t, "Provider", string(vc.Type))
	require.Equal(t, "Const", vc.EndPoint)
	require.True(t, vc.Accepted)
}

func providerTestClient(t *testing.T, namespace string) client.Client {
	t.Helper()
	scheme := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(scheme))
	require.NoError(t, clusterv1.AddToScheme(scheme))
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

// `vela cluster list`, addon cluster selection and shell completion list clusters through
// cluster-gateway's VirtualClusterClient at the module version pinned in go.mod, which
// predates the Provider type. It refuses a Secret that has neither an endpoint key nor
// the endpoint-type label, and List skips what it refuses. The Const label is what gets a
// provider spoke listed.
func TestClusterClientListsProviderSecret(t *testing.T) {
	const namespace = "vela-system"
	cli := providerTestClient(t, namespace)
	old := ClusterGatewaySecretNamespace
	ClusterGatewaySecretNamespace = namespace
	defer func() { ClusterGatewaySecretNamespace = old }()

	clusters, err := NewClusterClient(cli).List(context.Background())
	require.NoError(t, err)
	endpoints := map[string]string{}
	credTypes := map[string]string{}
	for _, cluster := range clusters.Items {
		endpoints[cluster.Name] = cluster.Spec.Endpoint
		credTypes[cluster.Name] = string(cluster.Spec.CredentialType)
	}
	require.Equal(t, "https://10.0.0.12:6443", endpoints["spoke-a"])
	require.Contains(t, endpoints, "spoke-b", "the provider spoke must be listed")
	require.Equal(t, "Const", endpoints["spoke-b"], "no endpoint key: the ENDPOINT column shows the endpoint type")
	require.Equal(t, "Provider", credTypes["spoke-b"])

	// A label selector, as a topology policy with clusterLabelSelector uses.
	selected, err := NewClusterClient(cli).List(context.Background(),
		client.MatchingLabels{"region": "us-west-2"})
	require.NoError(t, err)
	var names []string
	for _, cluster := range selected.Items {
		names = append(names, cluster.Name)
	}
	require.Equal(t, []string{"spoke-b"}, names)

	// kubevela's own reader lists it too.
	vcs, err := ListVirtualClusters(context.Background(), cli)
	require.NoError(t, err)
	own := map[string]bool{}
	for _, vc := range vcs {
		own[vc.Name] = true
	}
	require.True(t, own["spoke-b"])
}

// A topology policy that names its clusters checks each one with
// NewClusterClient(cli).Get(name) (pkg/policy/topology.go). That must find a provider
// spoke, or an Application could not be dispatched to it.
func TestClusterClientGetsProviderSecret(t *testing.T) {
	const namespace = "vela-system"
	cli := providerTestClient(t, namespace)
	old := ClusterGatewaySecretNamespace
	ClusterGatewaySecretNamespace = namespace
	defer func() { ClusterGatewaySecretNamespace = old }()

	cluster, err := NewClusterClient(cli).Get(context.Background(), "spoke-b")
	require.NoError(t, err)
	require.Equal(t, "spoke-b", cluster.Name)
	require.Equal(t, "Provider", string(cluster.Spec.CredentialType))

	vc, err := GetVirtualCluster(context.Background(), cli, "spoke-b")
	require.NoError(t, err)
	require.Equal(t, "spoke-b", vc.Name)

	// Without the label the pinned client refuses the Secret. This is the reason the
	// controller writes it.
	bare := providerGatewaySecret(namespace)
	bare.Name = "spoke-c"
	delete(bare.Labels, clustercommon.LabelKeyClusterEndpointType)
	require.NoError(t, cli.Create(context.Background(), bare))
	_, err = NewClusterClient(cli).Get(context.Background(), "spoke-c")
	require.Error(t, err)
}
