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
	"encoding/base64"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/spokecluster/credential"
)

const endpointTypeLabel = "cluster.core.oam.dev/cluster-endpoint-type"

// sourceKubeconfig is a kubeconfig Secret the real kubeconfig provider accepts. userYAML
// is the body of the user entry, already indented.
func sourceKubeconfig(namespace, name, userYAML string) *corev1.Secret {
	kubeconfig := `apiVersion: v1
kind: Config
current-context: spoke
clusters:
- name: spoke
  cluster:
    server: https://10.0.0.5:6443
    certificate-authority-data: ` + base64.StdEncoding.EncodeToString([]byte("ca-pem")) + `
users:
- name: spoke
  user:
` + userYAML + `contexts:
- name: spoke
  context:
    cluster: spoke
    user: spoke
`
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
		Data:       map[string][]byte{"kubeconfig": []byte(kubeconfig)},
	}
}

func wantStaticSecret(t GinkgoTInterface, secret *corev1.Secret, credType string, want map[string]string) {
	t.Helper()
	if got := secret.Labels[credentialTypeLabel]; got != credType {
		t.Errorf("credential-type label = %q, want %q", got, credType)
	}
	if _, ok := secret.Labels[endpointTypeLabel]; ok {
		t.Errorf("a static gateway secret must not carry the provider endpoint-type label")
	}
	for _, key := range []string{"provider", "provider-config"} {
		if _, ok := secret.Data[key]; ok {
			t.Errorf("a kubeconfig spoke must not write %q: it is not a cluster-gateway provider", key)
		}
	}
	if len(secret.Data) != len(want) {
		t.Errorf("gateway secret keys = %v, want %d keys", keysOf(secret.Data), len(want))
	}
	for key, value := range want {
		if got := string(secret.Data[key]); got != value {
			t.Errorf("data[%q] = %q, want %q", key, got, value)
		}
	}
}

// A kubeconfig spoke, end to end through the real kubeconfig provider: it reads the
// source Secret and writes a static gateway Secret.
var _ = It("ReconcileKubeconfigWritesStaticSecret", func() {
	t := GinkgoT()
	cases := map[string]struct {
		user     string
		credType string
		want     map[string]string
	}{
		"token": {
			user:     "    token: static-token\n",
			credType: "ServiceAccountToken",
			want:     map[string]string{"endpoint": "https://10.0.0.5:6443", "ca.crt": "ca-pem", "token": "static-token"},
		},
		"client certificate": {
			user: "    client-certificate-data: " + base64.StdEncoding.EncodeToString([]byte("cert-pem")) + "\n" +
				"    client-key-data: " + base64.StdEncoding.EncodeToString([]byte("key-pem")) + "\n",
			credType: "X509Certificate",
			want:     map[string]string{"endpoint": "https://10.0.0.5:6443", "ca.crt": "ca-pem", "tls.crt": "cert-pem", "tls.key": "key-pem"},
		},
	}
	for name, tc := range cases {
		By(name, func() {
			sc := connectableSpoke("spoke-a")
			r := connectedReconciler(t, sc)
			r.Providers = credential.DefaultRegistry()
			if err := r.Create(context.Background(), sourceKubeconfig(sc.Namespace, "spoke-a-kubeconfig", tc.user)); err != nil {
				t.Fatalf("create source secret: %v", err)
			}

			if _, err := reconcileOnce(t, r, sc); err != nil {
				t.Fatalf("reconcile failed: %v", err)
			}
			wantStaticSecret(t, readGatewaySecret(t, r.Client, sc.Name), tc.credType, tc.want)

			latest := readSpoke(t, r, sc)
			wantCondition(t, latest, v1beta1.SpokeClusterConditionCredentialValid, metav1.ConditionTrue, reasonMaterialized)
			wantCondition(t, latest, v1beta1.SpokeClusterConditionRegistered, metav1.ConditionTrue, reasonSecretMaterialized)
			wantCondition(t, latest, v1beta1.SpokeClusterConditionConnected, metav1.ConditionTrue, reasonProbeSucceeded)
		})
	}
})

// A kubeconfig spoke is held to the kubeconfig rules at reconcile, including the exec
// and EKS token rejections.
var _ = It("ReconcileKubeconfigRejections", func() {
	t := GinkgoT()
	cases := map[string]struct {
		user    string
		wantMsg string
	}{
		"exec block":       {"    token: static-token\n    exec:\n      apiVersion: client.authentication.k8s.io/v1beta1\n      command: aws\n", `provider "aws" instead`},
		"pasted EKS token": {"    token: k8s-aws-v1.aHR0cHM6Ly9zdHM\n", "carries an EKS token"},
	}
	for name, tc := range cases {
		By(name, func() {
			sc := connectableSpoke("spoke-a")
			r := connectedReconciler(t, sc)
			r.Providers = credential.DefaultRegistry()
			if err := r.Create(context.Background(), sourceKubeconfig(sc.Namespace, "spoke-a-kubeconfig", tc.user)); err != nil {
				t.Fatalf("create source secret: %v", err)
			}
			if _, err := reconcileOnce(t, r, sc); err == nil {
				t.Fatalf("a rejected kubeconfig must fail the pass")
			}
			latest := readSpoke(t, r, sc)
			wantCondition(t, latest, v1beta1.SpokeClusterConditionCredentialValid, metav1.ConditionFalse, reasonMaterializeFailed)
			cond := meta.FindStatusCondition(latest.Status.Conditions, v1beta1.SpokeClusterConditionCredentialValid)
			if cond == nil || !strings.Contains(cond.Message, tc.wantMsg) {
				t.Errorf("message = %v, want it to contain %q", cond, tc.wantMsg)
			}
			if secretExists(t, r.Client, sc.Name) {
				t.Errorf("no gateway secret may be written for a rejected kubeconfig")
			}
		})
	}
})

// Switching one SpokeCluster between the kubeconfig arm and the credentialProvider arm
// rewrites the gateway Secret completely each way: nothing of the other shape
// survives.
var _ = It("ReconcileSwitchKubeconfigAndProvider", func() {
	t := GinkgoT()
	sc := connectableSpoke("spoke-a")
	r := connectedReconciler(t, sc)
	r.Providers = credential.DefaultRegistry()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	r.credentials = newCredentialCache(ctx, DefaultCredentialCacheTTL)
	if err := r.Create(context.Background(), sourceKubeconfig(sc.Namespace, "spoke-a-kubeconfig", "    token: static-token\n")); err != nil {
		t.Fatalf("create source secret: %v", err)
	}
	static := map[string]string{"endpoint": "https://10.0.0.5:6443", "ca.crt": "ca-pem", "token": "static-token"}
	kubeconfigCred := *sc.Spec.Credential.DeepCopy()
	awsCred := providerSpoke("spoke-a").Spec.Credential

	setCredential := func(cred v1beta1.CredentialSpec) {
		latest := readSpoke(t, r, sc)
		latest.Spec.Credential = *cred.DeepCopy()
		latest.Generation++
		if err := r.Update(context.Background(), latest); err != nil {
			t.Fatalf("update credential: %v", err)
		}
	}
	pass := func(step string) *v1beta1.SpokeCluster {
		if _, err := reconcileOnce(t, r, sc); err != nil {
			t.Fatalf("%s: reconcile failed: %v", step, err)
		}
		return readSpoke(t, r, sc)
	}

	latest := pass("kubeconfig")
	wantStaticSecret(t, readGatewaySecret(t, r.Client, sc.Name), "ServiceAccountToken", static)
	wantCondition(t, latest, v1beta1.SpokeClusterConditionCredentialValid, metav1.ConditionTrue, reasonMaterialized)

	setCredential(awsCred)
	latest = pass("to provider aws")
	wantProviderSecret(t, readGatewaySecret(t, r.Client, sc.Name))
	wantCondition(t, latest, v1beta1.SpokeClusterConditionCredentialValid, metav1.ConditionTrue, reasonProviderResolved)

	setCredential(kubeconfigCred)
	latest = pass("back to kubeconfig")
	wantStaticSecret(t, readGatewaySecret(t, r.Client, sc.Name), "ServiceAccountToken", static)
	wantCondition(t, latest, v1beta1.SpokeClusterConditionCredentialValid, metav1.ConditionTrue, reasonMaterialized)
})
