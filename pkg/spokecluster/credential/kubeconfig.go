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
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"path"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apitypes "k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
)

// kubeconfigRefreshLead is how long before a JWT exp or client-cert NotAfter the
// controller rematerializes. It keeps projected SA tokens and short-lived certs
// from being served into their last two minutes, and lets an ExternalSecret
// rotation land before the previous credential dies.
const kubeconfigRefreshLead = 2 * time.Minute

// DefaultKubeconfigSecretKey is the Secret data key used when the credential does not name one.
const DefaultKubeconfigSecretKey = "kubeconfig"

// KubeconfigProvider resolves connectivity from a static kubeconfig held in a hub Secret.
// It performs no refresh: the resolved credential lives as long as the source kubeconfig does.
type KubeconfigProvider struct{}

// NewKubeconfigProvider builds a static kubeconfig provider.
func NewKubeconfigProvider() *KubeconfigProvider { return &KubeconfigProvider{} }

// Type returns the kubeconfig credential type.
func (p *KubeconfigProvider) Type() v1beta1.CredentialType { return v1beta1.CredentialTypeKubeconfig }

// Materialize reads the referenced Secret, parses the kubeconfig, and extracts the current
// context's endpoint, CA, and auth (bearer token or client cert/key).
func (p *KubeconfigProvider) Materialize(ctx context.Context, cli client.Reader, sc *v1beta1.SpokeCluster) (*Materialized, error) {
	if sc.Spec.Credential.Type != v1beta1.CredentialTypeKubeconfig {
		return nil, fmt.Errorf("credential is not a kubeconfig credential (type %q)", sc.Spec.Credential.Type)
	}
	if sc.Spec.Credential.Kubeconfig == nil {
		return nil, fmt.Errorf("credential.kubeconfig is required when type is kubeconfig")
	}
	ref := sc.Spec.Credential.Kubeconfig.SecretRef
	if ref.Name == "" {
		return nil, fmt.Errorf("kubeconfig secretRef.name is required")
	}
	ns := ref.Namespace
	if ns == "" {
		ns = sc.Namespace
	} else if ns != sc.Namespace {
		// Defense in depth for the webhook's same-namespace policy: a SpokeCluster
		// admitted before that check existed, or with the webhook disabled, must
		// still not be able to coerce a cross-namespace Secret read.
		return nil, fmt.Errorf("cross-namespace kubeconfig secretRef is not permitted (SpokeCluster is in %q, secretRef.namespace is %q)", sc.Namespace, ns)
	}
	key := ref.Key
	if key == "" {
		key = DefaultKubeconfigSecretKey
	}

	secret := &corev1.Secret{}
	if err := cli.Get(ctx, apitypes.NamespacedName{Name: ref.Name, Namespace: ns}, secret); err != nil {
		return nil, fmt.Errorf("failed to read kubeconfig secret %s/%s: %w", ns, ref.Name, err)
	}
	raw, ok := secret.Data[key]
	if !ok || len(raw) == 0 {
		return nil, fmt.Errorf("kubeconfig secret %s/%s has no data at key %q", ns, ref.Name, key)
	}
	return materializeFromKubeconfig(raw)
}

// materializeFromKubeconfig parses raw kubeconfig bytes into a Materialized credential using the
// kubeconfig's current context.
func materializeFromKubeconfig(raw []byte) (*Materialized, error) {
	cfg, err := clientcmd.Load(raw)
	if err != nil {
		return nil, fmt.Errorf("failed to parse kubeconfig: %w", err)
	}
	ctxName := cfg.CurrentContext
	kubeCtx, ok := cfg.Contexts[ctxName]
	if !ok {
		return nil, fmt.Errorf("kubeconfig has no current-context %q", ctxName)
	}
	cluster, ok := cfg.Clusters[kubeCtx.Cluster]
	if !ok {
		return nil, fmt.Errorf("kubeconfig references unknown cluster %q", kubeCtx.Cluster)
	}
	authInfo, ok := cfg.AuthInfos[kubeCtx.AuthInfo]
	if !ok {
		return nil, fmt.Errorf("kubeconfig references unknown user %q", kubeCtx.AuthInfo)
	}

	// A file-path certificate-authority cannot be honored here: the kubeconfig
	// arrives as Secret data, so the path refers to the machine that produced the
	// kubeconfig, not the hub controller's filesystem, and reading a
	// Secret-supplied path would be an untrusted file read. Reject it rather than
	// silently dropping the trust anchor (which would leave CAData empty and skip
	// verification). This matches how exec and file-path auth credentials are
	// rejected below; connect requires inline certificate-authority-data.
	if cluster.CertificateAuthority != "" {
		return nil, fmt.Errorf("kubeconfig cluster %q uses a file-path certificate-authority; only inline certificate-authority-data is supported for connect", kubeCtx.Cluster)
	}

	if err := ValidateSpokeEndpoint(cluster.Server); err != nil {
		return nil, err
	}
	if err := ValidateSpokeProxyURL(cluster.ProxyURL); err != nil {
		return nil, err
	}

	// insecure-skip-tls-verify would register a gateway Secret with no ca.crt.
	// cluster-gateway treats a missing CA as skip-verify, so admitting that flag
	// silently turns TLS off for the spoke hop. Refuse it; operators who need an
	// exception must put a real CA in the kubeconfig instead.
	if cluster.InsecureSkipTLSVerify {
		return nil, fmt.Errorf("kubeconfig cluster %q sets insecure-skip-tls-verify; connect requires TLS verification with inline certificate-authority-data", kubeCtx.Cluster)
	}
	if len(cluster.CertificateAuthorityData) == 0 {
		return nil, fmt.Errorf("kubeconfig cluster %q has no certificate-authority-data; connect requires an inline CA bundle so cluster-gateway can verify the spoke API server", kubeCtx.Cluster)
	}

	if err := checkEmbeddedCredential(kubeCtx.AuthInfo, authInfo); err != nil {
		return nil, err
	}

	m := &Materialized{
		Endpoint:   cluster.Server,
		CAData:     cluster.CertificateAuthorityData,
		ServerName: cluster.TLSServerName,
		ProxyURL:   cluster.ProxyURL,
	}
	if authInfo.Token != "" {
		m.Token = authInfo.Token
	} else {
		m.ClientCertData = authInfo.ClientCertificateData
		m.ClientKeyData = authInfo.ClientKeyData
	}
	if expiry := kubeconfigCredentialExpiry(m.Token, m.ClientCertData); !expiry.IsZero() {
		now := time.Now()
		refreshAt := expiry.Add(-kubeconfigRefreshLead)
		switch {
		case refreshAt.After(now):
			// Plenty of life left: rematerialize two minutes before expiry.
			m.NextRefresh = refreshAt
		case expiry.After(now):
			// Inside the lead window but not dead yet. Schedule the hard
			// expiry so a 10-minute probe interval cannot leave this token
			// in the gateway Secret after it stops working. Setting
			// NextRefresh to now would floor at minRequeue and busy-loop.
			m.NextRefresh = expiry
		}
		// Already expired: leave NextRefresh zero. The credential is
		// uncacheable and the next pass follows the probe interval.
	}
	return m, nil
}

// CheckKubeconfigCredential checks the user of a kubeconfig's current context
// the way reconcile does, without the endpoint and CA checks (which resolve
// DNS): it refuses an exec block, a pasted EKS token, and a user with no
// embedded token or client certificate and key. The admission webhook calls it
// on the referenced Secret's kubeconfig.
func CheckKubeconfigCredential(raw []byte) error {
	cfg, err := clientcmd.Load(raw)
	if err != nil {
		return fmt.Errorf("failed to parse kubeconfig: %w", err)
	}
	kubeCtx, ok := cfg.Contexts[cfg.CurrentContext]
	if !ok {
		return fmt.Errorf("kubeconfig has no current-context %q", cfg.CurrentContext)
	}
	authInfo, ok := cfg.AuthInfos[kubeCtx.AuthInfo]
	if !ok {
		return fmt.Errorf("kubeconfig references unknown user %q", kubeCtx.AuthInfo)
	}
	return checkEmbeddedCredential(kubeCtx.AuthInfo, authInfo)
}

// checkEmbeddedCredential accepts only a credential that is inside the file:
// a token, or a client certificate and key.
func checkEmbeddedCredential(user string, authInfo *clientcmdapi.AuthInfo) error {
	// An exec block is refused even next to an embedded token or certificate:
	// honoring the embedded one would silently ignore what the user asked for,
	// and nothing on the hub runs exec plugins.
	if authInfo.Exec != nil {
		return execCredentialError(user, authInfo.Exec.Command)
	}
	// A pasted EKS token is a presigned STS URL good for 15 minutes. Nothing
	// here can renew it, so accepting it registers a spoke that stops working
	// a quarter of an hour later.
	if strings.HasPrefix(authInfo.Token, eksTokenPrefix) {
		return fmt.Errorf("kubeconfig user %q carries an EKS token (prefix %q), which expires in minutes and cannot be renewed from a kubeconfig; %s",
			user, eksTokenPrefix, useProviderHint("aws"))
	}
	if authInfo.Token == "" && (len(authInfo.ClientCertificateData) == 0 || len(authInfo.ClientKeyData) == 0) {
		return fmt.Errorf("kubeconfig user %q has no embedded token or client cert/key; exec and file-path credentials are not supported for connect", user)
	}
	return nil
}

// eksTokenPrefix marks a token minted by `aws eks get-token`.
const eksTokenPrefix = "k8s-aws-v1."

// cloudExecHelpers maps the exec commands of the well-known cloud credential
// helpers to the credential provider that replaces them.
var cloudExecHelpers = map[string]string{
	"aws":                    "aws",
	"aws-iam-authenticator":  "aws",
	"gke-gcloud-auth-plugin": "gcp",
	"kubelogin":              "azure",
}

// execCredentialError builds the rejection for a kubeconfig user with an exec
// block. When the command is a known cloud helper it names the provider to use.
func execCredentialError(user, command string) error {
	// A kubeconfig written on Windows may carry a backslash path and an .exe
	// suffix; neither changes which helper it is.
	base := path.Base(strings.ReplaceAll(command, `\`, "/"))
	base = strings.TrimSuffix(base, ".exe")
	if provider, ok := cloudExecHelpers[base]; ok {
		return fmt.Errorf("kubeconfig user %q uses the exec credential helper %q; exec credentials are not supported for connect; %s",
			user, base, useProviderHint(provider))
	}
	return fmt.Errorf("kubeconfig user %q uses an exec credential plugin; exec credentials are not supported for connect; "+
		"embed a ServiceAccount token or a client certificate and key, or use credential type \"credentialProvider\"", user)
}

// useProviderHint is the pointer every cloud-credential rejection ends with.
func useProviderHint(provider string) string {
	return fmt.Sprintf("use credential type \"credentialProvider\" with provider %q instead", provider)
}

// kubeconfigCredentialExpiry returns the soonest hard expiry encoded in the
// credential: JWT exp on a bearer token, or NotAfter on a client certificate.
// Opaque tokens and unparseable certs return zero so NextRefresh stays unset and
// the controller re-reads the source Secret every pass (the historical default).
func kubeconfigCredentialExpiry(token string, clientCertPEM []byte) time.Time {
	if exp := jwtExpiry(token); !exp.IsZero() {
		return exp
	}
	return clientCertNotAfter(clientCertPEM)
}

func jwtExpiry(token string) time.Time {
	parts := strings.Split(token, ".")
	if len(parts) < 2 {
		return time.Time{}
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		payload, err = base64.URLEncoding.DecodeString(parts[1])
		if err != nil {
			return time.Time{}
		}
	}
	var claims struct {
		Exp int64 `json:"exp"`
	}
	if json.Unmarshal(payload, &claims) != nil || claims.Exp <= 0 {
		return time.Time{}
	}
	return time.Unix(claims.Exp, 0)
}

func clientCertNotAfter(pemBytes []byte) time.Time {
	block, _ := pem.Decode(pemBytes)
	if block == nil {
		return time.Time{}
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return time.Time{}
	}
	return cert.NotAfter
}
