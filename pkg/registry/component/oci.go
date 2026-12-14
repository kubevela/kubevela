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

package component

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/pkg/errors"
	"golang.org/x/sync/singleflight"
	"helm.sh/helm/v3/pkg/chart/loader"
	"helm.sh/helm/v3/pkg/registry"
	"oras.land/oras-go/v2/registry/remote/errcode"
)

// ociScheme is the canonical OCI URL scheme prefix. IsOCIURL classifies the
// scheme case-insensitively, so the stripping in OCIRegistryLocation has to
// match, or a registry stored as "OCI://..." would classify as OCI but build a
// malformed host such as "OCI:".
const ociScheme = "oci://"

// AwaitOCICall runs a blocking helm registry operation and returns as soon as
// ctx is done, so a cancelled caller is released even though the helm registry
// client itself takes no context. The operation keeps running in the
// background; its HTTP client timeout is what eventually reclaims it.
func AwaitOCICall[T any](ctx context.Context, op func() (T, error)) (T, error) {
	if err := ctx.Err(); err != nil {
		// A caller that arrives already cancelled must not start a fresh
		// goroutine that can run for up to ociCallTimeout: under frequent
		// reconcile cancellation that accumulates orphaned goroutines and
		// connections for no benefit, since the result would be discarded
		// immediately below anyway.
		var zero T
		return zero, err
	}
	type outcome struct {
		value T
		err   error
	}
	done := make(chan outcome, 1)
	go func() {
		value, err := op()
		done <- outcome{value: value, err: err}
	}()
	select {
	case <-ctx.Done():
		var zero T
		return zero, ctx.Err()
	case res := <-done:
		return res.value, res.err
	}
}

// ociCallTimeout bounds a single registry call.
const ociCallTimeout = 5 * time.Minute

// OCIRegistryLocation returns the registry host and repository prefix. Any of
// the schemes a registry URL is written with is stripped first: without that,
// an "http://" URL splits at the scheme's own slash and yields the host
// "http:".
func OCIRegistryLocation(rawURL string) (host, prefix string) {
	base := rawURL
	for _, scheme := range []string{ociScheme, "https://", "http://"} {
		if len(base) >= len(scheme) && strings.EqualFold(base[:len(scheme)], scheme) {
			base = base[len(scheme):]
			break
		}
	}
	base = strings.Trim(base, "/")
	host = base
	if i := strings.Index(base, "/"); i >= 0 {
		host = base[:i]
		prefix = strings.Trim(base[i+1:], "/")
	}
	return host, prefix
}

// OCIRepoRef builds the OCI repository reference (no tag) and host from a
// registry URL and addon name. The URL may carry an "oci://" scheme and/or a
// trailing slash. The host is the registry authority (everything before the
// first path separator), used for login.
func OCIRepoRef(url, name string) (repoRef, host string) {
	host, prefix := OCIRegistryLocation(url)
	repoRef = host
	if prefix != "" {
		repoRef += "/" + prefix
	}
	repoRef += "/" + strings.TrimPrefix(name, "/")
	return repoRef, host
}

// ociClientCache reuses a logged-in registry client across calls.
//
// Every OCI operation funnels through newOCIClientWithPlainHTTP, so without
// this a single listing costs one TLS handshake and one login per addon: the
// catalog is enumerated, then each entry is resolved and its versions listed.
// Against a real registry that fails once the catalog holds more than a couple
// of addons, with connection resets and TLS handshake timeouts, and it gets
// worse as more addons are published.
//
// The key includes the credentials, so a rotated password (an ECR login token
// lasts 12 hours) yields a new client rather than reusing a stale one.
var ociClientCache = struct {
	sync.Mutex
	clients map[string]ociClientEntry
}{clients: map[string]ociClientEntry{}}

// ociClientEntry is a cached client together with the credentials file it
// authenticates from. The file has to outlive the client, so eviction removes
// the two together.
type ociClientEntry struct {
	client   *registry.Client
	credFile string
}

// ociClientCacheLimit bounds the cache. Entries are keyed by credentials, so the
// live set is small; the cap only stops unbounded growth as tokens rotate.
const ociClientCacheLimit = 16

// ociClientCreation coordinates concurrent creation of the same cache entry so
// two goroutines resolving the same registry at once do not both dial and log
// in. Keying it by cache key, rather than using ociClientCache's own lock for
// this, keeps unrelated keys from blocking on each other's network I/O.
var ociClientCreation singleflight.Group

func ociClientCacheKey(host, username, password string, plainHTTP bool) string {
	sum := sha256.Sum256([]byte(username + "\x00" + password))
	return fmt.Sprintf("%s|%t|%x", host, plainHTTP, sum[:8])
}

// ResetOCIClientCache empties the logged-in client cache. It exists for tests in
// packages that drive the OCI transport from outside this one: the cache is
// process-wide, so a test that builds clients would otherwise leak them into
// whichever test ran next.
func ResetOCIClientCache() {
	ociClientCache.Lock()
	evicted := ociClientCache.clients
	ociClientCache.clients = map[string]ociClientEntry{}
	ociClientCache.Unlock()

	// Outside the lock: removing files is filesystem work, and nothing else
	// can reach these entries once they are off the map.
	for _, entry := range evicted {
		removeOCICredentialsFile(entry.credFile)
	}
}

func cachedOCIClient(key string) (*registry.Client, bool) {
	ociClientCache.Lock()
	defer ociClientCache.Unlock()
	entry, ok := ociClientCache.clients[key]
	return entry.client, ok
}

func storeOCIClient(key string, client *registry.Client, credFile string) {
	var evicted string
	ociClientCache.Lock()
	if len(ociClientCache.clients) >= ociClientCacheLimit {
		// Cheap eviction: the entries are interchangeable, and a dropped one is
		// only rebuilt on next use.
		for k, entry := range ociClientCache.clients {
			evicted = entry.credFile
			delete(ociClientCache.clients, k)
			break
		}
	}
	ociClientCache.clients[key] = ociClientEntry{client: client, credFile: credFile}
	ociClientCache.Unlock()

	removeOCICredentialsFile(evicted)
}

func NewOCIClientWithPlainHTTP(host, username, password string, plainHTTP bool) (*registry.Client, error) {
	key := ociClientCacheKey(host, username, password, plainHTTP)

	if client, ok := cachedOCIClient(key); ok {
		return client, nil
	}

	// The dial and login below run outside ociClientCache's lock: only the map
	// reads and writes hold it, so a slow or unreachable registry blocks
	// nothing but callers asking for this same key.
	result, err, _ := ociClientCreation.Do(key, func() (interface{}, error) {
		if client, ok := cachedOCIClient(key); ok {
			return client, nil
		}

		// The client's own HTTP timeout is what actually terminates a request
		// abandoned by AwaitOCICall; without it a hung registry would keep the
		// orphaned goroutine, its connection, and its buffered result alive for
		// as long as the process runs.
		opts := []registry.ClientOption{registry.ClientOptHTTPClient(&http.Client{Timeout: ociCallTimeout})}
		if plainHTTP {
			opts = append(opts, registry.ClientOptPlainHTTP())
		}

		// A credential of our own goes into a credentials file of our own, so
		// the client neither reads the machine's registry logins nor writes
		// this one back to them. See oci_credentials.go. Without a credential
		// the client keeps its default file, which is what lets a caller that
		// supplied none fall back to the ambient docker credential chain, as
		// `vela crate publish --username ""` documents.
		var credFile string
		if username != "" || password != "" {
			path, err := writeOCICredentialsFile(key, host, username, password)
			if err != nil {
				return nil, errors.Wrapf(err, "failed to prepare credentials for OCI registry %s", host)
			}
			credFile = path
			opts = append(opts, registry.ClientOptCredentialsFile(credFile))
		}

		client, err := registry.NewClient(opts...)
		if err != nil {
			removeOCICredentialsFile(credFile)
			return nil, errors.Wrap(err, "failed to create OCI registry client")
		}

		storeOCIClient(key, client, credFile)
		return client, nil
	})
	if err != nil {
		return nil, err
	}
	return result.(*registry.Client), nil
}

// PullOCIChart is the production puller: it logs in (when credentials are set)
// and pulls the chart layer from the OCI registry via the Helm registry client.
func PullOCIChart(ctx context.Context, ref, host, username, password string) ([]byte, error) {
	// A registry that has already said the caller is asking too often is not
	// asked again until it said to: spending the request is what keeps a
	// throttled registry throttled.
	if err := sourceRateLimit.blocked(host); err != nil {
		return nil, err
	}
	data, err := AwaitOCICall(ctx, func() ([]byte, error) {
		return PullOCIChartWithTransport(ref, host, username, password, false)
	})
	if err != nil {
		return nil, holdOCIThrottle(host, err)
	}
	return data, nil
}

func PullOCIChartWithPlainHTTP(ctx context.Context, ref, host, username, password string) ([]byte, error) {
	if err := sourceRateLimit.blocked(host); err != nil {
		return nil, err
	}
	data, err := AwaitOCICall(ctx, func() ([]byte, error) {
		return PullOCIChartWithTransport(ref, host, username, password, true)
	})
	if err != nil {
		return nil, holdOCIThrottle(host, err)
	}
	return data, nil
}

func PullOCIChartWithTransport(ref, host, username, password string, plainHTTP bool) ([]byte, error) {
	client, err := NewOCIClientWithPlainHTTP(host, username, password, plainHTTP)
	if err != nil {
		return nil, err
	}
	result, err := client.Pull(ref, registry.PullOptWithChart(true))
	if err != nil {
		return nil, errors.Wrapf(err, "failed to pull addon chart %s", ref)
	}
	if result == nil || result.Chart == nil || len(result.Chart.Data) == 0 {
		return nil, errors.Errorf("addon chart %s has no chart layer", ref)
	}
	return result.Chart.Data, nil
}

// ListOCITags lists the repository's semver tags (highest first) via the Helm
// registry client, which filters non-semver tags and sorts descending.
func ListOCITags(ctx context.Context, repoRef, host, username, password string) ([]string, error) {
	if err := sourceRateLimit.blocked(host); err != nil {
		return nil, err
	}
	tags, err := AwaitOCICall(ctx, func() ([]string, error) {
		return ListOCITagsWithTransport(repoRef, host, username, password, false)
	})
	if err != nil {
		return nil, holdOCIThrottle(host, err)
	}
	return tags, nil
}

func ListOCITagsWithPlainHTTP(ctx context.Context, repoRef, host, username, password string) ([]string, error) {
	if err := sourceRateLimit.blocked(host); err != nil {
		return nil, err
	}
	tags, err := AwaitOCICall(ctx, func() ([]string, error) {
		return ListOCITagsWithTransport(repoRef, host, username, password, true)
	})
	if err != nil {
		return nil, holdOCIThrottle(host, err)
	}
	return tags, nil
}

func ListOCITagsWithTransport(repoRef, host, username, password string, plainHTTP bool) ([]string, error) {
	client, err := NewOCIClientWithPlainHTTP(host, username, password, plainHTTP)
	if err != nil {
		return nil, err
	}
	return client.Tags(repoRef)
}

// ociErrCodeNameUnknown is how the OCI distribution spec reports a repository
// that does not exist. oras-go renders the code by lowercasing it and turning
// underscores into spaces (NAME_UNKNOWN -> "name unknown").
const ociErrCodeNameUnknown = "name unknown"

// IsOCIRepositoryAbsentError reports whether err is a registry answer confirming
// "this repository does not exist", as opposed to "this repository could not be
// read". Only the first lets the caller publish a catalog, because there is
// nothing to preserve; misreading the second rebuilds the catalog from an empty
// list and drops every addon already published.
//
// The test is the NAME_UNKNOWN error code, not the 404 status. A bare 404 is
// ambiguous -- a proxy, a gateway, or a registry that does not serve the
// tag-list route answers the same way for a repository that does exist -- so it
// stays on the conservative branch.
//
// The registry's own answer is read first, when the error still carries it.
// The message is the fallback for an error that reached here flattened into
// text. A miss is safe in the same direction -- callers refuse to rewrite the
// catalog.
func IsOCIRepositoryAbsentError(err error) bool {
	if err == nil {
		return false
	}
	if resp, ok := OCIErrorResponse(err); ok {
		for _, e := range resp.Errors {
			if e.Code == errcode.ErrorCodeNameUnknown {
				return true
			}
		}
	}
	return strings.Contains(err.Error(), ociErrCodeNameUnknown)
}

// OCIErrorResponse returns the registry's HTTP answer when err carries one.
// oras-go v2, which the Helm registry client is built on, reports a refused
// request as an *errcode.ErrorResponse with the status code and the
// distribution spec's error codes. An error that was turned into text on the
// way up no longer has it. IsOCIThrottledError deliberately does not fall back
// to the message: it carries the reference the caller asked for.
func OCIErrorResponse(err error) (*errcode.ErrorResponse, bool) {
	var resp *errcode.ErrorResponse
	if errors.As(err, &resp) && resp != nil {
		return resp, true
	}
	return nil, false
}

// IsDockerHubHost reports whether host is a known Docker Hub registry alias.
// Mirrors the alias list in pkg/cue/cuex/providers/helm/auth.go's
// normalizeDockerHubAliases; kept here rather than imported because that
// package is a different, heavier dependency (CUE #Helm chart-fetch auth)
// that the registry code does not otherwise need.
//
// It lives with the generic OCI primitives rather than in pkg/addon because
// which hosts are Docker Hub is a property of the registry, not of addons:
// the crate publish and fetch paths reach the same registries.
func IsDockerHubHost(host string) bool {
	h := strings.ToLower(host)
	if i := strings.IndexByte(h, ':'); i >= 0 {
		h = h[:i]
	}
	switch h {
	case "docker.io", "index.docker.io", "registry-1.docker.io":
		return true
	}
	return false
}

// IsGHCRHost reports whether host is GitHub Container Registry. GHCR's
// /v2/_catalog lists every repository on the host and never finishes paging,
// so callers treat it like Docker Hub and skip catalog enumeration.
func IsGHCRHost(host string) bool {
	h := strings.ToLower(host)
	if i := strings.IndexByte(h, ':'); i >= 0 {
		h = h[:i]
	}
	return h == "ghcr.io"
}

// resolveOCITag returns the tag to pull. A pinned version is used as-is; an
// empty version resolves to the highest semver tag published in the repository.
func resolveOCITag(ctx context.Context, repoRef, host, username, password, version string) (string, error) {
	return resolveOCITagWithTransport(ctx, repoRef, host, username, password, version, false)
}

func resolveOCITagWithTransport(ctx context.Context, repoRef, host, username, password, version string, plainHTTP bool) (string, error) {
	if version != "" {
		return version, nil
	}
	var (
		tags []string
		err  error
	)
	if plainHTTP {
		tags, err = ListOCITagsWithPlainHTTP(ctx, repoRef, host, username, password)
	} else {
		tags, err = ListOCITags(ctx, repoRef, host, username, password)
	}
	if err != nil {
		return "", errors.Wrapf(err, "failed to list tags for OCI repository %s", repoRef)
	}
	if len(tags) == 0 {
		return "", errors.Errorf("no semver tags found for OCI repository %s; push a versioned tag or pin an explicit version", repoRef)
	}
	// helm's Tags returns semver-filtered, highest-first.
	return tags[0], nil
}

// PullOCIChartFiles pulls the Helm-chart artifact for name[:version] (an empty
// version resolves the highest semver tag) and returns its files, paths
// prefixed by the chart name.
func PullOCIChartFiles(ctx context.Context, reg Registry, name, version string) ([]*loader.BufferedFile, error) {
	oci := reg.OCIChartSource()
	if oci == nil {
		return nil, errors.Errorf("registry %q is not an OCI registry", reg.Name)
	}
	repoRef, host := OCIRepoRef(oci.URL, name)
	plainHTTP := ociURLIsPlainHTTP(oci.URL)

	// A pinned registry already knows which tag, and which manifest behind it,
	// the caller checked. Pulling that digest skips the tag resolution and,
	// more importantly, cannot fetch a different artifact than the one whose
	// revision was compared -- a tag can be re-pushed between the two.
	if tag, digest, ok := pinnedOCIRevision(reg.readRevision, version); ok {
		ref := repoRef + "@" + digest
		var archive []byte
		var err error
		if plainHTTP {
			archive, err = PullOCIChartWithPlainHTTP(ctx, ref, host, oci.Username, oci.Token)
		} else {
			archive, err = PullOCIChart(ctx, ref, host, oci.Username, oci.Token)
		}
		if err != nil {
			return nil, err
		}
		files, err := loader.LoadArchiveFiles(bytes.NewReader(archive))
		if err != nil {
			return nil, errors.Wrapf(err, "failed to load chart archive %s (tag %s)", ref, tag)
		}
		return files, nil
	}

	tag, err := resolveOCITagWithTransport(ctx, repoRef, host, oci.Username, oci.Token, version, plainHTTP)
	if err != nil {
		return nil, err
	}
	ref := fmt.Sprintf("%s:%s", repoRef, tag)
	var archive []byte
	if plainHTTP {
		archive, err = PullOCIChartWithPlainHTTP(ctx, ref, host, oci.Username, oci.Token)
	} else {
		archive, err = PullOCIChart(ctx, ref, host, oci.Username, oci.Token)
	}
	if err != nil {
		return nil, err
	}
	files, err := loader.LoadArchiveFiles(bytes.NewReader(archive))
	if err != nil {
		return nil, errors.Wrapf(err, "failed to load chart archive %s", ref)
	}
	return files, nil
}

// pinnedOCIRevision splits a pinned revision into the tag and digest
// ociPackageRevision built it from, and reports whether it can be used.
//
// It is refused when the caller asked for a different version than the pin
// names, because then the pin describes another artifact entirely.
func pinnedOCIRevision(revision, version string) (tag, digest string, ok bool) {
	if revision == "" {
		return "", "", false
	}
	tag, digest, found := strings.Cut(revision, "@")
	if !found || tag == "" || !strings.HasPrefix(digest, "sha256:") {
		return "", "", false
	}
	if version != "" && version != tag {
		return "", "", false
	}
	return tag, digest, true
}
