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

	. "github.com/onsi/ginkgo/v2"
	corev1 "k8s.io/api/core/v1"

	clusterv1alpha1 "github.com/oam-dev/cluster-gateway/pkg/apis/cluster/v1alpha1"
	"github.com/oam-dev/cluster-gateway/pkg/util/singleton"

	"github.com/oam-dev/kubevela/pkg/spokecluster/credential"
)

// secretControl hands one Secret to the cluster-gateway module's ClusterGateway storage.
type secretControl struct{ secret *corev1.Secret }

func (s secretControl) Get(context.Context, string) (*corev1.Secret, error) {
	return s.secret, nil
}

func (s secretControl) List(context.Context) ([]*corev1.Secret, error) {
	return []*corev1.Secret{s.secret}, nil
}

// serveFromOldGateway runs secret through the ClusterGateway Get of the cluster-gateway
// module pinned in go.mod, which predates the Provider credential type.
func serveFromOldGateway(secret *corev1.Secret) (*clusterv1alpha1.ClusterGateway, error) {
	singleton.SetSecretControl(secretControl{secret: secret})
	DeferCleanup(func() { singleton.SetSecretControl(nil) })
	obj, err := (&clusterv1alpha1.ClusterGateway{}).Get(context.Background(), secret.Name, nil)
	if err != nil {
		return nil, err
	}
	return obj.(*clusterv1alpha1.ClusterGateway), nil
}

// A cluster-gateway that does not know the Provider credential type must not serve a
// provider spoke as a static cluster: a static cluster with no ca.crt would skip TLS
// verification.
var _ = It("OldClusterGatewayDoesNotServeProviderSecret", func() {
	t := GinkgoT()
	sc := providerSpoke("spoke-b")
	r := providerReconciler(t, sc, nil)
	ref, err := credential.ProviderRefFor(sc.Spec.Credential)
	if err != nil {
		t.Fatalf("ProviderRefFor: %v", err)
	}
	if _, err := r.registerProvider(context.Background(), sc, ref); err != nil {
		t.Fatalf("registerProvider: %v", err)
	}
	secret := readGatewaySecret(t, r.Client, sc.Name)

	if gw, err := serveFromOldGateway(secret); err == nil {
		t.Errorf("the old cluster-gateway served the provider Secret as %+v, want a refusal", gw.Spec.Access)
	}

	// Even with an endpoint next to it, the Provider credential type itself is refused.
	withEndpoint := secret.DeepCopy()
	withEndpoint.Data["endpoint"] = []byte("https://spoke.example.com")
	gw, err := serveFromOldGateway(withEndpoint)
	if err == nil {
		t.Fatalf("the old cluster-gateway served a Provider Secret with an endpoint as %+v, want a refusal", gw.Spec.Access)
	}
	if !strings.Contains(err.Error(), "unrecognized secret credential type Provider") {
		t.Errorf("refusal = %v, want one naming the unrecognized Provider credential type", err)
	}
})

// The same path serves the static Secret register writes, so the refusal above is the
// credential type and not the harness.
var _ = It("OldClusterGatewayServesStaticSecret", func() {
	t := GinkgoT()
	sc := providerSpoke("spoke-b")
	r := providerReconciler(t, sc, nil)
	if _, err := r.register(context.Background(), sc, tokenCredential()); err != nil {
		t.Fatalf("register: %v", err)
	}

	gw, err := serveFromOldGateway(readGatewaySecret(t, r.Client, sc.Name))
	if err != nil {
		t.Fatalf("the old cluster-gateway refused a static Secret: %v", err)
	}
	if gw.Spec.Access.Credential == nil || gw.Spec.Access.Credential.Type != clusterv1alpha1.CredentialTypeServiceAccountToken {
		t.Errorf("credential = %+v, want ServiceAccountToken", gw.Spec.Access.Credential)
	}
})
