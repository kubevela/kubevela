/*
Copyright 2021 The KubeVela Authors.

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
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	neturl "net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/cuecontext"
	"github.com/AlecAivazis/survey/v2"
	"github.com/hashicorp/hcl/v2/hclparse"
	cuexv1alpha1 "github.com/kubevela/pkg/apis/cue/v1alpha1"
	"github.com/kubevela/pkg/cue/cuex"
	workflowv1alpha1 "github.com/kubevela/workflow/api/v1alpha1"
	workflowfeatures "github.com/kubevela/workflow/pkg/features"
	"github.com/kubevela/workflow/pkg/utils/httpguard"
	clustergatewayapi "github.com/oam-dev/cluster-gateway/pkg/apis/cluster/v1alpha1"
	"github.com/oam-dev/terraform-config-inspect/tfconfig"
	terraformapiv1 "github.com/oam-dev/terraform-controller/api/v1beta1"
	terraformapi "github.com/oam-dev/terraform-controller/api/v1beta2"
	kruise "github.com/openkruise/kruise-api/apps/v1alpha1"
	kruisev1alpha1 "github.com/openkruise/rollouts/api/v1alpha1"
	yamlv3 "go.yaml.in/yaml/v3"
	v1 "k8s.io/api/core/v1"
	crdv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	apiregistrationv1 "k8s.io/kube-aggregator/pkg/apis/apiregistration/v1"
	metricsV1beta1api "k8s.io/metrics/pkg/apis/metrics/v1beta1"
	ocmclusterv1 "open-cluster-management.io/api/cluster/v1"
	ocmclusterv1alpha1 "open-cluster-management.io/api/cluster/v1alpha1"
	ocmworkv1 "open-cluster-management.io/api/work/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/config"
	gatewayv1beta1 "sigs.k8s.io/gateway-api/apis/v1beta1"
	"sigs.k8s.io/yaml"

	configoam "github.com/oam-dev/kubevela/apis/config.oam.dev"
	oamcore "github.com/oam-dev/kubevela/apis/core.oam.dev"
	"github.com/oam-dev/kubevela/apis/types"
	velacue "github.com/oam-dev/kubevela/pkg/cue"
	"github.com/oam-dev/kubevela/pkg/cue/process"
	"github.com/oam-dev/kubevela/pkg/oam"
)

var (
	// Scheme defines the default KubeVela schema
	Scheme = k8sruntime.NewScheme()
)

// CreateCustomNamespace display the create namespace message
const CreateCustomNamespace = "create new namespace"

func init() {
	_ = clientgoscheme.AddToScheme(Scheme)
	_ = apiregistrationv1.AddToScheme(Scheme)
	_ = crdv1.AddToScheme(Scheme)
	_ = oamcore.AddToScheme(Scheme)
	_ = configoam.AddToScheme(Scheme)
	_ = kruise.AddToScheme(Scheme)
	_ = terraformapi.AddToScheme(Scheme)
	_ = terraformapiv1.AddToScheme(Scheme)
	_ = ocmclusterv1alpha1.Install(Scheme)
	_ = ocmclusterv1.Install(Scheme)
	_ = ocmworkv1.Install(Scheme)
	_ = clustergatewayapi.AddToScheme(Scheme)
	_ = metricsV1beta1api.AddToScheme(Scheme)
	_ = kruisev1alpha1.AddToScheme(Scheme)
	_ = gatewayv1beta1.AddToScheme(Scheme)
	_ = workflowv1alpha1.AddToScheme(Scheme)
	_ = cuexv1alpha1.AddToScheme(Scheme)
	// +kubebuilder:scaffold:scheme
}

// HTTPOption define the https options
type HTTPOption struct {
	Username        string `json:"username,omitempty"`
	Password        string `json:"password,omitempty"`
	BearerToken     string `json:"bearerToken,omitempty"` // RFC 6750. Mutually exclusive with Username/Password.
	CaFile          string `json:"caFile,omitempty"`
	CertFile        string `json:"certFile,omitempty"`
	KeyFile         string `json:"keyFile,omitempty"`
	InsecureSkipTLS bool   `json:"insecureSkipTLS,omitempty"`
	// PlainHTTP signals that the caller wants the OCI client to use plain
	// HTTP rather than TLS. Honored only on the OCI fetch path. Insecure
	// by design; users opt in via the Opaque Secret key insecurePlainHTTP.
	PlainHTTP bool `json:"plainHTTP,omitempty"`
	// UserAgent, when set, is sent as the request's User-Agent. Set by callers, not by
	// definitions.
	UserAgent string `json:"-"`
}

// InitBaseRestConfig will return reset config for create controller runtime client
func InitBaseRestConfig() (Args, error) {
	args := Args{
		Schema: Scheme,
	}
	_, err := args.GetConfig()
	if err != nil && os.Getenv("IGNORE_KUBE_CONFIG") != "true" {
		fmt.Println("get kubeConfig err", err)
		os.Exit(1)
	} else if err != nil {
		return Args{}, err
	}
	return args, nil
}

// OutboundHTTPPolicy is the policy GuardedHTTPClient holds every connection to: the workflow HTTP
// deny lists, and private addresses under the BlockPrivateHTTPAddresses gate. Clients that dial
// on their own (an SDK with its own transport) check their destinations against it.
func OutboundHTTPPolicy() httpguard.Policy {
	return outboundHTTPPolicy()
}

func outboundHTTPPolicy() httpguard.Policy {
	policy := httpguard.Current()
	if utilfeature.DefaultMutableFeatureGate.Enabled(workflowfeatures.BlockPrivateHTTPAddresses) {
		policy.BlockPrivate = true
	}
	return policy
}

func secureHTTPTransport(base *http.Transport) *http.Transport {
	return httpguard.SecureTransport(base, outboundHTTPPolicy())
}

// GuardedHTTPClient is an HTTP client held to the outbound policy: every address it dials, and
// every host a redirect names, is checked against it.
func GuardedHTTPClient() *http.Client {
	return &http.Client{
		Transport: secureHTTPTransport(http.DefaultTransport.(*http.Transport).Clone()),
		// Credentials such a client's caller sets (an OCI registry's token) are for the
		// origin it asked, not for one a redirect names.
		CheckRedirect: guardedRedirect(outboundHTTPPolicy(), dropAuthorizationAcrossOrigins),
	}
}

const (
	// DefaultHTTPGetTimeout bounds one HTTPGetResponse or HTTPGetWithOption exchange, from the dial
	// to the last body byte. These helpers also serve the CLI and addon downloads, which can be
	// several MiB over a slow link, so the bound is generous; it exists so that a server that never
	// finishes its response cannot hold a goroutine and a connection forever.
	DefaultHTTPGetTimeout = 5 * time.Minute
	// DefaultHTTPGetMaxBytes is the largest body HTTPGetWithOption reads. It matches Helm's own
	// ceiling on a decompressed chart (loader.MaxDecompressedChartSize, 100 MiB), the largest
	// artifact these helpers legitimately fetch, so no real download is refused while an endless
	// response can no longer exhaust the process's memory. Callers that know their payload is
	// smaller use HTTPGetWithLimits with a tighter cap.
	DefaultHTTPGetMaxBytes int64 = 100 << 20
	// MaxKubernetesObjectsPerURL is the most YAML documents HTTPGetKubernetesObjects decodes from
	// one URL. A ref-objects URL names a manifest bundle; the largest common bundles (an operator
	// with its CRDs and RBAC) hold a few hundred objects. Each decoded document costs far more
	// memory than its bytes, so the count is bounded as well as the size.
	MaxKubernetesObjectsPerURL = 1000
	// MaxRefObjectsResponseBytes is the largest body HTTPGetKubernetesObjects reads from one
	// ref-objects URL. Such a URL names a manifest bundle, and real bundles (an operator's CRDs,
	// whose OpenAPI schemas are large, with its RBAC and Deployments) commonly pass the 1 MiB
	// default of --max-workflow-http-response-bytes, the cap workflow HTTP steps use, so ref-objects
	// does not share it. The CRDs of one large operator alone can run to several MiB; 16 MiB holds
	// such bundles with room to spare while keeping what one URL can make the controller or the
	// webhook buffer and decode bounded (with at most MaxKubernetesObjectsPerURL objects).
	MaxRefObjectsResponseBytes int64 = 16 << 20
	// MaxRefObjectsBytesPerApplication is the most body all the ref-objects URLs of one Application
	// may fetch together, and MaxRefObjectsPerApplication the most objects they may hold together.
	// They equal the per-URL bounds: an Application may split a bundle across URLs, but not
	// multiply what one URL may cost by naming more of them.
	MaxRefObjectsBytesPerApplication = MaxRefObjectsResponseBytes
	MaxRefObjectsPerApplication      = MaxKubernetesObjectsPerURL
)

// HTTPGetLimits bounds one GET made through HTTPGetWithLimits.
type HTTPGetLimits struct {
	// Timeout bounds the whole exchange, from the dial to the last body byte. Zero or negative
	// means DefaultHTTPGetTimeout.
	Timeout time.Duration
	// MaxBytes is the largest response body read; a longer body fails rather than being
	// truncated. Zero or negative means DefaultHTTPGetMaxBytes.
	MaxBytes int64
	// MaxBytesHint, if set, follows the limit in the over-cap error, in parentheses: how to raise
	// it, for a cap an operator can configure.
	MaxBytesHint string
}

func (l HTTPGetLimits) withDefaults() HTTPGetLimits {
	if l.Timeout <= 0 {
		l.Timeout = DefaultHTTPGetTimeout
	}
	if l.MaxBytes <= 0 {
		l.MaxBytes = DefaultHTTPGetMaxBytes
	}
	return l
}

// HTTPGetResponse use HTTP option and default client to send request and get raw response.
// The whole exchange, including reading the returned body, is bounded by DefaultHTTPGetTimeout.
func HTTPGetResponse(ctx context.Context, url string, opts *HTTPOption) (*http.Response, error) {
	return httpGetResponse(ctx, url, opts, DefaultHTTPGetTimeout)
}

func httpGetResponse(ctx context.Context, url string, opts *HTTPOption, timeout time.Duration) (*http.Response, error) {
	// Change NewRequest to NewRequestWithContext and pass context it
	if _, err := neturl.ParseRequestURI(url); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	policy := outboundHTTPPolicy()
	if err := policy.BlockedHost(req.URL.Host); err != nil {
		return nil, err
	}
	httpClient := GuardedHTTPClient()
	// net/http keeps Authorization on a redirect to the same host or a subdomain whatever the
	// scheme or port, so https://host -> http://host would put the credential on the wire in
	// cleartext and host:443 -> host:8080 would hand it to another service. Drop it on any hop
	// that leaves the original origin.
	httpClient.CheckRedirect = guardedRedirect(policy, dropAuthorizationAcrossOrigins)
	if opts != nil && opts.UserAgent != "" {
		req.Header.Set("User-Agent", opts.UserAgent)
	}
	// Client.Timeout keeps running after Do returns, so it also bounds reading the body.
	httpClient.Timeout = timeout
	if opts != nil && len(opts.Username) != 0 && len(opts.Password) != 0 {
		req.SetBasicAuth(opts.Username, opts.Password)
	}
	if opts != nil && opts.BearerToken != "" {
		if opts.Username != "" || opts.Password != "" {
			return nil, fmt.Errorf(
				"HTTPOption sets both basic-auth and a bearer token: " +
					"at most one credential method MUST be configured (RFC 6750 §2)")
		}
		req.Header.Set("Authorization", "Bearer "+opts.BearerToken)
	}
	if opts != nil && opts.InsecureSkipTLS {
		httpClient.Transport = secureHTTPTransport(&http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}) // nolint
	}
	// if specify the caFile, we cannot re-use the default httpClient, so create a new one.
	if opts != nil && (len(opts.CaFile) != 0 || len(opts.KeyFile) != 0 || len(opts.CertFile) != 0) {
		// must set MinVersion of TLS, otherwise will report GoSec error G402. An explicit
		// InsecureSkipTLS still holds next to a CA or client certificate (an mTLS repository
		// whose server certificate is not trusted).
		tlsConfig := &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: opts.InsecureSkipTLS} // nolint:gosec
		tr := http.Transport{}
		if len(opts.CaFile) != 0 {
			c := x509.NewCertPool()
			if !(c.AppendCertsFromPEM([]byte(opts.CaFile))) {
				return nil, fmt.Errorf("failed to append certificates")
			}
			tlsConfig.RootCAs = c
		}
		if len(opts.CertFile) != 0 && len(opts.KeyFile) != 0 {
			cert, err := tls.X509KeyPair([]byte(opts.CertFile), []byte(opts.KeyFile))
			if err != nil {
				return nil, err
			}
			tlsConfig.Certificates = append(tlsConfig.Certificates, cert)
		}
		tr.TLSClientConfig = tlsConfig
		defer tr.CloseIdleConnections()
		httpClient.Transport = secureHTTPTransport(&tr)
		if len(tlsConfig.Certificates) != 0 {
			// A client certificate is presented during the TLS handshake, so it
			// belongs to the transport rather than to a header. net/http strips
			// Authorization when a redirect crosses to another origin, but it
			// cannot strip a client certificate: every hop in the chain reuses
			// this transport and so authenticates the caller to whatever host it
			// lands on. Refuse the crossing instead.
			httpClient.CheckRedirect = guardedRedirect(policy, rejectCrossOriginRedirect)
		}
	}
	return httpClient.Do(req)
}

// defaultRedirectLimit matches net/http's own cap, which a custom
// CheckRedirect replaces rather than adds to.
const defaultRedirectLimit = 10

// guardedRedirect checks every redirect hop: the redirect limit, no step down
// from https to plain http for a request that carries credentials, then the
// workflow HTTP deny policy on the target host, then next when it is set. A
// custom CheckRedirect replaces the net/http default, so the limit is enforced
// here.
func guardedRedirect(policy httpguard.Policy, next func(*http.Request, []*http.Request) error) func(*http.Request, []*http.Request) error {
	return func(req *http.Request, via []*http.Request) error {
		if len(via) >= defaultRedirectLimit {
			return fmt.Errorf("stopped after %d redirects", defaultRedirectLimit)
		}
		// What an authenticated https request fetches is private: a redirect to plain http
		// would let anyone on the path read or replace it. Anonymous fetches may still step
		// down, as public repositories do (https://kubevela.github.io/charts redirects to
		// http://kubevela.io/charts). Requests with a client certificate refuse any change
		// of origin already (rejectCrossOriginRedirect).
		if len(via) > 0 && via[0].Header.Get("Authorization") != "" &&
			strings.EqualFold(via[0].URL.Scheme, "https") && !strings.EqualFold(req.URL.Scheme, "https") {
			return fmt.Errorf("refusing a redirect from https to %s://%s: it would continue over an unencrypted connection", req.URL.Scheme, req.URL.Host)
		}
		if err := policy.BlockedHost(req.URL.Host); err != nil {
			return err
		}
		if next != nil {
			return next(req, via)
		}
		return nil
	}
}

// dropAuthorizationAcrossOrigins removes the Authorization header from a redirect hop whose
// origin (scheme, host and port) differs from the original request's. net/http copies the
// header before it calls CheckRedirect, using a looser host-only rule.
func dropAuthorizationAcrossOrigins(req *http.Request, via []*http.Request) error {
	if len(via) > 0 && !sameOriginURL(via[0].URL, req.URL) {
		req.Header.Del("Authorization")
	}
	return nil
}

// rejectCrossOriginRedirect follows redirects only while they stay on the
// original request's origin. It exists for requests that carry a TLS client
// certificate; see the call site in HTTPGetResponse. guardedRedirect enforces
// the redirect limit before it calls this.
func rejectCrossOriginRedirect(req *http.Request, via []*http.Request) error {
	if len(via) == 0 {
		return nil
	}
	if origin := via[0].URL; !sameOriginURL(origin, req.URL) {
		return fmt.Errorf("refusing to follow the redirect from %s to %s: this request presents a TLS client certificate, which would be sent to the redirect target", redactedOrigin(origin), redactedOrigin(req.URL))
	}
	return nil
}

// displayURL renders u for an error message without its userinfo or query, either of which can
// carry a credential.
func displayURL(u *neturl.URL) string {
	return redactedOrigin(u) + u.Path
}

func redactedOrigin(u *neturl.URL) string {
	return u.Scheme + "://" + u.Host
}

// SameOrigin reports whether two URLs address the same origin, meaning the
// same scheme and the same host. A scheme's default port counts as equal to
// that port written out, so "https://example.com" and "https://example.com:443"
// are the same origin. The scheme itself has to match: an https:// origin and
// an http:// one on the same host are different origins, since sending a
// credential to the latter would put it on the wire in cleartext.
func SameOrigin(a, b string) bool {
	ua, errA := neturl.Parse(a)
	ub, errB := neturl.Parse(b)
	if errA != nil || errB != nil {
		return false
	}
	return sameOriginURL(ua, ub)
}

func sameOriginURL(a, b *neturl.URL) bool {
	return strings.EqualFold(a.Scheme, b.Scheme) && normalizedHostPort(a) == normalizedHostPort(b)
}

// normalizedHostPort renders a URL's host as a lowercase host:port, filling in
// the scheme's default port when the URL leaves it out so that the two
// spellings of one origin compare equal.
func normalizedHostPort(u *neturl.URL) string {
	port := u.Port()
	if port == "" {
		switch strings.ToLower(u.Scheme) {
		case "http":
			port = "80"
		case "https":
			port = "443"
		}
	}
	return strings.ToLower(u.Hostname()) + ":" + port
}

// HTTPGetWithOption use HTTP option and default client to send get request.
// Non-2xx responses are surfaced as an error including the status line plus a
// truncated body excerpt, with any credentials the server echoed redacted (redactCredentials).
// Without this guard, registry 401/403 bodies (HTML
// or short text) would be returned as raw bytes and later parsed as YAML or
// gzip-tar, producing misleading "no chart name found" / "cannot unmarshal
// string into Go value of type repo.IndexFile" failures instead of a clear
// "HTTP 401 Unauthorized" message.
// The exchange is bounded by DefaultHTTPGetTimeout and the body by DefaultHTTPGetMaxBytes; use
// HTTPGetWithLimits for other bounds.
func HTTPGetWithOption(ctx context.Context, url string, opts *HTTPOption) ([]byte, error) {
	return HTTPGetWithLimits(ctx, url, opts, HTTPGetLimits{})
}

// HTTPGetWithLimits is HTTPGetWithOption with the given deadline and body cap. A body longer than
// limits.MaxBytes fails with an error naming the limit; it is never buffered past the cap.
func HTTPGetWithLimits(ctx context.Context, url string, opts *HTTPOption, limits HTTPGetLimits) ([]byte, error) {
	resp, body, err := httpGetLimited(ctx, url, opts, limits)
	if err != nil {
		return nil, err
	}
	//nolint:errcheck
	defer resp.Body.Close()
	if cl := resp.ContentLength; cl > 0 && cl <= body.max {
		return readAllSized(body, cl)
	}
	return io.ReadAll(body)
}

// httpGetLimited makes the GET of HTTPGetWithLimits and returns the response, once its status is
// a success, with its body capped at limits.MaxBytes. The caller closes resp.Body.
func httpGetLimited(ctx context.Context, url string, opts *HTTPOption, limits HTTPGetLimits) (*http.Response, *cappedReader, error) {
	limits = limits.withDefaults()
	resp, err := httpGetResponse(ctx, url, opts, limits.Timeout)
	if err != nil {
		return nil, nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		//nolint:errcheck
		defer resp.Body.Close()
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		excerpt := redactCredentials(strings.TrimSpace(string(body)))
		if excerpt == "" {
			return nil, nil, fmt.Errorf("HTTP %s", resp.Status)
		}
		return nil, nil, fmt.Errorf("HTTP %s: %s", resp.Status, excerpt)
	}
	body := newCappedReader(resp.Body, limits.MaxBytes, resp.Request.URL)
	if limits.MaxBytesHint != "" {
		body.limit = fmt.Sprintf("the %d-byte limit (%s)", limits.MaxBytes, limits.MaxBytesHint)
	}
	return resp, body, nil
}

// Credential patterns redactCredentials removes from an error body excerpt.
var (
	// credentialHeaderPattern is an Authorization or Proxy-Authorization header (or key) and
	// everything after it on the line.
	credentialHeaderPattern = regexp.MustCompile(`(?i)\b((?:proxy-)?authorization)\s*([:=])\s*[^\r\n]*`)
	// credentialSchemePattern is a Basic or Bearer credential: the scheme and one token, ended
	// by a space, quote, comma, semicolon or the end, so a challenge such as Basic realm=x is
	// left alone.
	credentialSchemePattern = regexp.MustCompile(`(?i)\b(bearer|basic)\s+[A-Za-z0-9._~+/-]+=*($|[\s",;])`)
	// credentialUserinfoPattern is the user:password@ part of a URL.
	credentialUserinfoPattern = regexp.MustCompile(`(?i)\b([a-z][a-z0-9+.-]*://)[^/\s@]+@`)
	// credentialFieldPattern is an authorization, password, secret, token or API key field and
	// its value, in a form, a query or JSON. The key may have a prefix (auth_token, x-api-key,
	// client_secret) and be quoted, also with escaped quotes inside a JSON string. The value is
	// an escaped JSON string (\"...\"), a JSON string (its escaped quotes included), or a bare
	// word; a string the excerpt cut off runs to the end.
	credentialFieldPattern = regexp.MustCompile(`(?i)(\b[a-z0-9_-]*(?:authorization|password|passwd|pwd|secret|token|api[_-]?key)(?:\\?")?\s*[:=]\s*)` +
		`(\\"(?:[^\\"]|\\[^"])*(?:\\"|$)|"(?:[^"\\]|\\.)*(?:"|$)|[^\s,&;"}\\]+)`)
)

// redactCredentials removes the credentials a server may echo in an error body (an
// Authorization header, a Basic or Bearer token, URL userinfo, and authorization, password,
// secret, token or API key fields, JSON ones included), so the excerpt HTTPGetWithLimits puts in its error, which callers log, carries
// none of them.
func redactCredentials(s string) string {
	s = credentialHeaderPattern.ReplaceAllString(s, "${1}${2} [REDACTED]")
	s = credentialSchemePattern.ReplaceAllString(s, "${1} [REDACTED]${2}")
	s = credentialUserinfoPattern.ReplaceAllString(s, "${1}[REDACTED]@")
	return credentialFieldPattern.ReplaceAllString(s, "${1}[REDACTED]")
}

// ReadBudget is a number of bytes shared by concurrent downloads (HTTPGetWithBudget), so that
// together they hold no more than it in memory.
type ReadBudget interface {
	// Reserve takes n bytes from the budget, or returns an error saying why it cannot.
	Reserve(n int64) error
	// Release gives back n bytes taken by Reserve.
	Release(n int64)
}

// ReadBudgetGrower is a ReadBudget that is told when a reservation is for a buffer replacing one
// still held. HTTPGetWithBudget grows its buffer by reserving the new one, copying into it and then
// releasing the old one; a budget that implements Grow is called for the new buffer instead of
// Reserve, so it can tell what the download holds once the copy is done (to) from the moment both
// buffers are live (from plus to).
type ReadBudgetGrower interface {
	ReadBudget
	// Grow takes to bytes for a buffer that replaces one of from bytes already reserved, or
	// returns an error saying why it cannot. The caller releases from (Release) once it has
	// copied the old buffer.
	Grow(from, to int64) error
}

// budgetedReadFirstChunk is the first buffer HTTPGetWithBudget reserves and allocates.
const budgetedReadFirstChunk = 32 << 10

// HTTPGetWithBudget is HTTPGetWithLimits whose body buffer is charged to budget. The buffer
// grows only as bytes arrive, doubling, and each new buffer is reserved before it is allocated
// (the old one is released once copied); a declared Content-Length only stops the last doubling
// from overshooting it, never reserves ahead. So a body that trickles holds about twice what it
// has sent, not its declared size or the cap, and downloads that together would pass the budget
// fail at once with the budget's error rather than wait for each other: no download waits while
// holding part of the budget. On success the caller holds the returned slice's capacity and calls
// release once it drops the body; on error nothing is held.
func HTTPGetWithBudget(ctx context.Context, url string, opts *HTTPOption, limits HTTPGetLimits, budget ReadBudget) (body []byte, release func(), err error) {
	resp, capped, err := httpGetLimited(ctx, url, opts, limits)
	if err != nil {
		return nil, nil, err
	}
	//nolint:errcheck
	defer resp.Body.Close()
	buf, held, err := readAllBudgeted(capped, resp.ContentLength, capped.max, budget)
	if err != nil {
		return nil, nil, err
	}
	var once sync.Once
	return buf, func() { once.Do(func() { budget.Release(held) }) }, nil
}

// readAllBudgeted reads r to its end into a buffer of at most limit bytes, charging each
// buffer's capacity to budget before allocating it, and returns the buffer and the bytes still
// reserved for it. declared, when not negative, is the size the body says it has. r must fail a
// read past limit bytes (a cappedReader does), so a full buffer at the limit is only checked for
// the end of the body, never grown.
func readAllBudgeted(r io.Reader, declared, limit int64, budget ReadBudget) ([]byte, int64, error) {
	var buf []byte
	var held int64
	fail := func(err error) ([]byte, int64, error) {
		budget.Release(held)
		return nil, 0, err
	}
	// grow moves buf to a new buffer of size bytes, reserved before it is allocated.
	grower, _ := budget.(ReadBudgetGrower)
	grow := func(size int64) error {
		reserve := budget.Reserve
		if grower != nil && held > 0 {
			reserve = func(n int64) error { return grower.Grow(held, n) }
		}
		if err := reserve(size); err != nil {
			return err
		}
		grown := make([]byte, len(buf), size)
		copy(grown, buf)
		budget.Release(held)
		held, buf = size, grown
		return nil
	}
	first := min(int64(budgetedReadFirstChunk), limit)
	if declared >= 0 {
		first = min(first, max(declared, 1))
	}
	if err := grow(first); err != nil {
		return fail(err)
	}
	for {
		if len(buf) == cap(buf) {
			if c := int64(cap(buf)); c == limit || c == declared {
				// Full at the limit or the declared size: one more byte tells whether it ended.
				var one [1]byte
				n, err := r.Read(one[:])
				switch {
				case n == 0 && err == io.EOF:
					return buf, held, nil
				case err != nil && err != io.EOF:
					return fail(err)
				case n == 0:
					continue
				}
				// Longer than it declared (r refuses a byte past limit): grow as for no declaration.
				declared = -1
				if err := grow(min(2*c, limit)); err != nil {
					return fail(err)
				}
				buf = append(buf, one[0])
				if err == io.EOF {
					return buf, held, nil
				}
				continue
			}
			next := 2 * int64(cap(buf))
			if declared > int64(len(buf)) {
				next = min(next, declared)
			}
			if err := grow(min(next, limit)); err != nil {
				return fail(err)
			}
		}
		n, err := r.Read(buf[len(buf):cap(buf)])
		buf = buf[:len(buf)+n]
		if err == io.EOF {
			return buf, held, nil
		}
		if err != nil {
			return fail(err)
		}
	}
}

// readAllSizedFirstChunk is what readAllSized allocates before the body has shown it is as long as
// it declares; a declared size alone must not reserve the whole cap.
const readAllSizedFirstChunk = 1 << 20

// readAllSized is io.ReadAll for a body that declares its size. It reads into a buffer of at most
// readAllSizedFirstChunk and, once that is full, into one of the declared size (plus the byte that
// lets the final read report EOF without growing it), where io.ReadAll would grow a buffer step by
// step and allocate about twice the body. A declared length alone therefore reserves no more than
// the first chunk. A body longer than it declared is still read in full, by growing.
func readAllSized(r io.Reader, size int64) ([]byte, error) {
	buf := make([]byte, 0, min(size, readAllSizedFirstChunk)+1)
	for {
		if len(buf) == cap(buf) {
			if int64(cap(buf)) < size+1 {
				grown := make([]byte, len(buf), size+1)
				copy(grown, buf)
				buf = grown
				continue
			}
			rest, err := io.ReadAll(r)
			return append(buf, rest...), err
		}
		n, err := r.Read(buf[len(buf):cap(buf)])
		buf = buf[:len(buf)+n]
		if err == io.EOF {
			return buf, nil
		}
		if err != nil {
			return buf, err
		}
	}
}

// HTTPGetKubernetesObjects use HTTP requests to load resources from remote url.
// It runs inside a reconcile and in the admission webhook, so it is bounded: by the workflow HTTP
// timeout the controller is configured with (httpguard.MaxRequestTimeout, set by
// --max-workflow-http-timeout), by MaxRefObjectsResponseBytes of body (not the workflow response
// cap, which is sized for API responses rather than manifest bundles), and by
// MaxKubernetesObjectsPerURL decoded objects. An Application's URLs are fetched through
// HTTPGetKubernetesObjectsWithBudget, which bounds them together as well.
func HTTPGetKubernetesObjects(ctx context.Context, url string) ([]*unstructured.Unstructured, error) {
	return HTTPGetKubernetesObjectsWithBudget(ctx, url, nil)
}

// RefObjectsBudget is what the ref-objects URLs of one Application may still fetch together. The
// per-URL bounds alone let an Application multiply its cost by naming more URLs, and the decoded
// objects of every URL stay in memory for the whole parse (a 16 MiB body of small YAML keys
// decodes to some 20 times its size), so the URLs of an Application share one budget of the same
// size as one URL's cap. It is not safe for concurrent use.
type RefObjectsBudget struct {
	bytes   int64
	objects int
}

// NewRefObjectsBudget returns the budget for the ref-objects URLs of one Application:
// MaxRefObjectsBytesPerApplication of body and MaxRefObjectsPerApplication objects.
func NewRefObjectsBudget() *RefObjectsBudget {
	return &RefObjectsBudget{bytes: MaxRefObjectsBytesPerApplication, objects: MaxRefObjectsPerApplication}
}

// HTTPGetKubernetesObjectsWithBudget is HTTPGetKubernetesObjects within budget, which it charges
// with the bytes read and the objects decoded. A nil budget applies the per-URL bounds only.
func HTTPGetKubernetesObjectsWithBudget(ctx context.Context, url string, budget *RefObjectsBudget) ([]*unstructured.Unstructured, error) {
	resp, err := httpGetResponse(ctx, url, nil, httpguard.MaxRequestTimeout)
	if err != nil {
		return nil, err
	}
	//nolint:errcheck
	defer resp.Body.Close()
	body := newCappedReader(resp.Body, MaxRefObjectsResponseBytes, resp.Request.URL)
	maxObjects := MaxKubernetesObjectsPerURL
	if budget != nil {
		if budget.bytes < body.max {
			body.max = budget.bytes
			body.limit = fmt.Sprintf("the %d bytes left of the %d bytes all ref-objects URLs of one Application may fetch together",
				budget.bytes, MaxRefObjectsBytesPerApplication)
		}
		maxObjects = min(maxObjects, budget.objects)
	}
	decoder := yamlv3.NewDecoder(body)
	var uns []*unstructured.Unstructured
	for {
		obj := &unstructured.Unstructured{Object: map[string]interface{}{}}
		if err := decoder.Decode(obj.Object); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return nil, fmt.Errorf("failed to decode object: %w", err)
		}
		if len(uns) == maxObjects {
			if maxObjects < MaxKubernetesObjectsPerURL {
				return nil, fmt.Errorf("%s brings all ref-objects URLs of one Application to more than %d objects, the most they may hold together",
					displayURL(resp.Request.URL), MaxRefObjectsPerApplication)
			}
			return nil, fmt.Errorf("%s holds more than %d objects, the most one URL may hold", displayURL(resp.Request.URL), MaxKubernetesObjectsPerURL)
		}
		uns = append(uns, obj)
	}
	if budget != nil {
		budget.bytes -= body.n
		budget.objects -= len(uns)
	}
	return uns, nil
}

// cappedReader reads at most max bytes from r and fails, rather than reporting EOF, once the
// stream goes past them, so a capped body is never mistaken for a complete one.
type cappedReader struct {
	r   io.Reader
	n   int64
	max int64
	url *neturl.URL
	// limit describes max in the error, when "the <max>-byte limit" does not say enough.
	limit string
}

func newCappedReader(r io.Reader, maxBytes int64, url *neturl.URL) *cappedReader {
	return &cappedReader{r: r, max: maxBytes, url: url}
}

func (c *cappedReader) Read(p []byte) (int, error) {
	if c.n > c.max {
		return 0, c.tooLarge()
	}
	// Read at most one byte past the cap: enough to tell a body of exactly max bytes from a
	// longer one.
	if room := c.max - c.n + 1; int64(len(p)) > room {
		p = p[:room]
	}
	k, err := c.r.Read(p)
	c.n += int64(k)
	if c.n > c.max {
		return k - int(c.n-c.max), c.tooLarge()
	}
	return k, err
}

func (c *cappedReader) tooLarge() error {
	from := "the response"
	if c.url != nil {
		from = displayURL(c.url)
	}
	limit := c.limit
	if limit == "" {
		limit = fmt.Sprintf("the %d-byte limit", c.max)
	}
	return fmt.Errorf("response body from %s exceeds %s", from, limit)
}

// GetCUEParameterValue converts definitions to cue format
func GetCUEParameterValue(cueStr string) (cue.Value, error) {
	template := cuecontext.New().CompileString(cueStr + velacue.BaseTemplate)
	val := template.LookupPath(cue.ParsePath(process.ParameterFieldName))
	if !val.Exists() {
		return cue.Value{}, velacue.ErrParameterNotExist
	}

	return val, nil
}

// GetCUExParameterValue converts definitions with cuex imports to cue format and extracts parameter field.
// An optional *cuex.Compiler can be passed to override the default compiler (e.g. to use one that has
// additional internal packages such as vela/builtin or vela/multicluster registered).
func GetCUExParameterValue(ctx context.Context, cueStr string, compilers ...*cuex.Compiler) (cue.Value, error) {
	compiler := cuex.DefaultCompiler.Get()
	if len(compilers) > 0 && compilers[0] != nil {
		compiler = compilers[0]
	}
	template, err := compiler.CompileStringWithOptions(
		ctx,
		cueStr+velacue.BaseTemplate,
		cuex.DisableResolveProviderFunctions{},
	)
	if err != nil {
		return cue.Value{}, err
	}
	val := template.LookupPath(cue.ParsePath(process.ParameterFieldName))
	if !val.Exists() {
		return cue.Value{}, velacue.ErrParameterNotExist
	}
	return val, nil
}

// GenOpenAPI generates OpenAPI json schema from cue.Instance
func GenOpenAPI(val cue.Value) (b []byte, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("invalid cue definition to generate open api: %v", r)
			debug.PrintStack()
			return
		}
	}()
	if val.Err() != nil {
		return nil, val.Err()
	}
	paramOnlyVal, err := RefineParameterValue(val)
	if err != nil {
		return nil, err
	}
	b, err = encodeOpenAPI(val, paramOnlyVal, RefineParameterValue)
	if err != nil {
		return nil, err
	}
	var out = &bytes.Buffer{}
	_ = json.Indent(out, b, "", "   ")
	return out.Bytes(), nil
}

// GenOpenAPIWithCueX generates OpenAPI json schema from cue.Instance
func GenOpenAPIWithCueX(val cue.Value) (b []byte, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("invalid cue definition to generate open api: %v", r)
			debug.PrintStack()
			return
		}
	}()
	if val.Err() != nil {
		return nil, val.Err()
	}
	paramOnlyVal := FillParameterDefinitionFieldIfNotExist(val)
	b, err = encodeOpenAPI(val, paramOnlyVal, func(v cue.Value) (cue.Value, error) {
		return FillParameterDefinitionFieldIfNotExist(v), nil
	})
	if err != nil {
		return nil, err
	}
	var out = &bytes.Buffer{}
	_ = json.Indent(out, b, "", "   ")
	return out.Bytes(), nil
}

// RefineParameterValue refines cue value to merely include `parameter` identifier
func RefineParameterValue(val cue.Value) (cue.Value, error) {
	cuectx := val.Context()
	defaultValue := cuectx.CompileString("#parameter: {}")
	parameterPath := cue.MakePath(cue.Def(process.ParameterFieldName))
	v := cuectx.CompileString("{}")
	paramVal := val.LookupPath(cue.ParsePath(process.ParameterFieldName))
	switch k := paramVal.IncompleteKind(); k {
	case cue.BottomKind:
		return defaultValue, nil
	default:
		paramOnlyVal := v.FillPath(parameterPath, paramVal)
		return paramOnlyVal, nil
	}
}

// FillParameterDefinitionFieldIfNotExist refines cue value to merely include `parameter` identifier
func FillParameterDefinitionFieldIfNotExist(val cue.Value) cue.Value {
	defaultValue := cuecontext.New().CompileString("#parameter: {}")
	defPath := cue.ParsePath("#" + process.ParameterFieldName)
	if paramVal := val.LookupPath(cue.ParsePath(process.ParameterFieldName)); paramVal.Exists() {
		if paramVal.IncompleteKind() == cue.BottomKind {
			return defaultValue
		}
		paramOnlyVal := val.Context().CompileString("{}").FillPath(defPath, paramVal)
		return paramOnlyVal
	}
	return defaultValue
}

// RealtimePrintCommandOutput prints command output in real time
// If logFile is "", it will prints the stdout, or it will write to local file
func RealtimePrintCommandOutput(cmd *exec.Cmd, logFile string) error {
	var writer io.Writer
	if logFile == "" {
		writer = io.MultiWriter(os.Stdout)
	} else {
		if _, err := os.Stat(filepath.Dir(logFile)); err != nil {
			return err
		}
		f, err := os.Create(filepath.Clean(logFile))
		if err != nil {
			return err
		}
		writer = io.MultiWriter(f)
	}
	cmd.Stdout = writer
	cmd.Stderr = writer
	return cmd.Run()
}

// AskToChooseOneNamespace ask for choose one namespace as env
func AskToChooseOneNamespace(c client.Client, envMeta *types.EnvMeta) error {
	var nsList v1.NamespaceList
	if err := c.List(context.TODO(), &nsList); err != nil {
		return err
	}
	var ops = []string{CreateCustomNamespace}
	for _, r := range nsList.Items {
		ops = append(ops, r.Name)
	}
	prompt := &survey.Select{
		Message: "Would you like to choose an existing namespaces as your env?",
		Options: ops,
	}
	err := survey.AskOne(prompt, &envMeta.Namespace)
	if err != nil {
		return fmt.Errorf("choosing namespace err %w", err)
	}
	if envMeta.Namespace == CreateCustomNamespace {
		err = survey.AskOne(&survey.Input{
			Message: "Please name the new namespace:",
		}, &envMeta.Namespace)
		if err != nil {
			return err
		}
		return nil
	}
	for _, ns := range nsList.Items {
		if ns.Name == envMeta.Namespace && envMeta.Name == "" {
			envMeta.Name = ns.Labels[oam.LabelNamespaceOfEnvName]
			return nil
		}
	}
	return nil
}

// ReadYamlToObject will read a yaml K8s object to runtime.Object
func ReadYamlToObject(path string, object k8sruntime.Object) error {
	data, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		return err
	}
	return yaml.Unmarshal(data, object)
}

// ParseTerraformVariables get variables from Terraform Configuration
func ParseTerraformVariables(configuration string) (map[string]*tfconfig.Variable, map[string]*tfconfig.Output, error) {
	p := hclparse.NewParser()
	hclFile, diagnostic := p.ParseHCL([]byte(configuration), "")
	if diagnostic != nil {
		return nil, nil, errors.New(diagnostic.Error())
	}
	mod := tfconfig.Module{Variables: map[string]*tfconfig.Variable{}, Outputs: map[string]*tfconfig.Output{}}
	diagnostic = tfconfig.LoadModuleFromFile(hclFile, &mod)
	if diagnostic != nil {
		return nil, nil, errors.New(diagnostic.Error())
	}
	return mod.Variables, mod.Outputs, nil
}

// GenerateUnstructuredObj generate UnstructuredObj
func GenerateUnstructuredObj(name, ns string, gvk schema.GroupVersionKind) *unstructured.Unstructured {
	u := &unstructured.Unstructured{}
	u.SetGroupVersionKind(gvk)
	u.SetName(name)
	u.SetNamespace(ns)
	return u
}

// SetSpecObjIntoUnstructuredObj set UnstructuredObj spec field
func SetSpecObjIntoUnstructuredObj(spec interface{}, u *unstructured.Unstructured) error {
	bts, err := json.Marshal(spec)
	if err != nil {
		return err
	}
	data := make(map[string]interface{})
	if err := json.Unmarshal(bts, &data); err != nil {
		return err
	}
	_ = unstructured.SetNestedMap(u.Object, data, "spec")
	return nil
}

// NewK8sClient init a local k8s client which add oamcore scheme
func NewK8sClient() (client.Client, error) {
	conf, err := config.GetConfig()
	if err != nil {
		return nil, err
	}
	scheme := k8sruntime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		return nil, err
	}
	if err := oamcore.AddToScheme(scheme); err != nil {
		return nil, err
	}
	if err := configoam.AddToScheme(scheme); err != nil {
		return nil, err
	}

	k8sClient, err := client.New(conf, client.Options{Scheme: scheme})
	if err != nil {
		return nil, err
	}
	return k8sClient, nil
}
