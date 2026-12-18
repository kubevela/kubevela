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

// Detects chart source type (OCI / URL / repo) and fetches charts with a TTL-bounded in-memory cache.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	neturl "net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/kubevela/pkg/cache"
	"github.com/pkg/errors"
	"golang.org/x/sync/semaphore"
	"golang.org/x/sync/singleflight"
	"helm.sh/helm/v3/pkg/chart"
	"helm.sh/helm/v3/pkg/chart/loader"
	"helm.sh/helm/v3/pkg/registry"
	"helm.sh/helm/v3/pkg/repo"
	"k8s.io/klog/v2"
	"sigs.k8s.io/yaml"

	"github.com/oam-dev/kubevela/pkg/registry/component"
	"github.com/oam-dev/kubevela/pkg/utils/common"
)

// detectChartSourceType detects the type of chart source based on the source string
func detectChartSourceType(source string) string {
	// OCI registry detection
	if strings.HasPrefix(source, "oci://") {
		return "oci"
	}

	// Direct URL detection
	if strings.HasSuffix(source, ".tgz") || strings.HasSuffix(source, ".tar.gz") {
		return "url"
	}

	// HTTP/HTTPS URL detection
	if strings.HasPrefix(source, "http://") || strings.HasPrefix(source, "https://") {
		return "url"
	}

	// Default to repository-based chart
	return "repo"
}

// sourceCacheID returns a short, collision-free id for a chart source string.
// Replacing "/" with "-" is not enough: oci://host/charts/app and
// oci://host/charts-app would otherwise share one cache entry.
func sourceCacheID(source string) string {
	sum := sha256.Sum256([]byte(source))
	return hex.EncodeToString(sum[:])[:16]
}

// repoCacheTag returns a short, stable discriminator for the chart repository
// a repo-type source resolves against, or "" when the source string already
// identifies its own origin (oci:// and direct .tgz URLs).
func repoCacheTag(sourceType, repoURL string) string {
	if sourceType != sourceTypeRepo || repoURL == "" {
		return ""
	}
	// Trailing slashes are insignificant to the index.yaml fetch, so
	// normalise them away to avoid two entries for one repository.
	sum := sha256.Sum256([]byte(strings.TrimRight(repoURL, "/")))
	return hex.EncodeToString(sum[:])[:16]
}

// isMutableVersion determines if a version string represents a mutable tag
func isMutableVersion(version string) bool {
	// OCI digests are content-addressed, so they never change. ':' cannot appear in a tag.
	if strings.HasPrefix(strings.ToLower(version), "sha256:") {
		return false
	}

	// Common mutable tags
	mutableTags := []string{"latest", "dev", "develop", "main", "master", "edge", "canary", "nightly"}

	// Check for exact matches (case-insensitive)
	lowerVersion := strings.ToLower(version)
	for _, tag := range mutableTags {
		if lowerVersion == tag {
			return true
		}
	}

	// Check for branch-like patterns (e.g., "feature-*", "release-*")
	if strings.Contains(version, "-SNAPSHOT") ||
		strings.Contains(version, "-dev") ||
		strings.Contains(version, "-alpha") ||
		strings.Contains(version, "-beta") ||
		strings.Contains(version, "-rc") {
		return true
	}

	// Semantic versions are typically immutable
	// Simple check: if it starts with 'v' followed by a digit, or just digits
	if strings.HasPrefix(version, "v") && len(version) > 1 {
		if version[1] >= '0' && version[1] <= '9' {
			return false // Likely a semantic version like v1.2.3
		}
	}
	if len(version) > 0 && version[0] >= '0' && version[0] <= '9' {
		return false // Likely a semantic version like 1.2.3
	}

	// Default to mutable for safety (shorter cache)
	return true
}

// Miss-reason label values for HelmChartCacheMissesTotal.
const (
	missReasonAbsent  string = "absent"  // key not present in cache (first request)
	missReasonExpired string = "expired" // TTL expired (detected via OnEvict callback)
	missReasonEvicted string = "evicted" // evicted by LRU capacity pressure
	missReasonCorrupt string = "corrupt" // entry existed but failed to load as a valid chart archive
)

// chartFetchResult carries the outcome of a chart fetch back to every caller
// of the singleflight so hit/miss accounting happens per caller rather than
// only once per deduplicated key.
type chartFetchResult struct {
	chart      *chart.Chart
	cacheHit   bool
	missReason string // populated only when cacheHit is false
}

// fetchChart fetches a Helm chart from the specified source
func (p *Provider) fetchChart(ctx context.Context, params *ChartSourceParams, options *RenderOptionsParams, appNamespace, releaseNamespace string) (*chart.Chart, error) {
	sourceType := detectChartSourceType(params.Source)

	// When the source declares auth.secretRef, the cache key is bound to a
	// hash of the resolved Secret data. Rotating the Secret (or creating a
	// new Application that points at a different Secret) invalidates the
	// cache automatically and forces a fresh registry call that exercises
	// the new credentials at the wire. Without this binding, cached chart
	// bytes pulled by an earlier authorized request would be served to a
	// subsequent request whose Secret no longer authenticates against the
	// registry — a real auth bypass for the cache TTL window.
	ctx = withResolvedAuth(ctx, authSecretFor(ctx, params, appNamespace))
	authTag, err := computeAuthCacheTag(ctx, params, appNamespace, releaseNamespace)
	if err != nil {
		return nil, err
	}

	// Build cache key: <cache_key_prefix>/<source_type>/<source>/<version>[/auth-<tag>]
	// For repo sources, Source is a bare chart name, so a hash-derived tag of
	// RepoURL is folded into the key to prevent charts of the same name and
	// version from colliding across different repositories. OCI (oci://) and
	// direct URL (.tgz/http) sources already carry their origin inside Source
	// and thus need no extra discriminator.
	sourceID := sourceCacheID(params.Source)
	if repoTag := repoCacheTag(sourceType, params.RepoURL); repoTag != "" {
		sourceID = sourceID + "/repo-" + repoTag
	}

	var cacheKey string
	if options != nil && options.Cache != nil && options.Cache.Key != "" {
		// User provided cache key
		cacheKey = fmt.Sprintf("%s/%s/%s/%s",
			options.Cache.Key,
			sourceType,
			sourceID,
			params.Version)
	} else {
		// No cache key provided - use source-based key
		cacheKey = fmt.Sprintf("%s/%s/%s",
			sourceType,
			sourceID,
			params.Version)
	}
	if authTag != "" {
		cacheKey = cacheKey + "/auth-" + authTag
	}

	// Check if caching is disabled
	if options != nil && options.Cache != nil && options.Cache.TTL == "0" {
		klog.V(4).Info("Cache disabled for this chart")
		chartBytes, err := p.fetchChartWithoutCache(ctx, params, sourceType, appNamespace, releaseNamespace)
		if err != nil {
			return nil, err
		}
		chart, err := loader.LoadArchive(bytes.NewReader(chartBytes))
		if err != nil {
			return nil, errors.Wrap(err, "failed to load chart archive")
		}

		return chart, nil
	}
	// The fetch is shared by every render of this chart and key, so it runs on a context with the
	// first caller's values but not its cancellation; each caller stops waiting on its own
	// context. Detached from every caller, the flight gets a deadline of its own, so no flight
	// outlives chartFlightTimeout even when no caller is waiting for it any more.
	flightParent := context.WithoutCancel(ctx)
	flight := p.chartFlight.DoChan(cacheKey, func() (interface{}, error) {
		detachedFetches.Add(1)
		defer detachedFetches.Add(-1)
		ctx, cancel := context.WithTimeout(flightParent, chartFlightTimeout)
		defer cancel()
		missReason := missReasonAbsent

		// Check if we have a cached chart. The auth-bound cache key above is
		// the primary guard against stale credentials. The explicit resolver
		// re-check below remains as a belt-and-suspenders measure: it catches
		// a missing or malformed Secret immediately, with the same RFC-cited
		// errors the cache-miss path would surface, instead of returning a
		// confusing cache-hit chart for a misconfigured request.
		if cached, found := p.cache.Get(cacheKey); found && cached != nil {
			if ch, err := loader.LoadArchive(bytes.NewReader(cached)); err == nil {
				// authTag is set whenever credentials apply, from chart.auth or
				// from a Helm registry, so an anonymous chart skips the re-check.
				if authTag != "" {
					if _, _, err := resolveHTTPOptions(ctx, params, appNamespace, releaseNamespace, sourceType); err != nil {
						return nil, err
					}
				}
				klog.V(3).Infof("Using cached chart with key: %s", cacheKey)
				return &chartFetchResult{chart: ch, cacheHit: true}, nil
			}
			klog.V(2).Infof("Cached chart with key %s failed to load, evicting and refetching", cacheKey)
			p.cache.Delete(cacheKey)
			missReason = missReasonCorrupt
		} else {
			// Set reason for cache miss
			if reason, ok := p.cacheRecentEvictions.Get(cacheKey); ok {
				p.cacheRecentEvictions.Delete(cacheKey)
				missReason = reason
			}
		}

		klog.V(4).Infof("Cache miss for key: %s, fetching chart", cacheKey)

		ch, err := p.fetchChartWithoutCache(ctx, params, sourceType, appNamespace, releaseNamespace)
		if err != nil {
			return nil, err
		}

		chart, err := loader.LoadArchive(bytes.NewReader(ch))
		if err != nil {
			p.cache.Delete(cacheKey)
			return nil, errors.Wrap(err, "failed to load chart archive")
		}
		// Determine cache TTL
		cacheTTL := p.determineCacheTTL(params.Version, options)

		// Cache the chart with appropriate TTL
		if cacheTTL > 0 {
			p.cache.Put(cacheKey, ch, cacheTTL)
			HelmChartCacheBytes.Set(float64(p.cache.CurrentBytes()))
			klog.V(3).Infof("Cached chart with key: %s (TTL: %v)", cacheKey, cacheTTL)
		}
		return &chartFetchResult{chart: chart, cacheHit: false, missReason: missReason}, nil
	})
	var v interface{}
	select {
	case r := <-flight:
		v, err = r.Val, r.Err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if err != nil {
		return nil, err
	}
	res, ok := v.(*chartFetchResult)
	if !ok {
		return nil, fmt.Errorf("unexpected type in cache for key %s: %T", cacheKey, v)
	}

	// Update metrics based on cache hit or miss
	if res.cacheHit {
		HelmChartCacheHitsTotal.Inc()
	} else {
		HelmChartCacheMissesTotal.WithLabelValues(res.missReason).Inc()
	}
	return res.chart, nil
}

// fetchChartWithoutCache fetches a chart without using cache
func (p *Provider) fetchChartWithoutCache(ctx context.Context, params *ChartSourceParams, sourceType string, appNamespace, releaseNamespace string) ([]byte, error) {
	switch sourceType {
	case "oci":
		return p.fetchOCIChart(ctx, params, appNamespace, releaseNamespace)
	case "url":
		return p.fetchURLChart(ctx, params, appNamespace, releaseNamespace)
	case "repo":
		return p.fetchRepoChart(ctx, params, appNamespace, releaseNamespace)
	default:
		return nil, fmt.Errorf("unsupported chart source type: %s", sourceType)
	}
}

// determineCacheTTL determines the cache TTL based on configuration and version type
func (p *Provider) determineCacheTTL(version string, options *RenderOptionsParams) time.Duration {
	// Check for explicit cache configuration in options
	if options != nil && options.Cache != nil {
		// If single TTL is specified, use it for all versions
		if options.Cache.TTL != "" && options.Cache.TTL != "0" {
			if duration, err := time.ParseDuration(options.Cache.TTL); err == nil {
				klog.V(4).Infof("Using explicit TTL from options: %v", duration)
				return duration
			} else {
				klog.Warningf("Invalid cache TTL %q, using defaults: %v", options.Cache.TTL, err)
			}
		}

		// Check for version-specific TTLs
		if isMutableVersion(version) {
			if options.Cache.MutableTTL != "" {
				if duration, err := time.ParseDuration(options.Cache.MutableTTL); err == nil {
					klog.V(4).Infof("Using mutable TTL from options: %v", duration)
					return duration
				} else {
					klog.Warningf("Invalid mutable cache TTL %q: %v", options.Cache.MutableTTL, err)
				}
			}
		} else {
			if options.Cache.ImmutableTTL != "" {
				if duration, err := time.ParseDuration(options.Cache.ImmutableTTL); err == nil {
					klog.V(4).Infof("Using immutable TTL from options: %v", duration)
					return duration
				} else {
					klog.Warningf("Invalid immutable cache TTL %q: %v", options.Cache.ImmutableTTL, err)
				}
			}
		}
	}

	// Fall back to provider defaults
	if isMutableVersion(version) {
		klog.V(4).Infof("Version %q detected as mutable, using default TTL of %v", version, p.cacheTTL.MutableVersionTTL)
		return p.cacheTTL.MutableVersionTTL
	}

	klog.V(4).Infof("Version %q detected as immutable, using default TTL of %v", version, p.cacheTTL.ImmutableVersionTTL)
	return p.cacheTTL.ImmutableVersionTTL
}

// ociPullTimeout bounds one OCI chart pull.
const ociPullTimeout = 5 * time.Minute

// chartHTTPFetchTimeout bounds one chart archive or index.yaml download over HTTP(S), from the
// dial to the last byte. It matches ociPullTimeout, so every chart source has the same bound.
const chartHTTPFetchTimeout = ociPullTimeout

// chartFlightTimeout bounds one shared chart fetch, which runs detached from its callers'
// cancellation. A repository fetch is an index download plus a chart download, so it is twice
// the bound on one download. A variable only so tests can shorten it.
var chartFlightTimeout = 2 * chartHTTPFetchTimeout

// chartHTTPGetLimits are the bounds on one chart or index download over HTTP(S).
func chartHTTPGetLimits() common.HTTPGetLimits {
	return common.HTTPGetLimits{Timeout: chartHTTPFetchTimeout, MaxBytes: chartMaxBytes, MaxBytesHint: chartMaxBytesHint}
}

// chartMaxBytesHint names the controller flag and chart value that set chartMaxBytes.
const chartMaxBytesHint = "raise --helm-chart-max-bytes / helmChart.maxBytes"

// contextTransport makes every request with ctx, for a client whose caller passes none.
type contextTransport struct {
	base http.RoundTripper
	ctx  context.Context
}

func (t contextTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return t.base.RoundTrip(req.WithContext(t.ctx))
}

// boundToContext is c with every request made with ctx.
func boundToContext(c *http.Client, ctx context.Context) *http.Client {
	base := c.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	c.Transport = contextTransport{base: base, ctx: ctx}
	return c
}

// ociPullMetadataBytes is what one OCI chart pull may read on top of the chart cap: the
// manifest, the chart's config, an optional provenance file and the registry's token responses.
// For a Helm chart these are a few KiB together; 1 MiB is generous while keeping the whole pull
// near the chart cap.
const ociPullMetadataBytes int64 = 1 << 20

// ociPullHTTPClient is the HTTP client one OCI chart pull uses: every request is made with ctx,
// and the responses are held to maxBytes (see ociPullBudget). What the pull reads is also
// charged to helmDownloads, with the chart downloads over HTTP(S), and to the share of the
// namespace recorded on ctx (withDownloadNamespace), until the returned release is called.
func ociPullHTTPClient(ctx context.Context, maxBytes int64) (*http.Client, func()) {
	c := boundToContext(common.GuardedHTTPClient(), ctx)
	b := &ociPullBudget{base: c.Transport, maxBytes: maxBytes, budget: maxBytes + ociPullMetadataBytes,
		shared: helmDownloads.forOCIPull(downloadNamespaceOf(ctx))}
	c.Transport = b
	return c, b.releaseShared
}

// ociPullBudget bounds what one OCI chart pull reads. Helm's registry client copies the
// manifest's whole graph into memory and trusts each descriptor's declared size, so the bounds
// are enforced on the client's transport:
//   - a response whose Content-Length is over maxBytes is refused unread;
//   - a manifest or index naming a config, layer or child manifest declared over maxBytes is
//     refused before that descriptor is fetched;
//   - the declared lengths, and every body as it streams, are counted against one budget for
//     the whole pull (maxBytes plus ociPullMetadataBytes), so neither a body longer than its
//     declaration nor an index fanning out to many charts can read more.
type ociPullBudget struct {
	base     http.RoundTripper
	maxBytes int64
	budget   int64
	declared atomic.Int64 // sum of the Content-Length of the responses so far
	read     atomic.Int64 // bytes read from all bodies so far
	// shared, if set, is charged every byte read (held), and refusing them fails the read. Once
	// released, nothing more is charged: a read after it fails.
	shared   common.ReadBudget
	mu       sync.Mutex
	held     int64
	released bool
	// failure is the first bound the pull ran into (fail), for explain.
	failure error
}

// fail records err as the bound the pull ran into, unless one was recorded before, and returns it.
func (b *ociPullBudget) fail(err error) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.failure == nil {
		b.failure = err
	}
	return err
}

// explain is the error a failed pull reports: err, or the bound the pull ran into when there is
// one. The registry client does not always pass a read's error on: when the bound is reached on
// the read that checks a blob has ended, oras reports "trailing data" instead, so which message
// the caller saw depended on which of the concurrent blob copies hit the bound first.
func (b *ociPullBudget) explain(err error) error {
	if err == nil {
		return nil
	}
	b.mu.Lock()
	failure := b.failure
	b.mu.Unlock()
	if failure == nil || errors.Is(err, failure) {
		return err
	}
	return fmt.Errorf("%w (the registry client reported: %w)", failure, err)
}

// errOCIPullReleased fails a read that comes after the pull's share of the download budget was
// given back.
var errOCIPullReleased = errors.New("the OCI chart pull has ended; its download budget was given back")

// chargeShared charges n bytes read to shared.
func (b *ociPullBudget) chargeShared(n int64) error {
	if b.shared == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.released {
		return errOCIPullReleased
	}
	if err := b.shared.Reserve(n); err != nil {
		return err
	}
	b.held += n
	return nil
}

// releaseShared gives back to shared what the pull was charged, and refuses any later read. It
// may be called more than once.
func (b *ociPullBudget) releaseShared() {
	if b.shared == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.released = true
	b.shared.Release(b.held)
	b.held = 0
}

func (b *ociPullBudget) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := b.base.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	if resp.ContentLength > b.maxBytes {
		_ = resp.Body.Close()
		return nil, b.declaredTooLarge(req.URL.Path, resp.ContentLength)
	}
	// Declared lengths are summed too, so a pull that would go over the budget fails here, with
	// this error, rather than part-way through a body, where the registry client may report it
	// as a malformed blob.
	if resp.ContentLength > 0 && req.Method != http.MethodHead && b.declared.Add(resp.ContentLength) > b.budget {
		_ = resp.Body.Close()
		return nil, b.fail(b.overBudget())
	}
	resp.Body = &ociPullBody{ReadCloser: resp.Body, b: b}
	if req.Method != http.MethodGet || !strings.Contains(req.URL.Path, "/manifests/") || resp.StatusCode != http.StatusOK {
		return resp, nil
	}
	// A manifest is small (oras reads at most 4 MiB of one) and counted against the budget.
	m, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		return nil, err
	}
	if err := b.checkDeclaredSizes(req.URL.Path, m); err != nil {
		return nil, err
	}
	resp.Body = io.NopCloser(bytes.NewReader(m))
	return resp, nil
}

// checkDeclaredSizes refuses a manifest or index that names a descriptor over maxBytes. A body
// that is not a manifest is left for the registry client to reject.
func (b *ociPullBudget) checkDeclaredSizes(path string, manifest []byte) error {
	type descriptor struct {
		Digest string `json:"digest"`
		Size   int64  `json:"size"`
	}
	var m struct {
		Config    *descriptor  `json:"config"`
		Layers    []descriptor `json:"layers"`
		Manifests []descriptor `json:"manifests"`
	}
	if err := json.Unmarshal(manifest, &m); err != nil {
		return nil //nolint:nilerr // not a manifest: left for the registry client to reject
	}
	descs := append(append([]descriptor{}, m.Layers...), m.Manifests...)
	if m.Config != nil {
		descs = append(descs, *m.Config)
	}
	for _, d := range descs {
		if d.Size > b.maxBytes {
			return b.declaredTooLarge(path+" names "+d.Digest+", which", d.Size)
		}
	}
	return nil
}

func (b *ociPullBudget) declaredTooLarge(what string, size int64) error {
	return fmt.Errorf("OCI chart pull: %s declares %d bytes, more than the %d-byte limit on one chart (--helm-chart-max-bytes)", what, size, b.maxBytes)
}

// ociPullBody counts what is read from one response against the pull's budget and fails once
// the pull goes past it.
type ociPullBody struct {
	io.ReadCloser
	b *ociPullBudget
}

func (r *ociPullBody) Read(p []byte) (int, error) {
	room := r.b.budget - r.b.read.Load()
	if room < 0 {
		return 0, r.b.fail(r.b.overBudget())
	}
	// Read at most one byte past the budget: enough to tell a pull of exactly the budget from a
	// longer one.
	if int64(len(p)) > room+1 {
		p = p[:room+1]
	}
	n, err := r.ReadCloser.Read(p)
	if n > 0 {
		if serr := r.b.chargeShared(int64(n)); serr != nil {
			return 0, r.b.fail(serr)
		}
	}
	if r.b.read.Add(int64(n)) > r.b.budget {
		// The bytes are dropped with the error: a reader that is handed both may keep the bytes
		// and ignore the error (io.ReadFull does once its buffer is full).
		return 0, r.b.fail(r.b.overBudget())
	}
	return n, err
}

func (b *ociPullBudget) overBudget() error {
	return fmt.Errorf("the OCI chart pull read more than %d bytes, the limit on one chart (--helm-chart-max-bytes, %d bytes) plus %d bytes of manifests and metadata",
		b.budget, b.maxBytes, ociPullMetadataBytes)
}

// fetchOCIChart fetches a chart from an OCI registry.
func (p *Provider) fetchOCIChart(ctx context.Context, params *ChartSourceParams, appNamespace, releaseNamespace string) ([]byte, error) {
	ctx = withDownloadNamespace(ctx, downloadNamespace(ctx, appNamespace, releaseNamespace))
	httpOpts, rawDockerCfg, err := resolveHTTPOptions(ctx, params, appNamespace, releaseNamespace, sourceTypeOCI)
	if err != nil {
		return nil, errors.Wrap(err, "auth resolution failed")
	}

	// The registry client dials through the outbound guard, as every other chart fetch does. Its
	// requests carry no context, so each is bound to the pull's: the whole pull ends within
	// ociPullTimeout, and with the render when that is cancelled.
	pullCtx, cancel := context.WithTimeout(ctx, ociPullTimeout)
	defer cancel()
	// Released by awaitOCIPull once the pull has ended: the chart is then the caller's (as in
	// fetchURLChart).
	httpClient, releaseDownload := ociPullHTTPClient(pullCtx, chartMaxBytes)
	pullBudget := httpClient.Transport.(*ociPullBudget)
	clientOpts := []registry.ClientOption{registry.ClientOptHTTPClient(httpClient)}
	if httpOpts != nil || rawDockerCfg != nil {
		host := extractRegistryHost(params.Source, params.RepoURL)
		credFile, cleanup, werr := writeOCIRegistryConfigFile(httpOpts, rawDockerCfg, host)
		if werr != nil {
			return nil, errors.Wrap(werr, "failed to materialize OCI credentials file")
		}
		defer cleanup()
		clientOpts = append(clientOpts, registry.ClientOptCredentialsFile(credFile))
	}
	if httpOpts != nil && httpOpts.PlainHTTP {
		clientOpts = append(clientOpts, registry.ClientOptPlainHTTP())
	}

	registryClient, err := registry.NewClient(clientOpts...)
	if err != nil {
		return nil, errors.Wrap(err, "failed to create OCI registry client")
	}

	ref := strings.TrimPrefix(params.Source, "oci://")
	if params.Version != "" {
		ref = fmt.Sprintf("%s:%s", ref, params.Version)
	}
	result, err := awaitOCIPull(pullCtx, func() (*registry.PullResult, error) { return registryClient.Pull(ref) }, releaseDownload)
	if err = pullBudget.explain(err); err != nil {
		return nil, errors.Wrapf(err, "failed to pull OCI chart %s", ref)
	}
	// return loader.LoadArchive(bytes.NewReader(result.Chart.Data))
	return result.Chart.Data, nil
}

// awaitOCIPull runs pull until ctx ends (component.AwaitOCICall) and calls release once pull has
// returned. A pull cut off by ctx may still be reading in the background when this returns, so
// it releases its share of the download budget itself, when it ends; one that never started is
// released here. A read after the release is refused (ociPullBudget), so none stays charged.
func awaitOCIPull(ctx context.Context, pull func() (*registry.PullResult, error), release func()) (*registry.PullResult, error) {
	var started atomic.Bool
	result, err := component.AwaitOCICall(ctx, func() (*registry.PullResult, error) {
		detachedFetches.Add(1)
		defer detachedFetches.Add(-1)
		started.Store(true)
		defer release()
		return pull()
	})
	if !started.Load() {
		release()
	}
	return result, err
}

// detachedFetches counts the shared chart and index fetches and the OCI pulls in progress: each
// runs on a goroutine of its own that its callers may have stopped waiting for. Tests wait for it
// to drop to zero before they change a package variable such a fetch reads (the chart cap, a
// timeout, the index cache), so a fetch left running by an earlier test does not race with them.
var detachedFetches atomic.Int64

// fetchURLChart fetches a chart from a direct URL.
func (p *Provider) fetchURLChart(ctx context.Context, params *ChartSourceParams, appNamespace, releaseNamespace string) ([]byte, error) {
	ctx = withDownloadNamespace(ctx, downloadNamespace(ctx, appNamespace, releaseNamespace))
	httpOpts, _, err := resolveHTTPOptions(ctx, params, appNamespace, releaseNamespace, sourceTypeURL)
	if err != nil {
		return nil, errors.Wrap(err, "auth resolution failed")
	}
	if httpOpts == nil {
		httpOpts = &common.HTTPOption{}
	}

	chartBytes, release, err := common.HTTPGetWithBudget(ctx, params.Source, httpOpts, chartHTTPGetLimits(), downloadsOf(ctx))
	if err != nil {
		return nil, errors.Wrapf(err, "failed to download chart from %s", redactURL(params.Source))
	}
	// Downloaded: the archive is now the caller's (and the chart cache's, which is bounded on its
	// own), so it no longer counts against the downloads in progress.
	release()
	return chartBytes, nil
}

// fetchRepoChart fetches a chart from a Helm repository.
func (p *Provider) fetchRepoChart(ctx context.Context, params *ChartSourceParams, appNamespace, releaseNamespace string) ([]byte, error) {
	ctx = withDownloadNamespace(ctx, downloadNamespace(ctx, appNamespace, releaseNamespace))
	if params.RepoURL == "" {
		return nil, fmt.Errorf("repoURL is required for repository-based charts")
	}

	httpOpts, _, err := resolveHTTPOptions(ctx, params, appNamespace, releaseNamespace, sourceTypeRepo)
	if err != nil {
		return nil, errors.Wrap(err, "auth resolution failed")
	}
	if httpOpts == nil {
		httpOpts = &common.HTTPOption{}
	}

	versions, err := repoIndexes.chartVersions(ctx, params.RepoURL, httpOpts, params.Source)
	if err != nil {
		return nil, err
	}
	// Only this chart's entries were kept, already sorted (and shared with other callers, so not
	// sorted here); Get resolves the version among them as it would in the whole index.
	index := repo.IndexFile{Entries: map[string]repo.ChartVersions{}}
	if versions != nil {
		index.Entries[params.Source] = versions
	}

	chartVersion, err := index.Get(params.Source, params.Version)
	if err != nil {
		return nil, fmt.Errorf("version %q of chart %s not found in repository %s: %w", params.Version, params.Source, redactURL(params.RepoURL), err)
	}

	var downloadURL string
	if len(chartVersion.URLs) > 0 {
		downloadURL = chartVersion.URLs[0]
		if !strings.HasPrefix(downloadURL, "http://") && !strings.HasPrefix(downloadURL, "https://") {
			downloadURL = fmt.Sprintf("%s/%s", params.RepoURL, downloadURL)
		}
	} else {
		return nil, fmt.Errorf("no download URL found for chart %s", params.Source)
	}

	// The index is untrusted content: an https repository whose index sends the download to
	// plain http would fetch the chart (and, on the same host, could send the credentials) in
	// cleartext, where anyone on the path can read or replace it. Refuse the downgrade.
	if strings.EqualFold(schemeOf(params.RepoURL), "https") && !strings.EqualFold(schemeOf(downloadURL), "https") {
		return nil, fmt.Errorf("the index of https repository %s lists chart %s at a plain http URL; refusing to download it over an unencrypted connection",
			redactURL(params.RepoURL), params.Source)
	}

	// Credentials are for the repository, so an absolute chart URL in the
	// index that points at another host gets the request without them, as
	// Helm does without --pass-credentials.
	downloadOpts := httpOpts
	if !common.SameOrigin(downloadURL, params.RepoURL) {
		downloadOpts = withoutIdentity(httpOpts)
	}
	chartBytes, release, err := common.HTTPGetWithBudget(ctx, downloadURL, downloadOpts, chartHTTPGetLimits(), downloadsOf(ctx))
	if err != nil {
		return nil, errors.Wrapf(err, "failed to download chart from %s", redactURL(downloadURL))
	}
	release() // as in fetchURLChart
	return chartBytes, nil
}

// schemeOf is the scheme of rawURL, or "" when it does not parse.
func schemeOf(rawURL string) string {
	u, err := neturl.Parse(rawURL)
	if err != nil {
		return ""
	}
	return u.Scheme
}

// helmDownloads is the memory budget of every chart archive and repository index download in
// progress, and of every index from its download until its parse ends: twice the cap on one
// (--helm-chart-max-bytes), plus the metadata one OCI pull may read beside a chart at the cap
// (ociPullMetadataBytes), 65 MiB by default. It bounds what downloads hold in memory, not how
// many run, so a repository that trickles its response holds only about twice what it has sent.
// A download that would pass the budget fails at once with a message to retry
// (common.HTTPGetWithBudget): none waits while holding part of it.
//
// Each download is also charged to its Application's namespace (forNamespace), and the downloads
// of one namespace hold at most the cap together (namespaceLimit), or the cap plus
// ociPullMetadataBytes for an OCI pull (forOCIPull), so one pull of a chart at the cap fits. A
// download is not interrupted when the render that started it gives up (a shared fetch keeps
// going for the other renders waiting on it, and fills the cache for the next try), so without
// the share the Applications of one namespace could keep the whole budget held with
// repositories that stall, and refuse every other namespace's downloads until their fetch
// timeouts.
var helmDownloads = &downloadBudget{}

// downloadBudget is a common.ReadBudget of twice chartMaxBytes plus ociPullMetadataBytes, read
// when bytes are reserved so that InitChartFetch applies to it. Its own Reserve and Release
// charge no namespace; downloads use the views forNamespace and forOCIPull return.
type downloadBudget struct {
	mu   sync.Mutex
	used int64
	// byNamespace is what each namespace's downloads hold; a namespace holding nothing has no
	// entry, so the map is bounded by the downloads in progress.
	byNamespace map[string]int64
}

func (b *downloadBudget) limit() int64 { return 2*chartMaxBytes + ociPullMetadataBytes }

// namespaceLimit is what the downloads of one namespace may hold together: one download at the
// cap. An OCI pull may take ociPullMetadataBytes more (forOCIPull), so the namespace's
// downloads then hold at most the cap plus that. Whatever one namespace does, the cap stays for
// the others, enough for any download of up to two thirds of the cap (its last growth holds the
// old buffer beside the new one while it copies).
func (b *downloadBudget) namespaceLimit() int64 { return chartMaxBytes }

// Reserve implements common.ReadBudget.
func (b *downloadBudget) Reserve(n int64) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.sharedRoom(n); err != nil {
		return err
	}
	b.used += n
	return nil
}

// Release implements common.ReadBudget.
func (b *downloadBudget) Release(n int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.used -= n
}

// sharedRoom fails when n more bytes would pass the budget. b.mu is held.
func (b *downloadBudget) sharedRoom(n int64) error {
	if b.used+n > b.limit() {
		return fmt.Errorf("the Helm chart and repository index downloads in progress already hold %d of the %d bytes they may hold together "+
			"(twice --helm-chart-max-bytes, plus %d bytes for OCI manifests and metadata); retry shortly", b.used, b.limit(), ociPullMetadataBytes)
	}
	return nil
}

// namespaceRoom fails when namespace ns would hold more than its share, plus allowance, once it
// holds after bytes. b.mu is held.
func (b *downloadBudget) namespaceRoom(ns string, after, allowance int64) error {
	limit := b.namespaceLimit() + allowance
	if after <= limit {
		return nil
	}
	what := "--helm-chart-max-bytes"
	if allowance > 0 {
		what = fmt.Sprintf("--helm-chart-max-bytes, plus %d bytes for an OCI pull's manifests and metadata", allowance)
	}
	return fmt.Errorf("the Helm chart and repository index downloads of namespace %q in progress already hold %d of the %d bytes one namespace may hold "+
		"(%s); retry shortly", ns, b.byNamespace[ns], limit, what)
}

// charge adds n bytes to the budget and to namespace ns. b.mu is held.
func (b *downloadBudget) charge(ns string, n int64) {
	b.used += n
	if b.byNamespace == nil {
		b.byNamespace = map[string]int64{}
	}
	b.byNamespace[ns] += n
}

// inUse is how many bytes downloads hold now.
func (b *downloadBudget) inUse() int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.used
}

// inUseBy is how many bytes the downloads of namespace ns hold now.
func (b *downloadBudget) inUseBy(ns string) int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.byNamespace[ns]
}

// forNamespace is the budget the downloads of namespace ns are charged to: helmDownloads, and
// ns's share of it.
func (b *downloadBudget) forNamespace(ns string) *namespaceDownloads {
	return &namespaceDownloads{budget: b, namespace: ns}
}

// forOCIPull is forNamespace for an OCI pull, which reads up to ociPullMetadataBytes of
// manifests and metadata beside the chart: the namespace's share is that much larger for it.
// The budget leaves room for it (limit), so the others keep the cap.
func (b *downloadBudget) forOCIPull(ns string) *namespaceDownloads {
	return &namespaceDownloads{budget: b, namespace: ns, allowance: ociPullMetadataBytes}
}

// namespaceDownloads charges downloads to downloadBudget and to one namespace's share of it.
type namespaceDownloads struct {
	budget    *downloadBudget
	namespace string
	// allowance is what this view may hold over namespaceLimit (forOCIPull).
	allowance int64
}

var _ common.ReadBudgetGrower = &namespaceDownloads{}

// Reserve implements common.ReadBudget.
func (d *namespaceDownloads) Reserve(n int64) error {
	b := d.budget
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.namespaceRoom(d.namespace, b.byNamespace[d.namespace]+n, d.allowance); err != nil {
		return err
	}
	if err := b.sharedRoom(n); err != nil {
		return err
	}
	b.charge(d.namespace, n)
	return nil
}

// Grow implements common.ReadBudgetGrower. The shared budget is charged both buffers while the
// old one is copied, as Reserve would be; the namespace's share is checked against what it holds
// once the old buffer is released, so a namespace may grow one download to the cap.
func (d *namespaceDownloads) Grow(from, to int64) error {
	b := d.budget
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.namespaceRoom(d.namespace, b.byNamespace[d.namespace]-from+to, d.allowance); err != nil {
		return err
	}
	if err := b.sharedRoom(to); err != nil {
		return err
	}
	b.charge(d.namespace, to)
	return nil
}

// Release implements common.ReadBudget. Releasing nothing (an OCI pull that read no byte) is a
// no-op, so it adds no entry and needs no map yet.
func (d *namespaceDownloads) Release(n int64) {
	if n == 0 {
		return
	}
	b := d.budget
	b.mu.Lock()
	defer b.mu.Unlock()
	b.used -= n
	if b.byNamespace[d.namespace] -= n; b.byNamespace[d.namespace] <= 0 {
		delete(b.byNamespace, d.namespace)
	}
}

// downloadNamespaceKey is the context key of the namespace whose share of helmDownloads a
// render's downloads take.
type downloadNamespaceKey struct{}

// withDownloadNamespace records on ctx the namespace whose share of helmDownloads its downloads
// take. A shared fetch runs on a context that keeps the values of its first caller's, so it is
// charged to that caller's namespace.
func withDownloadNamespace(ctx context.Context, ns string) context.Context {
	return context.WithValue(ctx, downloadNamespaceKey{}, ns)
}

// downloadNamespaceOf is the namespace withDownloadNamespace recorded on ctx, or "".
func downloadNamespaceOf(ctx context.Context) string {
	ns, _ := ctx.Value(downloadNamespaceKey{}).(string)
	return ns
}

// downloadsOf is the budget the downloads made with ctx are charged to.
func downloadsOf(ctx context.Context) *namespaceDownloads {
	return helmDownloads.forNamespace(downloadNamespaceOf(ctx))
}

// downloadNamespace is the namespace a chart fetch's downloads are charged to: the Application's,
// as the controller or webhook recorded it, and otherwise the one the template's context names or
// the release's (a CLI render, which records nothing), as for the dry-run slots
// (dryRunSlotNamespace). Not the release's first: where cross-namespace releases are allowed the
// author chooses it, and could spread downloads over namespaces to take more than one share.
func downloadNamespace(ctx context.Context, appNamespace, releaseNamespace string) string {
	if app, err := renderApplication(ctx, nil); err == nil && app.namespace != "" {
		return app.namespace
	}
	if appNamespace != "" {
		return appNamespace
	}
	return releaseNamespace
}

const (
	// repoIndexParseUnits divides chartMaxBytes into the weights of the index parse gate.
	// Parsing an index keeps about 18 times its size live at the peak (measured: 595 MiB of heap
	// for a 32.9 MiB index of 1000 charts with 40 versions each, sigs.k8s.io/yaml into
	// repo.IndexFile), so the indexes parsed at once are bounded by their total size: one at the
	// cap (some 580 MiB at the 32 MiB default) or several smaller ones that add up to it. With
	// the downloads' 65 MiB (helmDownloads) and the chart cache's 256 MiB that is about 900 MiB
	// at the worst, within the controller's default 1Gi limit; two parses at the cap would not be.
	repoIndexParseUnits = 1 << 10
	// repoIndexTTL is how long one chart's entries from an index are reused. Short: a repository
	// publishes new versions, and a mutable version (latest) must see them soon.
	repoIndexTTL = 60 * time.Second
	// repoIndexVersionOverhead is the estimated retained size of one cached chart version on top
	// of its strings: the structs, slice and map headers and pointers.
	repoIndexVersionOverhead = 512
)

// repoIndexFetchTimeout bounds one index download and parse, counted from when the repository's
// turn starts (see repoIndexCache), so time spent queued behind another download from the same
// repository does not count against it. A variable only so tests can shorten it.
var repoIndexFetchTimeout = chartHTTPFetchTimeout

// repoIndexWaitTimeout bounds how long a shared index fetch waits for its repository's turn: a
// flight no caller waits for any more still ends. Each download ahead of it ends within
// repoIndexFetchTimeout.
var repoIndexWaitTimeout = 2 * chartHTTPFetchTimeout

// repoIndexCacheMaxBytes bounds the estimated retained size of all cached chart entries. The key
// (repository, credentials and chart) is chosen by tenants, so the cache is bounded in bytes, not
// only in entries; one chart's entries estimated above a quarter of it are not cached. A variable
// only for tests.
var repoIndexCacheMaxBytes int64 = 32 << 20

// repoIndexes is the process-wide cache of the chart entries read from repository indexes.
var repoIndexes = newRepoIndexCache(context.Background())

// repoIndexCache keeps, for a short while, the entries of one chart read from a repository's
// index.yaml, keyed by the repository, the credentials used and the chart name, so the charts of a
// busy repository do not each download and parse its whole index. Only the requested chart's
// entries are kept, not the index, in a byte-bounded LRU (repoIndexCacheMaxBytes). Concurrent
// misses for one key share a download. Downloads from one repository take turns (repoTurns), so
// a repository that is slow to answer delays only lookups in itself; downloads from different
// repositories run at once, bounded together in bytes (helmDownloads), and their parses are
// bounded by the total size parsed at once (parses).
type repoIndexCache struct {
	entries   *cache.LRUStore[string, repoIndexEntry]
	flight    singleflight.Group
	repoTurns keyedMutex
	parses    *semaphore.Weighted
	now       func() time.Time
}

type repoIndexEntry struct {
	versions repo.ChartVersions
	expires  time.Time
}

// newRepoIndexCache returns an empty cache whose sweeper stops with ctx.
func newRepoIndexCache(ctx context.Context) *repoIndexCache {
	entries, err := cache.NewLRUStore[string, repoIndexEntry](ctx, cache.Options[string, repoIndexEntry]{
		MaxBytes: repoIndexCacheMaxBytes,
		SizeOf: func(key string, e repoIndexEntry) int64 {
			return int64(len(key)) + chartVersionsSize(e.versions)
		},
		SweepInterval: repoIndexTTL,
	})
	if err != nil {
		klog.Fatalf("Failed to create the helm repository index cache: %v", err)
	}
	return &repoIndexCache{
		entries: entries,
		parses:  semaphore.NewWeighted(repoIndexParseUnits),
		now:     time.Now,
	}
}

// parseWeight is the weight of parsing an index of n bytes at the parse gate: its share of
// chartMaxBytes, at least one unit and at most all of them.
func parseWeight(n int) int64 {
	w := (int64(n)*repoIndexParseUnits + chartMaxBytes - 1) / max(chartMaxBytes, 1)
	return min(max(w, 1), repoIndexParseUnits)
}

// keyedMutex is a set of mutexes by key, each waited for with a context. A key's entry exists
// only while it is held or waited for.
type keyedMutex struct {
	mu    sync.Mutex
	turns map[string]*keyedTurn
}

type keyedTurn struct {
	ch   chan struct{} // holds a token while the key is held
	refs int           // holders and waiters
}

// lock takes key, waiting until it is free or ctx ends, and returns the function that frees it.
func (k *keyedMutex) lock(ctx context.Context, key string) (func(), error) {
	k.mu.Lock()
	if k.turns == nil {
		k.turns = map[string]*keyedTurn{}
	}
	t := k.turns[key]
	if t == nil {
		t = &keyedTurn{ch: make(chan struct{}, 1)}
		k.turns[key] = t
	}
	t.refs++
	k.mu.Unlock()
	done := func() {
		k.mu.Lock()
		if t.refs--; t.refs == 0 {
			delete(k.turns, key)
		}
		k.mu.Unlock()
	}
	select {
	case t.ch <- struct{}{}:
		return func() { <-t.ch; done() }, nil
	case <-ctx.Done():
		done()
		return nil, ctx.Err()
	}
}

// waiting is how many callers hold or wait for key.
func (k *keyedMutex) waiting(key string) int {
	k.mu.Lock()
	defer k.mu.Unlock()
	if t := k.turns[key]; t != nil {
		return t.refs
	}
	return 0
}

// repoTurnKey identifies a repository for its turns: every chart and every set of credentials of
// one repository URL take turns together.
func repoTurnKey(repoURL string) string { return strings.TrimRight(repoURL, "/") }

// chartVersionsSize estimates the memory one chart's cached entries retain: the strings they
// hold plus repoIndexVersionOverhead per version.
func chartVersionsSize(versions repo.ChartVersions) int64 {
	strs := func(ss []string) int64 {
		var n int64
		for _, s := range ss {
			n += int64(len(s)) + 16
		}
		return n
	}
	var n int64
	for _, v := range versions {
		if v == nil {
			continue
		}
		n += repoIndexVersionOverhead + strs(v.URLs) + int64(len(v.Digest)+len(v.ChecksumDeprecated)+len(v.EngineDeprecated))
		m := v.Metadata
		if m == nil {
			continue
		}
		n += int64(len(m.Name) + len(m.Home) + len(m.Version) + len(m.Description) + len(m.Icon) + len(m.APIVersion) +
			len(m.Condition) + len(m.Tags) + len(m.AppVersion) + len(m.KubeVersion) + len(m.Type))
		n += strs(m.Sources) + strs(m.Keywords)
		for k, a := range m.Annotations {
			n += int64(len(k)+len(a)) + 32
		}
		for _, mt := range m.Maintainers {
			if mt != nil {
				n += int64(len(mt.Name)+len(mt.Email)+len(mt.URL)) + 64
			}
		}
		for _, d := range m.Dependencies {
			if d != nil {
				n += int64(len(d.Name)+len(d.Version)+len(d.Repository)+len(d.Condition)+len(d.Alias)) + strs(d.Tags) +
					int64(len(d.ImportValues))*64 + 128
			}
		}
	}
	return n
}

// repoIndexKey identifies an index read: the repository, a digest of the credentials (an entry
// read with one tenant's credentials must not serve another's, and the key must not hold them in
// the clear) and the chart.
func repoIndexKey(repoURL string, opts *common.HTTPOption, chart string) string {
	h := sha256.New()
	for _, part := range []string{strings.TrimRight(repoURL, "/"), chart, opts.Username, opts.Password, opts.BearerToken,
		opts.CaFile, opts.CertFile, opts.KeyFile, strconv.FormatBool(opts.InsecureSkipTLS)} {
		h.Write([]byte(part))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// chartVersions returns the entries of chart in the index of repoURL, from the cache or by
// downloading the index. Concurrent callers for one key share a download, which runs on a context
// of its own (detached from every caller), so one caller giving up does not fail the others; each
// caller stops waiting when its own ctx ends. The shared download first waits for its
// repository's turn (repoTurns, at most repoIndexWaitTimeout), and only then starts its own
// deadline (repoIndexFetchTimeout).
func (c *repoIndexCache) chartVersions(ctx context.Context, repoURL string, opts *common.HTTPOption, chart string) (repo.ChartVersions, error) {
	key := repoIndexKey(repoURL, opts, chart)
	if versions, ok := c.get(key); ok {
		return versions, nil
	}
	flightParent := context.WithoutCancel(ctx)
	flight := c.flight.DoChan(key, func() (interface{}, error) {
		detachedFetches.Add(1)
		defer detachedFetches.Add(-1)
		if versions, ok := c.get(key); ok {
			return versions, nil
		}
		wctx, cancelWait := context.WithTimeout(flightParent, repoIndexWaitTimeout)
		unlock, err := c.repoTurns.lock(wctx, repoTurnKey(repoURL))
		cancelWait()
		if err != nil {
			return nil, errors.Wrapf(err, "waiting for another download of the index of repository %s", redactURL(repoURL))
		}
		defer unlock()
		fctx, cancel := context.WithTimeout(flightParent, repoIndexFetchTimeout)
		defer cancel()
		versions, err := c.fetchChartVersions(fctx, repoURL, opts, chart)
		if err != nil {
			return nil, err
		}
		c.put(key, versions)
		return versions, nil
	})
	select {
	case r := <-flight:
		if r.Err != nil {
			return nil, r.Err
		}
		return r.Val.(repo.ChartVersions), nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (c *repoIndexCache) get(key string) (repo.ChartVersions, bool) {
	e, ok := c.entries.Get(key)
	if !ok {
		return nil, false
	}
	if !c.now().Before(e.expires) {
		c.entries.Delete(key)
		return nil, false
	}
	return e.versions, true
}

func (c *repoIndexCache) put(key string, versions repo.ChartVersions) {
	e := repoIndexEntry{versions: versions, expires: c.now().Add(repoIndexTTL)}
	// One chart's entries large enough to crowd out most others are not cached: each lookup
	// downloads the index again, within the fetch bounds.
	if int64(len(key))+chartVersionsSize(versions) > repoIndexCacheMaxBytes/4 {
		return
	}
	c.entries.Put(key, e, repoIndexTTL)
}

// fetchChartVersions downloads and parses the index of repoURL and returns chart's entries. The
// download is charged to helmDownloads until the parse ends, and the parse waits at the parse
// gate for room for its size. The parsed index is dropped on return.
func (c *repoIndexCache) fetchChartVersions(ctx context.Context, repoURL string, opts *common.HTTPOption, chart string) (repo.ChartVersions, error) {
	indexURL := fmt.Sprintf("%s/index.yaml", repoURL)
	indexBytes, release, err := common.HTTPGetWithBudget(ctx, indexURL, opts, chartHTTPGetLimits(), downloadsOf(ctx))
	if err != nil {
		return nil, errors.Wrapf(err, "failed to fetch repository index from %s", redactURL(indexURL))
	}
	defer release()
	w := parseWeight(len(indexBytes))
	if err := c.parses.Acquire(ctx, w); err != nil {
		return nil, errors.Wrapf(err, "waiting to parse the repository index from %s", redactURL(indexURL))
	}
	defer c.parses.Release(w)
	var index repo.IndexFile
	if err := yaml.Unmarshal(indexBytes, &index); err != nil {
		return nil, errors.Wrap(err, "failed to parse repository index")
	}
	versions := index.Entries[chart]
	// As IndexFile.SortEntries does, for this chart only: newest first, which Get relies on.
	sort.Sort(sort.Reverse(versions))
	return versions, nil
}
