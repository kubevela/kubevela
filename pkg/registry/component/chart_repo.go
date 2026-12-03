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
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"helm.sh/helm/v3/pkg/chart/loader"
	helmrepo "helm.sh/helm/v3/pkg/repo"
	"sigs.k8s.io/yaml"
)

const (
	chartRepoTimeout = time.Minute
	// maxChartRepoBytes caps one index or chart download, 50 MiB.
	maxChartRepoBytes = 50 << 20
)

// ListChartRepositoryVersions lists the versions package name has in a Helm
// chart repository's index.
func ListChartRepositoryVersions(ctx context.Context, reg Registry, name string) (_ []string, err error) {
	defer func() { err = redactURLs(err) }()
	entries, err := chartRepoEntries(ctx, reg, name)
	if err != nil {
		return nil, err
	}
	versions := make([]string, 0, len(entries))
	for _, e := range entries {
		versions = append(versions, e.Version)
	}
	return versions, nil
}

// ChartRepositoryRevision is the version and the digest the index lists for
// it, or ErrRevisionUnsupported when the index lists no digest.
func ChartRepositoryRevision(ctx context.Context, reg Registry, name, version string) (_ string, err error) {
	defer func() { err = redactURLs(err) }()
	entry, err := chartRepoEntry(ctx, reg, name, version)
	if err != nil {
		return "", err
	}
	if entry.Digest == "" {
		return "", ErrRevisionUnsupported
	}
	return version + "@" + entry.Digest, nil
}

// ChartRepositoryVersionExists reports whether the index lists name at version.
func ChartRepositoryVersionExists(ctx context.Context, reg Registry, name, version string) (_ bool, err error) {
	defer func() { err = redactURLs(err) }()
	_, err = chartRepoEntry(ctx, reg, name, version)
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, ErrPackageNotExist):
		return false, nil
	}
	return false, err
}

// PullChartRepositoryFiles downloads name at version from a Helm chart
// repository and returns the chart's files, relative to the chart root. The
// repository's credentials go only to chart URLs on its own origin.
func PullChartRepositoryFiles(ctx context.Context, reg Registry, name, version string) (_ []*loader.BufferedFile, err error) {
	defer func() { err = redactURLs(err) }()
	src := reg.ChartRepositorySource()
	if src == nil {
		return nil, fmt.Errorf("registry %q is not a Helm chart repository", reg.Name)
	}
	entry, err := chartRepoEntry(ctx, reg, name, version)
	if err != nil {
		return nil, err
	}
	repoURL := ChartRepositoryURL(src.URL)
	var lastErr error
	for _, raw := range entry.URLs {
		chartURL, err := resolveChartURL(repoURL, raw)
		if err != nil {
			lastErr = err
			continue
		}
		body, err := chartRepoGet(ctx, src, chartURL, sameOrigin(chartURL, repoURL))
		if err != nil {
			lastErr = err
			continue
		}
		files, err := loader.LoadArchiveFiles(bytes.NewReader(body))
		if err != nil {
			lastErr = fmt.Errorf("load %s: %w", chartURL, err)
			continue
		}
		return files, nil
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("the index lists no URL for %s %s", name, version)
	}
	return nil, lastErr
}

func chartRepoEntry(ctx context.Context, reg Registry, name, version string) (*helmrepo.ChartVersion, error) {
	entries, err := chartRepoEntries(ctx, reg, name)
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if e.Version == version {
			return e, nil
		}
	}
	return nil, fmt.Errorf("%s %s is not in the index of %s: %w", name, version, reg.Helm.URL, ErrPackageNotExist)
}

func chartRepoEntries(ctx context.Context, reg Registry, name string) (helmrepo.ChartVersions, error) {
	src := reg.ChartRepositorySource()
	if src == nil {
		return nil, fmt.Errorf("registry %q is not a Helm chart repository", reg.Name)
	}
	indexURL := strings.TrimSuffix(ChartRepositoryURL(src.URL), "/") + "/index.yaml"
	body, err := chartRepoGet(ctx, src, indexURL, true)
	if err != nil {
		return nil, err
	}
	index := &helmrepo.IndexFile{}
	if err := yaml.Unmarshal(body, index); err != nil {
		return nil, fmt.Errorf("parse %s: %w", indexURL, err)
	}
	entries := index.Entries[name]
	if len(entries) == 0 {
		return nil, fmt.Errorf("%s is not in the index of %s: %w", name, src.URL, ErrPackageNotExist)
	}
	return entries, nil
}

// ChartRepositoryURL is the URL a Helm chart repository is reached at: one
// stored with ChartMuseum's cm:// scheme is served over HTTPS.
func ChartRepositoryURL(rawURL string) string {
	if len(rawURL) >= len("cm://") && strings.EqualFold(rawURL[:len("cm://")], "cm://") {
		return "https://" + rawURL[len("cm://"):]
	}
	return rawURL
}

func resolveChartURL(repoURL, chartURL string) (string, error) {
	u, err := url.Parse(chartURL)
	if err != nil {
		return "", fmt.Errorf("chart URL %q: %w", chartURL, err)
	}
	if u.IsAbs() {
		return chartURL, nil
	}
	base, err := url.Parse(strings.TrimSuffix(repoURL, "/") + "/")
	if err != nil {
		return "", fmt.Errorf("repository URL %q: %w", repoURL, err)
	}
	return base.ResolveReference(u).String(), nil
}

// sameOrigin compares scheme, host and port, with the scheme's default port
// filled in.
func sameOrigin(a, b string) bool {
	ua, errA := url.Parse(a)
	ub, errB := url.Parse(b)
	if errA != nil || errB != nil {
		return false
	}
	return strings.EqualFold(ua.Scheme, ub.Scheme) && strings.EqualFold(ua.Hostname(), ub.Hostname()) && portOf(ua) == portOf(ub)
}

func portOf(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	if strings.EqualFold(u.Scheme, "https") {
		return "443"
	}
	return "80"
}

func chartRepoGet(ctx context.Context, src *HelmSource, target string, withCredentials bool) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, chartRepoTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, err
	}
	if user, password := src.Credential(); withCredentials && (user != "" || password != "") {
		req.SetBasicAuth(user, password)
	}
	client := &http.Client{}
	if src.InsecureSkipTLS {
		// #nosec G402 -- the registry opted out of TLS verification
		client.Transport = &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("get %s: %w", target, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxChartRepoBytes+1))
	if err != nil {
		return nil, fmt.Errorf("get %s: %w", target, err)
	}
	if len(body) > maxChartRepoBytes {
		return nil, fmt.Errorf("get %s: larger than %d MiB", target, maxChartRepoBytes>>20)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("get %s: %s", target, resp.Status)
	}
	return body, nil
}
