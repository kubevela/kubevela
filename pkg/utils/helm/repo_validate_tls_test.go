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

package helm

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"k8s.io/utils/ptr"
)

// tlsRepo serves a minimal index over TLS with a self-signed certificate and counts the
// requests that carried an Authorization header.
func tlsRepo(t *testing.T) (*httptest.Server, *atomic.Int32, string) {
	t.Helper()
	var withAuth atomic.Int32
	svr := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			withAuth.Add(1)
		}
		_, _ = w.Write([]byte(minimalIndex))
	}))
	t.Cleanup(svr.Close)
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: svr.Certificate().Raw})
	return svr, &withAuth, string(caPEM)
}

// Validation verifies the repository's certificate by default: a self-signed certificate fails
// the handshake, so the credentials are never sent.
func TestValidateRepoVerifiesTLSByDefault(t *testing.T) {
	svr, withAuth, _ := tlsRepo(t)
	ok, err := NewHelper().ValidateRepo(context.Background(), &Repository{URL: svr.URL, Username: "u", Password: "p"})
	if !isCertificateError(err) || ok {
		t.Fatalf("want a certificate error, got ok=%v err=%v", ok, err)
	}
	if n := withAuth.Load(); n != 0 {
		t.Fatalf("credentials were sent %d times over unverified TLS", n)
	}
}

// The caFile parameter (base64-encoded PEM, as the #HelmRepository provider documents it) is
// the trust root for the repository.
func TestValidateRepoUsesSuppliedCA(t *testing.T) {
	svr, withAuth, caPEM := tlsRepo(t)
	repo := &Repository{URL: svr.URL, Username: "u", Password: "p", CAFile: base64.StdEncoding.EncodeToString([]byte(caPEM))}
	ok, err := NewHelper().ValidateRepo(context.Background(), repo)
	if err != nil || !ok {
		t.Fatalf("want success with the matching CA, got ok=%v err=%v", ok, err)
	}
	if n := withAuth.Load(); n != 1 {
		t.Fatalf("want the credentials sent once over verified TLS, got %d", n)
	}
}

// A CA given as plain PEM is accepted as well.
func TestValidateRepoAcceptsPlainPEMCA(t *testing.T) {
	svr, _, caPEM := tlsRepo(t)
	ok, err := NewHelper().ValidateRepo(context.Background(), &Repository{URL: svr.URL, CAFile: caPEM})
	if err != nil || !ok {
		t.Fatalf("want success with a PEM CA, got ok=%v err=%v", ok, err)
	}
}

// A CA that is neither PEM nor base64 PEM is an error, not silently ignored.
func TestValidateRepoRejectsUnreadableCA(t *testing.T) {
	svr, _, _ := tlsRepo(t)
	ok, err := NewHelper().ValidateRepo(context.Background(), &Repository{URL: svr.URL, CAFile: "not a certificate"})
	if err == nil || ok || !strings.Contains(err.Error(), "caFile must be a PEM CA bundle") {
		t.Fatalf("want an error for an unreadable CA, got ok=%v err=%v", ok, err)
	}
}

// The opt-out holds next to a CA that does not match the server too.
func TestValidateRepoInsecureOptOutWithCA(t *testing.T) {
	svr, _, _ := tlsRepo(t)
	otherCA := unrelatedCAPEM(t)
	if ok, err := NewHelper().ValidateRepo(context.Background(), &Repository{URL: svr.URL, CAFile: otherCA}); !isCertificateError(err) || ok {
		t.Fatalf("the unrelated CA must not verify the server, got ok=%v err=%v", ok, err)
	}
	ok, err := NewHelper().ValidateRepo(context.Background(), &Repository{URL: svr.URL, CAFile: otherCA, InsecureSkipTLSVerify: true})
	if err != nil || !ok {
		t.Fatalf("want success with the insecure opt-out and an unrelated CA, got ok=%v err=%v", ok, err)
	}
}

// unrelatedCAPEM is a self-signed CA certificate that signed nothing the test servers present
// (every httptest TLS server shares one built-in certificate).
func unrelatedCAPEM(t *testing.T) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "unrelated CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}

// isCertificateError reports whether err is a failure to verify the server's certificate.
func isCertificateError(err error) bool {
	var verifyErr *tls.CertificateVerificationError
	var unknownAuthority x509.UnknownAuthorityError
	return errors.As(err, &verifyErr) || errors.As(err, &unknownAuthority)
}

// Verification is skipped only on an explicit opt-out.
func TestValidateRepoInsecureOptOut(t *testing.T) {
	svr, _, _ := tlsRepo(t)
	ok, err := NewHelper().ValidateRepo(context.Background(), &Repository{URL: svr.URL, InsecureSkipTLSVerify: true})
	if err != nil || !ok {
		t.Fatalf("want success with the insecure opt-out, got ok=%v err=%v", ok, err)
	}
}

// LoadRepoIndex verifies by default too; only a non-nil true InsecureSkipTLSVerify skips it.
func TestLoadRepoIndexVerifiesTLSByDefault(t *testing.T) {
	svr, _, _ := tlsRepo(t)
	if _, err := LoadRepoIndex(context.Background(), svr.URL, &RepoCredential{}); !isCertificateError(err) {
		t.Fatalf("want a certificate error with no InsecureSkipTLSVerify, got %v", err)
	}
	if _, err := LoadRepoIndex(context.Background(), svr.URL, &RepoCredential{InsecureSkipTLSVerify: ptr.To(false)}); !isCertificateError(err) {
		t.Fatalf("want a certificate error with InsecureSkipTLSVerify=false, got %v", err)
	}
	if _, err := LoadRepoIndex(context.Background(), svr.URL, &RepoCredential{InsecureSkipTLSVerify: ptr.To(true)}); err != nil {
		t.Fatalf("want success with InsecureSkipTLSVerify=true, got %v", err)
	}
}
