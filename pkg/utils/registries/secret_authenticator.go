/*
Copyright 2023 The KubeVela Authors.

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
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
	"github.com/kubevela/workflow/pkg/utils/httpguard"

	"github.com/oam-dev/kubevela/pkg/utils/common"
)

// SecretAuthenticator provides helper functions for secret authenticator operations
type SecretAuthenticator interface {
	Options() []Option

	Auth(ctx context.Context) (bool, error)

	Authorization() (*authn.AuthConfig, error)
}

type secretAuthenticator struct {
	auths    DockerConfig
	insecure bool // force using insecure when talk to the remote registry, even registry address starts with https
}

// NewSecretAuthenticator creates a secret authenticator
func NewSecretAuthenticator(imageRegistry *ImageRegistry) (SecretAuthenticator, error) {

	if imageRegistry == nil {
		return &secretAuthenticator{}, nil
	}

	sa := &secretAuthenticator{
		insecure: false,
	}

	// force insecure if imageRegistry has Insecure
	sa.insecure = imageRegistry.Insecure
	if imageRegistry.Insecure {
		sa.insecure = true
	}

	auth := fmt.Sprintf("%s:%s", imageRegistry.Auth.Username, imageRegistry.Auth.Password)

	entry := DockerConfigEntry{
		Username: imageRegistry.Auth.Username,
		Password: imageRegistry.Auth.Password,
		Email:    imageRegistry.Auth.Email,
		Auth:     base64.StdEncoding.EncodeToString([]byte(auth)),
	}

	sa.auths = map[string]DockerConfigEntry{}
	if imageRegistry.UseHTTP {
		sa.auths[fmt.Sprintf("http://%s", imageRegistry.Registry)] = entry
	} else {
		sa.auths[fmt.Sprintf("https://%s", imageRegistry.Registry)] = entry
	}
	return sa, nil
}

func (s *secretAuthenticator) Authorization() (*authn.AuthConfig, error) {
	for _, v := range s.auths {
		return &authn.AuthConfig{
			Username: v.Username,
			Password: v.Password,
			Auth:     v.Auth,
		}, nil
	}
	return &authn.AuthConfig{}, nil
}

func (s *secretAuthenticator) Auth(ctx context.Context) (bool, error) {
	for k := range s.auths {
		return s.AuthRegistry(ctx, k)
	}
	return false, fmt.Errorf("no registry found in image-registry")
}

func (s *secretAuthenticator) AuthRegistry(ctx context.Context, reg string) (bool, error) {
	url, err := url.Parse(reg) // in case reg is unformatted like http://docker.index.io
	if err != nil {
		return false, err
	}

	options := make([]name.Option, 0)
	if url.Scheme == "http" || s.insecure {
		options = append(options, name.Insecure)
	}

	registry, err := name.NewRegistry(url.Host, options...)
	if err != nil {
		return false, err
	}

	ctx, cancel := context.WithTimeout(ctx, authTimeout)
	defer cancel()
	tr := guardedRegistryTransport()
	// a transport per sign-in: let its keep-alive connections go when it is done
	defer tr.CloseIdleConnections()
	_, err = transport.NewWithContext(ctx, registry, s, tr, []string{})
	if err != nil {
		return false, err
	}

	return true, nil
}

// authTimeout bounds one sign-in: the ping, a redirect or two and the token request.
const authTimeout = 30 * time.Second

// maxRegistryResponseBytes bounds what the validator reads of one response.
const maxRegistryResponseBytes = 1 << 20

// guardedRegistryTransport is what the validator connects through. The registry, and any host a
// redirect or a 401's token realm names, comes from whoever wrote the config, and the validator
// runs in vela-core (the Config controller and webhook, the create-config step) as well as in the
// CLI. So every request is held to the outbound policy GuardedHTTPClient uses, and each response
// body is bounded:
//
//   - every request's host is checked against the denied host names;
//   - a direct connection checks each address it dials (httpguard.SecureTransport);
//   - a request the environment sends through a proxy (HTTP_PROXY, HTTPS_PROXY, NO_PROXY), which
//     the validator has always honoured, cannot be checked at dial time, since the dial is to the
//     proxy; its host is resolved and each address checked before it is sent. The proxy resolves
//     the name again, so an answer that changes in between is not covered.
func guardedRegistryTransport() *policyTransport {
	policy := common.OutboundHTTPPolicy()
	proxied := http.DefaultTransport.(*http.Transport).Clone()
	proxied.Proxy = http.ProxyFromEnvironment
	return &policyTransport{policy: policy, direct: httpguard.SecureTransport(nil, policy), proxied: proxied, proxy: http.ProxyFromEnvironment}
}

type policyTransport struct {
	policy          httpguard.Policy
	direct, proxied *http.Transport
	proxy           func(*http.Request) (*url.URL, error)
}

// CloseIdleConnections closes both transports' idle connections.
func (t *policyTransport) CloseIdleConnections() {
	t.direct.CloseIdleConnections()
	t.proxied.CloseIdleConnections()
}

// lookupIPAddr resolves a proxied request's host.
var lookupIPAddr = net.DefaultResolver.LookupIPAddr

func (t *policyTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if err := t.policy.BlockedHost(req.URL.Host); err != nil {
		return nil, err
	}
	next := t.direct
	// a proxy setting that does not parse fails the request, as net/http fails it, rather than
	// sending it directly past the egress path the operator configured
	proxyURL, err := t.proxy(req)
	if err != nil {
		return nil, err
	}
	if proxyURL != nil {
		if err := t.checkResolved(req.Context(), req.URL.Hostname()); err != nil {
			return nil, err
		}
		next = t.proxied
	}
	resp, err := next.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	resp.Body = limitedBody{Reader: io.LimitReader(resp.Body, maxRegistryResponseBytes), Closer: resp.Body}
	return resp, nil
}

// checkResolved checks every address host resolves to. A name that does not resolve here is left
// to the proxy.
func (t *policyTransport) checkResolved(ctx context.Context, host string) error {
	if ip := net.ParseIP(host); ip != nil {
		if t.policy.Blocked(ip) {
			return fmt.Errorf("blocked SSRF target: %s", ip)
		}
		return nil
	}
	// a lookup that fails returns no addresses
	addrs, _ := lookupIPAddr(ctx, host)
	for _, addr := range addrs {
		if t.policy.Blocked(addr.IP) {
			return fmt.Errorf("blocked SSRF target: %s resolves to %s", host, addr.IP)
		}
	}
	return nil
}

type limitedBody struct {
	io.Reader
	io.Closer
}

// DescribeAuthError is what a failed sign-in to registry says to whoever wrote the config: the
// registry and the HTTP status it answered, or that it could not be reached, never the body of
// its answer or the network's error, which come from wherever the config pointed the validator.
// A destination the outbound policy refused says so.
func DescribeAuthError(registry string, err error) string {
	// a registry written as user:password@host keeps its credentials out of the message
	if at := strings.LastIndex(registry, "@"); at >= 0 {
		registry = registry[at+1:]
	}
	var terr *transport.Error
	switch {
	case errors.As(err, &terr):
		if terr.StatusCode == http.StatusUnauthorized || terr.StatusCode == http.StatusForbidden {
			return fmt.Sprintf("registry %s refused the credentials (HTTP %d)", registry, terr.StatusCode)
		}
		return fmt.Sprintf("registry %s answered HTTP %d", registry, terr.StatusCode)
	case strings.Contains(err.Error(), "blocked SSRF"):
		return fmt.Sprintf("registry %s: the outbound policy refuses a destination the sign-in needed", registry)
	case errors.Is(err, context.DeadlineExceeded):
		return fmt.Sprintf("registry %s did not answer in time", registry)
	}
	return fmt.Sprintf("could not sign in to registry %s", registry)
}

func (s *secretAuthenticator) Options() []Option {
	options := make([]Option, 0)

	options = append(options, WithAuth(s))
	if s.insecure {
		options = append(options, Insecure)
	}

	return options
}
