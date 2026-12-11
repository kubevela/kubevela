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

package credential

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
)

const tokenKubeconfig = `apiVersion: v1
kind: Config
current-context: spoke
clusters:
- name: spoke
  cluster:
    server: https://spoke.example.com:6443
    certificate-authority-data: Y2FkYXRh
users:
- name: spoke
  user:
    token: super-secret-token
contexts:
- name: spoke
  context:
    cluster: spoke
    user: spoke
`

const certKubeconfig = `apiVersion: v1
kind: Config
current-context: spoke
clusters:
- name: spoke
  cluster:
    server: https://spoke.example.com:6443
    certificate-authority-data: Y2FkYXRh
users:
- name: spoke
  user:
    client-certificate-data: Y2VydA==
    client-key-data: a2V5
contexts:
- name: spoke
  context:
    cluster: spoke
    user: spoke
`

const execKubeconfig = `apiVersion: v1
kind: Config
current-context: spoke
clusters:
- name: spoke
  cluster:
    server: https://spoke.example.com:6443
    certificate-authority-data: Y2FkYXRh
users:
- name: spoke
  user:
    exec:
      apiVersion: client.authentication.k8s.io/v1beta1
      command: aws
contexts:
- name: spoke
  context:
    cluster: spoke
    user: spoke
`

// execUserKubeconfig builds a kubeconfig whose user carries the given extra
// fields (already indented) and, when command is non-empty, an exec block.
func execUserKubeconfig(userFields, command string) string {
	exec := ""
	if command != "" {
		exec = "    exec:\n      apiVersion: client.authentication.k8s.io/v1beta1\n      command: " + command + "\n"
	}
	return `apiVersion: v1
kind: Config
current-context: spoke
clusters:
- name: spoke
  cluster:
    server: https://spoke.example.com:6443
    certificate-authority-data: Y2FkYXRh
users:
- name: spoke
  user:
` + userFields + exec + `contexts:
- name: spoke
  context:
    cluster: spoke
    user: spoke
`
}

const filePathCAKubeconfig = `apiVersion: v1
kind: Config
current-context: spoke
clusters:
- name: spoke
  cluster:
    server: https://spoke.example.com:6443
    certificate-authority: /etc/ca/spoke.crt
users:
- name: spoke
  user:
    token: tok
contexts:
- name: spoke
  context:
    cluster: spoke
    user: spoke
`

const invalidYAMLKubeconfig = `not: valid: yaml: [structure`

const noCurrentContextKubeconfig = `apiVersion: v1
kind: Config
clusters:
- name: spoke
  cluster:
    server: https://spoke.example.com:6443
users:
- name: spoke
  user:
    token: tok
contexts:
- name: spoke
  context:
    cluster: spoke
    user: spoke
`

const danglingContextKubeconfig = `apiVersion: v1
kind: Config
current-context: ghost
clusters:
- name: spoke
  cluster:
    server: https://spoke.example.com:6443
users:
- name: spoke
  user:
    token: tok
contexts:
- name: spoke
  context:
    cluster: spoke
    user: spoke
`

const unknownClusterKubeconfig = `apiVersion: v1
kind: Config
current-context: spoke
clusters:
- name: other
  cluster:
    server: https://other.example.com:6443
users:
- name: spoke
  user:
    token: tok
contexts:
- name: spoke
  context:
    cluster: spoke
    user: spoke
`

const unknownUserKubeconfig = `apiVersion: v1
kind: Config
current-context: spoke
clusters:
- name: spoke
  cluster:
    server: https://spoke.example.com:6443
users:
- name: other
  user:
    token: tok
contexts:
- name: spoke
  context:
    cluster: spoke
    user: spoke
`

func newFakeClient(t GinkgoTInterface, objs ...runtime.Object) *fake.ClientBuilder {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatalf("add corev1 to scheme: %v", err)
	}
	return fake.NewClientBuilder().WithScheme(scheme)
}

func kubeconfigSecret(ns, name, key, data string) *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
		Data:       map[string][]byte{key: []byte(data)},
	}
}

var _ = It("KubeconfigProviderToken", func() {
	t := GinkgoT()
	secret := kubeconfigSecret("vela-system", "spoke-kc", DefaultKubeconfigSecretKey, tokenKubeconfig)
	cli := newFakeClient(t).WithObjects(secret).Build()
	sc := &v1beta1.SpokeCluster{
		ObjectMeta: metav1.ObjectMeta{Name: "spoke", Namespace: "vela-system"},
		Spec: v1beta1.SpokeClusterSpec{
			Credential: v1beta1.CredentialSpec{
				Type:       v1beta1.CredentialTypeKubeconfig,
				Kubeconfig: &v1beta1.KubeconfigCredential{SecretRef: v1beta1.SecretKeyRef{Name: "spoke-kc"}},
			},
		},
	}
	m, err := NewKubeconfigProvider().Materialize(context.Background(), cli, sc)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if m.Endpoint != "https://spoke.example.com:6443" {
		t.Fatalf("endpoint = %q", m.Endpoint)
	}
	if m.Token != "super-secret-token" {
		t.Fatalf("token = %q", m.Token)
	}
	if string(m.CAData) != "cadata" {
		t.Fatalf("ca = %q", string(m.CAData))
	}
	if m.HasClientCert() {
		t.Fatal("token kubeconfig should not carry a client cert")
	}
	if !m.NextRefresh.IsZero() {
		t.Fatal("static kubeconfig should not schedule a refresh")
	}
	if m.ProxyURL != "" {
		t.Fatalf("proxy-url = %q, want empty", m.ProxyURL)
	}
})

var _ = It("KubeconfigProviderClientCert", func() {
	t := GinkgoT()
	secret := kubeconfigSecret("vela-system", "spoke-kc", DefaultKubeconfigSecretKey, certKubeconfig)
	cli := newFakeClient(t).WithObjects(secret).Build()
	sc := &v1beta1.SpokeCluster{
		ObjectMeta: metav1.ObjectMeta{Name: "spoke", Namespace: "vela-system"},
		Spec: v1beta1.SpokeClusterSpec{
			Credential: v1beta1.CredentialSpec{
				Type:       v1beta1.CredentialTypeKubeconfig,
				Kubeconfig: &v1beta1.KubeconfigCredential{SecretRef: v1beta1.SecretKeyRef{Name: "spoke-kc"}},
			},
		},
	}
	m, err := NewKubeconfigProvider().Materialize(context.Background(), cli, sc)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !m.HasClientCert() {
		t.Fatal("cert kubeconfig should carry a client cert pair")
	}
	if m.Token != "" {
		t.Fatalf("cert kubeconfig should not carry a token, got %q", m.Token)
	}
	if !m.NextRefresh.IsZero() {
		t.Fatal("static kubeconfig should not schedule a refresh")
	}
})

var _ = It("KubeconfigProviderResolutionErrors", func() {
	t := GinkgoT()
	baseSC := func() *v1beta1.SpokeCluster {
		return &v1beta1.SpokeCluster{
			ObjectMeta: metav1.ObjectMeta{Name: "spoke", Namespace: "vela-system"},
			Spec: v1beta1.SpokeClusterSpec{
				Credential: v1beta1.CredentialSpec{
					Type:       v1beta1.CredentialTypeKubeconfig,
					Kubeconfig: &v1beta1.KubeconfigCredential{SecretRef: v1beta1.SecretKeyRef{Name: "spoke-kc"}},
				},
			},
		}
	}
	nilArmSC := &v1beta1.SpokeCluster{
		ObjectMeta: metav1.ObjectMeta{Name: "spoke", Namespace: "vela-system"},
		Spec:       v1beta1.SpokeClusterSpec{Credential: v1beta1.CredentialSpec{Type: v1beta1.CredentialTypeKubeconfig}},
	}

	cases := map[string]struct {
		sc          *v1beta1.SpokeCluster
		secret      *corev1.Secret
		wantErrText string
	}{
		"nil kubeconfig arm": {
			sc:          nilArmSC,
			wantErrText: "credential.kubeconfig is required when type is kubeconfig",
		},
		"secret missing": {
			sc:          baseSC(),
			wantErrText: "failed to read kubeconfig secret vela-system/spoke-kc",
		},
		"key missing": {
			sc:          baseSC(),
			secret:      kubeconfigSecret("vela-system", "spoke-kc", "other-key", tokenKubeconfig),
			wantErrText: `kubeconfig secret vela-system/spoke-kc has no data at key "kubeconfig"`,
		},
		"key value empty": {
			sc:          baseSC(),
			secret:      kubeconfigSecret("vela-system", "spoke-kc", DefaultKubeconfigSecretKey, ""),
			wantErrText: `kubeconfig secret vela-system/spoke-kc has no data at key "kubeconfig"`,
		},
	}

	for name, tc := range cases {
		By(name, func() {
			builder := newFakeClient(t)
			if tc.secret != nil {
				builder = builder.WithObjects(tc.secret)
			}
			cli := builder.Build()
			_, err := NewKubeconfigProvider().Materialize(context.Background(), cli, tc.sc)
			if err == nil {
				t.Fatal("expected an error, got nil")
			}
			if !strings.Contains(err.Error(), tc.wantErrText) {
				t.Fatalf("error = %q, want substring %q", err.Error(), tc.wantErrText)
			}
		})
	}
})

var _ = It("MaterializeFromKubeconfigParseErrors", func() {
	t := GinkgoT()
	cases := map[string]struct {
		kubeconfig  string
		wantErrText string
	}{
		"invalid yaml": {
			kubeconfig:  invalidYAMLKubeconfig,
			wantErrText: "failed to parse kubeconfig",
		},
		"current-context unset": {
			kubeconfig:  noCurrentContextKubeconfig,
			wantErrText: `kubeconfig has no current-context ""`,
		},
		"current-context dangling": {
			kubeconfig:  danglingContextKubeconfig,
			wantErrText: `kubeconfig has no current-context "ghost"`,
		},
		"unknown cluster": {
			kubeconfig:  unknownClusterKubeconfig,
			wantErrText: `kubeconfig references unknown cluster "spoke"`,
		},
		"unknown user": {
			kubeconfig:  unknownUserKubeconfig,
			wantErrText: `kubeconfig references unknown user "spoke"`,
		},
		"exec credentials unsupported": {
			kubeconfig:  execKubeconfig,
			wantErrText: `exec credential helper "aws"; exec credentials are not supported for connect; use credential type "credentialProvider" with provider "aws" instead`,
		},
		"exec next to an embedded token rejected": {
			kubeconfig:  execUserKubeconfig("    token: static-token\n", "/usr/local/bin/aws-iam-authenticator"),
			wantErrText: `use credential type "credentialProvider" with provider "aws" instead`,
		},
		"exec next to an embedded cert rejected": {
			kubeconfig:  execUserKubeconfig("    client-certificate-data: Y2VydA==\n    client-key-data: a2V5\n", "kubelogin"),
			wantErrText: `use credential type "credentialProvider" with provider "azure" instead`,
		},
		"gke exec helper names the gcp provider": {
			kubeconfig:  execUserKubeconfig("", "gke-gcloud-auth-plugin"),
			wantErrText: `use credential type "credentialProvider" with provider "gcp" instead`,
		},
		"unknown exec plugin rejected without a provider name": {
			kubeconfig:  execUserKubeconfig("    token: static-token\n", "my-plugin"),
			wantErrText: `uses an exec credential plugin; exec credentials are not supported for connect`,
		},
		"pasted EKS token rejected": {
			kubeconfig:  execUserKubeconfig("    token: k8s-aws-v1.aHR0cHM6Ly9zdHM\n", ""),
			wantErrText: `carries an EKS token (prefix "k8s-aws-v1."), which expires in minutes and cannot be renewed from a kubeconfig; use credential type "credentialProvider" with provider "aws" instead`,
		},
		"file-path certificate-authority rejected": {
			kubeconfig:  filePathCAKubeconfig,
			wantErrText: "only inline certificate-authority-data is supported",
		},
		"ssrf metadata endpoint rejected": {
			kubeconfig: `apiVersion: v1
kind: Config
current-context: spoke
clusters:
- name: spoke
  cluster:
    server: https://169.254.169.254/latest/meta-data/
    certificate-authority-data: Y2FkYXRh
users:
- name: spoke
  user:
    token: tok
contexts:
- name: spoke
  context:
    cluster: spoke
    user: spoke
`,
			wantErrText: "not permitted",
		},
		"ssrf hub kubernetes.default.svc rejected": {
			kubeconfig: `apiVersion: v1
kind: Config
current-context: spoke
clusters:
- name: spoke
  cluster:
    server: https://kubernetes.default.svc
    certificate-authority-data: Y2FkYXRh
users:
- name: spoke
  user:
    token: tok
contexts:
- name: spoke
  context:
    cluster: spoke
    user: spoke
`,
			wantErrText: "not permitted",
		},
		"http scheme rejected": {
			kubeconfig: `apiVersion: v1
kind: Config
current-context: spoke
clusters:
- name: spoke
  cluster:
    server: http://172.25.0.2:6443
    certificate-authority-data: Y2FkYXRh
users:
- name: spoke
  user:
    token: tok
contexts:
- name: spoke
  context:
    cluster: spoke
    user: spoke
`,
			wantErrText: "must use https",
		},
	}
	for name, tc := range cases {
		By(name, func() {
			_, err := materializeFromKubeconfig([]byte(tc.kubeconfig))
			if err == nil {
				t.Fatal("expected an error, got nil")
			}
			if !strings.Contains(err.Error(), tc.wantErrText) {
				t.Fatalf("error = %q, want substring %q", err.Error(), tc.wantErrText)
			}
		})
	}
})

var _ = It("MaterializeFromKubeconfigPreservesServerName", func() {
	t := GinkgoT()
	// tls-server-name is a plain string (no file read) and must be carried into
	// the materialized credential so TLS verification uses the intended name.
	serverNameKubeconfig := `apiVersion: v1
kind: Config
current-context: spoke
clusters:
- name: spoke
  cluster:
    server: https://spoke.example.com:6443
    certificate-authority-data: Y2FkYXRh
    tls-server-name: api.internal.spoke
users:
- name: spoke
  user:
    token: tok
contexts:
- name: spoke
  context:
    cluster: spoke
    user: spoke
`
	m, err := materializeFromKubeconfig([]byte(serverNameKubeconfig))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if m.ServerName != "api.internal.spoke" {
		t.Fatalf("ServerName = %q, want api.internal.spoke", m.ServerName)
	}
})

var _ = It("MaterializeFromKubeconfigRejectsInsecureSkipTLSVerify", func() {
	t := GinkgoT()
	// insecure-skip-tls-verify would drop the CA and register an unverified
	// gateway Secret. Reject it even when certificate-authority-data is present.
	insecureSkipTLSKubeconfig := `apiVersion: v1
kind: Config
current-context: spoke
clusters:
- name: spoke
  cluster:
    server: https://spoke.example.com:6443
    certificate-authority-data: Y2FkYXRh
    insecure-skip-tls-verify: true
users:
- name: spoke
  user:
    token: tok
contexts:
- name: spoke
  context:
    cluster: spoke
    user: spoke
`
	_, err := materializeFromKubeconfig([]byte(insecureSkipTLSKubeconfig))
	if err == nil {
		t.Fatal("expected error for insecure-skip-tls-verify")
	}
	if !strings.Contains(err.Error(), "insecure-skip-tls-verify") {
		t.Fatalf("error %q should mention insecure-skip-tls-verify", err)
	}
})

var _ = It("MaterializeFromKubeconfigRejectsMissingCAData", func() {
	t := GinkgoT()
	noCAKubeconfig := `apiVersion: v1
kind: Config
current-context: spoke
clusters:
- name: spoke
  cluster:
    server: https://spoke.example.com:6443
users:
- name: spoke
  user:
    token: tok
contexts:
- name: spoke
  context:
    cluster: spoke
    user: spoke
`
	_, err := materializeFromKubeconfig([]byte(noCAKubeconfig))
	if err == nil {
		t.Fatal("expected error for missing certificate-authority-data")
	}
	if !strings.Contains(err.Error(), "certificate-authority-data") {
		t.Fatalf("error %q should mention certificate-authority-data", err)
	}
})

var _ = It("KubeconfigProviderSameNamespaceExplicit", func() {
	t := GinkgoT()
	// secretRef.namespace may be set explicitly when it matches the SpokeCluster
	// namespace. Cross-namespace values are rejected (see next case); empty falls
	// back to the SpokeCluster namespace.
	secret := kubeconfigSecret("vela-system", "spoke-kc", DefaultKubeconfigSecretKey, tokenKubeconfig)
	cli := newFakeClient(t).WithObjects(secret).Build()
	sc := &v1beta1.SpokeCluster{
		ObjectMeta: metav1.ObjectMeta{Name: "spoke", Namespace: "vela-system"},
		Spec: v1beta1.SpokeClusterSpec{
			Credential: v1beta1.CredentialSpec{
				Type: v1beta1.CredentialTypeKubeconfig,
				Kubeconfig: &v1beta1.KubeconfigCredential{
					SecretRef: v1beta1.SecretKeyRef{Name: "spoke-kc", Namespace: "vela-system"},
				},
			},
		},
	}
	m, err := NewKubeconfigProvider().Materialize(context.Background(), cli, sc)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if m.Endpoint != "https://spoke.example.com:6443" {
		t.Fatalf("endpoint = %q", m.Endpoint)
	}
})

var _ = It("KubeconfigProviderRejectsCrossNamespace", func() {
	t := GinkgoT()
	secret := kubeconfigSecret("other-ns", "spoke-kc", DefaultKubeconfigSecretKey, tokenKubeconfig)
	cli := newFakeClient(t).WithObjects(secret).Build()
	sc := &v1beta1.SpokeCluster{
		ObjectMeta: metav1.ObjectMeta{Name: "spoke", Namespace: "vela-system"},
		Spec: v1beta1.SpokeClusterSpec{
			Credential: v1beta1.CredentialSpec{
				Type: v1beta1.CredentialTypeKubeconfig,
				Kubeconfig: &v1beta1.KubeconfigCredential{
					SecretRef: v1beta1.SecretKeyRef{Name: "spoke-kc", Namespace: "other-ns"},
				},
			},
		},
	}
	_, err := NewKubeconfigProvider().Materialize(context.Background(), cli, sc)
	if err == nil {
		t.Fatal("expected cross-namespace secretRef to be rejected")
	}
	if !strings.Contains(err.Error(), "cross-namespace") {
		t.Fatalf("error %q should mention cross-namespace", err)
	}
})

func unsignedJWT(exp time.Time) string {
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none"}`))
	payload, _ := json.Marshal(map[string]int64{"exp": exp.Unix()})
	return header + "." + base64.RawURLEncoding.EncodeToString(payload) + ".sig"
}

func tokenKubeconfigWith(token string) string {
	return `apiVersion: v1
kind: Config
current-context: spoke
clusters:
- name: spoke
  cluster:
    server: https://spoke.example.com:6443
    certificate-authority-data: Y2FkYXRh
users:
- name: spoke
  user:
    token: ` + token + `
contexts:
- name: spoke
  context:
    cluster: spoke
    user: spoke
`
}

var _ = It("MaterializeFromKubeconfigSetsNextRefreshFromJWTExp", func() {
	t := GinkgoT()
	exp := time.Now().Add(10 * time.Minute).Truncate(time.Second)
	m, err := materializeFromKubeconfig([]byte(tokenKubeconfigWith(unsignedJWT(exp))))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := exp.Add(-kubeconfigRefreshLead)
	if m.NextRefresh.IsZero() {
		t.Fatal("JWT token should schedule a refresh")
	}
	if delta := m.NextRefresh.Sub(want); delta > time.Second || delta < -time.Second {
		t.Fatalf("NextRefresh = %v, want ~%v (delta %v)", m.NextRefresh, want, delta)
	}
})

var _ = It("MaterializeFromKubeconfigExpiredJWTLeavesRefreshUnset", func() {
	t := GinkgoT()
	m, err := materializeFromKubeconfig([]byte(tokenKubeconfigWith(unsignedJWT(time.Now().Add(-time.Minute)))))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !m.NextRefresh.IsZero() {
		t.Fatalf("expired JWT must leave NextRefresh unset (probe cadence), got %v", m.NextRefresh)
	}
})

var _ = It("MaterializeFromKubeconfigJWTInsideLeadWindowUsesHardExpiry", func() {
	t := GinkgoT()
	exp := time.Now().Add(30 * time.Second).Truncate(time.Second)
	m, err := materializeFromKubeconfig([]byte(tokenKubeconfigWith(unsignedJWT(exp))))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if m.NextRefresh.IsZero() {
		t.Fatal("JWT inside the lead window must schedule refresh at hard expiry, not leave NextRefresh unset")
	}
	if delta := m.NextRefresh.Sub(exp); delta > time.Second || delta < -time.Second {
		t.Fatalf("NextRefresh = %v, want hard expiry ~%v (delta %v)", m.NextRefresh, exp, delta)
	}
})

var _ = It("MaterializeFromKubeconfigSetsNextRefreshFromClientCertNotAfter", func() {
	t := GinkgoT()
	notAfter := time.Now().Add(30 * time.Minute).Truncate(time.Second)
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     notAfter,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create cert: %v", err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	kc := `apiVersion: v1
kind: Config
current-context: spoke
clusters:
- name: spoke
  cluster:
    server: https://spoke.example.com:6443
    certificate-authority-data: Y2FkYXRh
users:
- name: spoke
  user:
    client-certificate-data: ` + base64.StdEncoding.EncodeToString(certPEM) + `
    client-key-data: ` + base64.StdEncoding.EncodeToString(keyPEM) + `
contexts:
- name: spoke
  context:
    cluster: spoke
    user: spoke
`
	m, err := materializeFromKubeconfig([]byte(kc))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := notAfter.Add(-kubeconfigRefreshLead)
	if delta := m.NextRefresh.Sub(want); delta > time.Second || delta < -time.Second {
		t.Fatalf("NextRefresh = %v, want ~%v (delta %v)", m.NextRefresh, want, delta)
	}
})

func tokenKubeconfigWithProxy(proxy string) string {
	return `apiVersion: v1
kind: Config
current-context: spoke
clusters:
- name: spoke
  cluster:
    server: https://spoke.example.com:6443
    certificate-authority-data: Y2FkYXRh
    proxy-url: ` + proxy + `
users:
- name: spoke
  user:
    token: super-secret-token
contexts:
- name: spoke
  context:
    cluster: spoke
    user: spoke
`
}

var _ = It("MaterializeFromKubeconfigCopiesProxyURL", func() {
	t := GinkgoT()
	proxy := "http://10.0.0.1:8080"
	m, err := materializeFromKubeconfig([]byte(tokenKubeconfigWithProxy(proxy)))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if m.ProxyURL != proxy {
		t.Fatalf("ProxyURL = %q, want %q", m.ProxyURL, proxy)
	}
})

var _ = It("MaterializeFromKubeconfigRejectsBlockedProxyURL", func() {
	t := GinkgoT()
	_, err := materializeFromKubeconfig([]byte(tokenKubeconfigWithProxy("http://169.254.169.254/")))
	if err == nil {
		t.Fatal("expected proxy-url SSRF rejection")
	}
	if !strings.Contains(err.Error(), "proxy-url") {
		t.Fatalf("error %q should mention proxy-url", err)
	}
})

var _ = DescribeTable("CheckKubeconfigCredential",
	func(kubeconfig, wantErr string) {
		err := CheckKubeconfigCredential([]byte(kubeconfig))
		if wantErr == "" {
			Expect(err).NotTo(HaveOccurred())
			return
		}
		Expect(err).To(MatchError(ContainSubstring(wantErr)))
	},
	Entry("embedded token", tokenKubeconfig, ""),
	Entry("embedded client certificate and key", certKubeconfig, ""),
	Entry("cloud exec helper names the provider", execKubeconfig,
		`exec credential helper "aws"; exec credentials are not supported for connect; use credential type "credentialProvider" with provider "aws" instead`),
	Entry("exec next to an embedded token", execUserKubeconfig("    token: static-token\n", "kubelogin"),
		`use credential type "credentialProvider" with provider "azure" instead`),
	Entry("unknown exec plugin", execUserKubeconfig("", "my-plugin"), "uses an exec credential plugin"),
	Entry("pasted EKS token", execUserKubeconfig("    token: k8s-aws-v1.aHR0cHM6Ly9zdHM\n", ""),
		`carries an EKS token (prefix "k8s-aws-v1.")`),
	Entry("no embedded credential", execUserKubeconfig("    token-file: /var/run/token\n", ""),
		`has no embedded token or client cert/key`),
	Entry("client certificate without its key", execUserKubeconfig("    client-certificate-data: Y2VydA==\n", ""),
		`has no embedded token or client cert/key`),
	Entry("invalid yaml", invalidYAMLKubeconfig, "failed to parse kubeconfig"),
	Entry("dangling current-context", danglingContextKubeconfig, `kubeconfig has no current-context "ghost"`),
	Entry("unknown user", unknownUserKubeconfig, `kubeconfig references unknown user "spoke"`),
)

var _ = It("CheckKubeconfigCredentialKeepsTheTokenOutOfTheMessage", func() {
	err := CheckKubeconfigCredential([]byte(execUserKubeconfig("    token: k8s-aws-v1.do-not-echo\n", "")))
	Expect(err).To(HaveOccurred())
	Expect(err.Error()).NotTo(ContainSubstring("do-not-echo"))
})
