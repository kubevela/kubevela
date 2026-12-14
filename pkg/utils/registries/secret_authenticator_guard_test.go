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

package registries

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// registryAnswering starts a registry whose /v2/ ping runs handler, and returns its host.
func registryAnswering(t *testing.T, handler http.HandlerFunc) string {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	u, err := url.Parse(srv.URL)
	require.NoError(t, err)
	return u.Host
}

func authWith(t *testing.T, host string) (bool, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	return NewRegistryHelper().Auth(ctx, &ImageRegistry{Registry: host, Insecure: true, UseHTTP: true,
		Auth: Auth{Username: "u", Password: "p"}})
}

// TestAuthRegistryOutboundPolicy checks that every connection the image-registry validator makes
// is held to the outbound policy: the ping, a redirect it follows and the token realm a 401
// names. The built-in policy denies cloud metadata addresses and metadata.google.internal.
func TestAuthRegistryOutboundPolicy(t *testing.T) {
	t.Run("a denied registry address", func(t *testing.T) {
		_, err := authWith(t, "169.254.169.254")
		require.ErrorContains(t, err, "blocked SSRF")
	})
	t.Run("a redirect to a denied address", func(t *testing.T) {
		host := registryAnswering(t, func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "http://169.254.169.254/latest/meta-data/", http.StatusFound)
		})
		_, err := authWith(t, host)
		require.ErrorContains(t, err, "blocked SSRF")
	})
	t.Run("a redirect to a denied host name", func(t *testing.T) {
		host := registryAnswering(t, func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "http://metadata.google.internal/computeMetadata/v1/", http.StatusFound)
		})
		_, err := authWith(t, host)
		require.ErrorContains(t, err, "blocked SSRF")
	})
	t.Run("a token realm on a denied host name", func(t *testing.T) {
		// go-containerregistry refuses a realm on a private or link-local address itself; a
		// name is left to the transport
		host := registryAnswering(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("WWW-Authenticate", `Bearer realm="http://metadata.google.internal/token",service="x"`)
			w.WriteHeader(http.StatusUnauthorized)
		})
		_, err := authWith(t, host)
		require.ErrorContains(t, err, "blocked SSRF")
	})
}

// TestDescribeAuthError checks that what a registry answered reaches the caller only as its
// status code: the validation message is shown to whoever wrote the config.
func TestDescribeAuthError(t *testing.T) {
	const body = "internal-service-body-marker"
	host := registryAnswering(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = fmt.Fprint(w, body)
	})
	_, err := authWith(t, host)
	require.Error(t, err)
	require.Contains(t, err.Error(), body, "precondition: the raw error carries the body")

	msg := DescribeAuthError(host, err)
	require.NotContains(t, msg, body)
	require.Contains(t, msg, "500")
	require.Contains(t, msg, host)

	_, err = authWith(t, "169.254.169.254")
	require.Contains(t, DescribeAuthError("169.254.169.254", err), "outbound policy")
}

// TestAuthRegistryThroughProxy checks that a proxy from the environment is still used, and that
// a request sent through it is checked before it is sent.
func TestAuthRegistryThroughProxy(t *testing.T) {
	var proxied []string
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxied = append(proxied, r.URL.Host)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(proxy.Close)
	proxyURL, err := url.Parse(proxy.URL)
	require.NoError(t, err)
	previous := lookupIPAddr
	t.Cleanup(func() { lookupIPAddr = previous })
	lookupIPAddr = func(_ context.Context, host string) ([]net.IPAddr, error) {
		if host == "inward.example" {
			return []net.IPAddr{{IP: net.ParseIP("169.254.169.254")}}, nil
		}
		return []net.IPAddr{{IP: net.ParseIP("203.0.113.10")}}, nil
	}
	// http.ProxyFromEnvironment reads the environment once per process, so the test sets the
	// proxy selector the transport would get from it
	tr := guardedRegistryTransport()
	tr.proxy = http.ProxyURL(proxyURL)
	tr.proxied.Proxy = http.ProxyURL(proxyURL)

	do := func(rawURL string) error {
		req, err := http.NewRequest(http.MethodGet, rawURL, nil)
		require.NoError(t, err)
		resp, err := tr.RoundTrip(req)
		if err == nil {
			_ = resp.Body.Close()
		}
		return err
	}
	require.NoError(t, do("http://registry.example/v2/"))
	require.Equal(t, []string{"registry.example"}, proxied, "sent through the proxy")
	require.ErrorContains(t, do("http://inward.example/v2/"), "blocked SSRF")
	require.ErrorContains(t, do("http://169.254.169.254/v2/"), "blocked SSRF")
	require.Len(t, proxied, 1, "nothing refused reached the proxy")
}

func TestAuthRegistryProxySelectorError(t *testing.T) {
	tr := guardedRegistryTransport()
	tr.proxy = func(*http.Request) (*url.URL, error) { return nil, fmt.Errorf("invalid proxy address") }
	req, err := http.NewRequest(http.MethodGet, "http://registry.example/v2/", nil)
	require.NoError(t, err)
	_, err = tr.RoundTrip(req)
	require.ErrorContains(t, err, "invalid proxy address", "not sent directly instead")
}

func TestDescribeAuthErrorDropsUserinfo(t *testing.T) {
	msg := DescribeAuthError("user:pa55@registry.example", fmt.Errorf("x"))
	require.NotContains(t, msg, "pa55")
	require.Contains(t, msg, "registry.example")
}
