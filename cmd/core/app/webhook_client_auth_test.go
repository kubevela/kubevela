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

package app

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	ctrlwebhook "sigs.k8s.io/controller-runtime/pkg/webhook"

	"github.com/oam-dev/kubevela/cmd/core/app/options"
	"github.com/oam-dev/kubevela/pkg/utils/servingcert"
)

// testCA is a CA that signs client certs, as the one the API server's admission client cert
// comes from.
type testCA struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
	pem  []byte
}

func newTestCA(t *testing.T, name string) *testCA {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: name},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageCertSign, BasicConstraintsValid: true, IsCA: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	require.NoError(t, err)
	cert, err := x509.ParseCertificate(der)
	require.NoError(t, err)
	return &testCA{cert: cert, key: key, pem: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})}
}

// clientCert issues a client cert, as the kube-apiserver presents from its admission kubeconfig.
func (ca *testCA) clientCert(t *testing.T, cn string) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: cn},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.cert, &key.PublicKey, ca.key)
	require.NoError(t, err)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

// startWebhookServer starts the webhook server vela-core would start for cfg, on a free local
// port, with a serving cert in cfg.CertDir, and returns its address and the number of requests
// that reached its handler.
func startWebhookServer(t *testing.T, cfg *options.CoreOptions) (string, *atomic.Int32, ctrlwebhook.Server) {
	t.Helper()
	serving, err := servingcert.Generate([]string{"localhost"}, time.Now().Add(-time.Hour), time.Now().Add(time.Hour))
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(cfg.CertDir, servingcert.CertKey), serving[servingcert.CertKey], 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(cfg.CertDir, servingcert.KeyKey), serving[servingcert.KeyKey], 0o600))

	cfg.WebhookPort = freePort(t)
	opts, err := webhookServerOptions(cfg)
	require.NoError(t, err)
	opts.Host = "127.0.0.1"
	server := ctrlwebhook.NewServer(opts)
	reached := &atomic.Int32{}
	server.Register("/validating-core-oam-dev-v1beta1-applications", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		reached.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		// A bind or TLS failure is reported as itself, not as the wait below
		// timing out.
		if err := server.Start(ctx); err != nil && ctx.Err() == nil {
			t.Errorf("webhook server: %v", err)
		}
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(cfg.WebhookPort))
	require.Eventually(t, func() bool {
		conn, err := net.Dial("tcp", addr)
		if err == nil {
			_ = conn.Close()
		}
		return err == nil
	}, 10*time.Second, 20*time.Millisecond)
	return addr, reached, server
}

// post sends an AdmissionReview-shaped POST, presenting certs, and returns the status code.
func post(addr string, certs ...tls.Certificate) (int, error) {
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{
		InsecureSkipVerify: true, //nolint:gosec // the test checks the server's view of the client, not the server's cert
		Certificates:       certs,
	}}}
	resp, err := client.Post("https://"+addr+"/validating-core-oam-dev-v1beta1-applications", "application/json", strings.NewReader("{}"))
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	return resp.StatusCode, nil
}

// With --webhook-client-ca-file, only a caller presenting a client cert that CA signed, such as
// the kube-apiserver configured with an admission kubeconfig, reaches an admission handler: a
// pod that can reach the Service but holds no such cert is refused in the TLS handshake.
func TestWebhookServerRequiresAClientCertWhenAClientCAIsSet(t *testing.T) {
	apiserverCA := newTestCA(t, "apiserver-client-ca")
	other := newTestCA(t, "someone-else")
	cfg := options.NewCoreOptions()
	cfg.CertDir = t.TempDir()
	cfg.WebhookClientCAFile = filepath.Join(t.TempDir(), "client-ca.crt")
	require.NoError(t, os.WriteFile(cfg.WebhookClientCAFile, apiserverCA.pem, 0o600))
	addr, reached, server := startWebhookServer(t, cfg)

	_, err := post(addr)
	require.Error(t, err, "a caller without a client cert is refused")
	_, err = post(addr, other.clientCert(t, "intruder"))
	require.Error(t, err, "a caller with a client cert from another CA is refused")
	require.Zero(t, reached.Load(), "no unauthenticated request reaches a handler")

	code, err := post(addr, apiserverCA.clientCert(t, "kube-apiserver"))
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, code)
	require.EqualValues(t, 1, reached.Load())

	// vela-core's own readiness check of the webhook server, used before it sets the
	// failurePolicy, presents no cert and must still see the server as started.
	require.NoError(t, server.StartedChecker()(nil))
}

// Without the flag, nothing changes for existing installs: any caller is served.
func TestWebhookServerServesAnyCallerWithoutAClientCA(t *testing.T) {
	cfg := options.NewCoreOptions()
	cfg.CertDir = t.TempDir()
	addr, reached, _ := startWebhookServer(t, cfg)
	code, err := post(addr)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, code)
	require.EqualValues(t, 1, reached.Load())
}

// A client CA vela-core cannot use stops it at startup, rather than serving without the check
// the operator asked for. So does a conversion webhook, which the API server calls without the
// admission kubeconfig's client cert, so it would be refused.
func TestWebhookServerOptionsRefuseAnUnusableClientCA(t *testing.T) {
	dir := t.TempDir()
	cfg := options.NewCoreOptions()
	cfg.WebhookClientCAFile = filepath.Join(dir, "missing.crt")
	_, err := webhookServerOptions(cfg)
	require.ErrorContains(t, err, "--webhook-client-ca-file")

	cfg.WebhookClientCAFile = filepath.Join(dir, "empty.crt")
	require.NoError(t, os.WriteFile(cfg.WebhookClientCAFile, []byte("not a cert"), 0o600))
	_, err = webhookServerOptions(cfg)
	require.ErrorContains(t, err, "no PEM certificate")

	cfg.WebhookClientCAFile = filepath.Join(dir, "ca.crt")
	require.NoError(t, os.WriteFile(cfg.WebhookClientCAFile, newTestCA(t, "ca").pem, 0o600))
	cfg.WebhookConversionCRDs = []string{"applications.core.oam.dev"}
	_, err = webhookServerOptions(cfg)
	require.ErrorContains(t, err, "--webhook-conversion-crds")

	cfg.WebhookConversionCRDs = nil
	opts, err := webhookServerOptions(cfg)
	require.NoError(t, err)
	require.Len(t, opts.TLSOpts, 1)
}
