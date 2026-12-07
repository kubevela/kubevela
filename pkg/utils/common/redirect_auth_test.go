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

package common

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Authorization on redirects", func() {
	// net/http keeps Authorization on a redirect to the same host or a subdomain whatever the
	// scheme or port, so https://repo -> http://repo would send the credential in cleartext and
	// repo:443 -> repo:8080 would send it to another service. HTTPGetResponse drops it on any
	// hop that leaves the original origin.
	It("drops the credential on a redirect to another port of the same host", func() {
		var got atomic.Value
		var hits atomic.Int32
		got.Store("")
		other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			got.Store(r.Header.Get("Authorization"))
		}))
		DeferCleanup(other.Close)
		first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, other.URL+"/next", http.StatusFound)
		}))
		DeferCleanup(first.Close)

		for i, opts := range []*HTTPOption{{Username: "u", Password: "p"}, {BearerToken: "t"}} {
			resp, err := HTTPGetResponse(context.Background(), first.URL, opts)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Body.Close()).To(Succeed())
			Expect(hits.Load()).To(BeEquivalentTo(i+1), "the redirect was followed")
			Expect(got.Load()).To(BeEmpty(), "the credential followed the redirect to another origin")
		}
	})

	It("drops the credential a guarded client's caller set, on a redirect to another origin", func() {
		var got atomic.Value
		var hits atomic.Int32
		got.Store("")
		other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			got.Store(r.Header.Get("Authorization"))
		}))
		DeferCleanup(other.Close)
		first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, other.URL+"/blob", http.StatusTemporaryRedirect)
		}))
		DeferCleanup(first.Close)

		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, first.URL, nil)
		Expect(err).NotTo(HaveOccurred())
		req.Header.Set("Authorization", "Bearer registry-token")
		resp, err := GuardedHTTPClient().Do(req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Body.Close()).To(Succeed())
		Expect(hits.Load()).To(BeEquivalentTo(1))
		Expect(got.Load()).To(BeEmpty())
	})

	It("refuses a redirect from https to plain http for a request with credentials", func() {
		var hits atomic.Int32
		plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) }))
		DeferCleanup(plain.Close)
		secure := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, plain.URL+"/chart.tgz", http.StatusFound)
		}))
		DeferCleanup(secure.Close)

		_, err := HTTPGetResponse(context.Background(), secure.URL, &HTTPOption{InsecureSkipTLS: true, Username: "u", Password: "p"})
		Expect(err).To(MatchError(ContainSubstring("from https to http")))
		Expect(hits.Load()).To(BeZero(), "nothing is fetched over plain http")

		// an anonymous fetch follows it, as public chart repositories need
		resp, err := HTTPGetResponse(context.Background(), secure.URL, &HTTPOption{InsecureSkipTLS: true})
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Body.Close()).To(Succeed())
		Expect(hits.Load()).To(BeEquivalentTo(1))
	})

	It("refuses a redirect to another origin for a request that presents a client certificate", func() {
		var hits atomic.Int32
		other := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) }))
		DeferCleanup(other.Close)
		first := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, other.URL+"/chart.tgz", http.StatusFound)
		}))
		DeferCleanup(first.Close)

		certPEM, keyPEM := clientCertPEM()
		_, err := HTTPGetResponse(context.Background(), first.URL, &HTTPOption{InsecureSkipTLS: true, CertFile: certPEM, KeyFile: keyPEM})
		Expect(err).To(MatchError(ContainSubstring("presents a TLS client certificate")))
		Expect(hits.Load()).To(BeZero())
	})

	It("compares origins by scheme, host and port, the default port filled in", func() {
		Expect(SameOrigin("https://repo.example/a", "https://repo.example:443/b")).To(BeTrue())
		Expect(SameOrigin("http://repo.example/a", "http://REPO.example:80/b")).To(BeTrue())
		Expect(SameOrigin("https://repo.example/a", "http://repo.example/a")).To(BeFalse(), "scheme")
		Expect(SameOrigin("https://repo.example/a", "https://cdn.example/a")).To(BeFalse(), "host")
		Expect(SameOrigin("https://repo.example/a", "https://repo.example:8443/a")).To(BeFalse(), "port")
	})

	It("keeps the credential on a redirect within the origin", func() {
		var hops atomic.Int32
		var lastAuth atomic.Value
		var server *httptest.Server
		server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if hops.Add(1) == 1 {
				http.Redirect(w, r, server.URL+"/next", http.StatusFound)
				return
			}
			lastAuth.Store(r.Header.Get("Authorization"))
		}))
		DeferCleanup(server.Close)

		resp, err := HTTPGetResponse(context.Background(), server.URL, &HTTPOption{Username: "u", Password: "p"})
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Body.Close()).To(Succeed())
		Expect(lastAuth.Load()).NotTo(BeEmpty())
	})
})

// clientCertPEM is a throwaway self-signed client certificate and its key, as PEM.
func clientCertPEM() (string, string) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	Expect(err).NotTo(HaveOccurred())
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "client"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	Expect(err).NotTo(HaveOccurred())
	keyDER, err := x509.MarshalECPrivateKey(key)
	Expect(err).NotTo(HaveOccurred())
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})),
		string(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}))
}
