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
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// chartRepo is an in-process Helm chart repository: an index.yaml and the
// archives it lists, under a path prefix, behind basic auth when set.
type chartRepo struct {
	mu       sync.Mutex
	server   *httptest.Server
	prefix   string
	user     string
	password string
	// charts maps "<name>-<version>" to the archive.
	charts map[string][]byte
	// digests maps "<name>-<version>" to the digest the index reports.
	digests map[string]string
	// absoluteURL makes the index list absolute chart URLs on this host.
	absoluteURL bool
}

func newChartRepo(t *testing.T) *chartRepo {
	t.Helper()
	r := &chartRepo{prefix: "/museum", charts: map[string][]byte{}, digests: map[string]string{}}
	r.server = httptest.NewServer(http.HandlerFunc(r.serve))
	t.Cleanup(r.server.Close)
	return r
}

func (r *chartRepo) url() string { return r.server.URL + r.prefix }

func (r *chartRepo) add(name, version, digest string, archive []byte) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.charts[name+"-"+version] = archive
	r.digests[name+"-"+version] = digest
}

func (r *chartRepo) serve(w http.ResponseWriter, req *http.Request) {
	if r.user != "" {
		if u, p, ok := req.BasicAuth(); !ok || u != r.user || p != r.password {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	switch {
	case req.URL.Path == r.prefix+"/index.yaml":
		_, _ = w.Write([]byte(r.index()))
	case strings.HasPrefix(req.URL.Path, r.prefix+"/charts/"):
		key := strings.TrimSuffix(strings.TrimPrefix(req.URL.Path, r.prefix+"/charts/"), ".tgz")
		archive, ok := r.charts[key]
		if !ok {
			http.NotFound(w, req)
			return
		}
		_, _ = w.Write(archive)
	default:
		http.NotFound(w, req)
	}
}

func (r *chartRepo) index() string {
	byName := map[string][]string{}
	for key := range r.charts {
		i := strings.Index(key, "-")
		byName[key[:i]] = append(byName[key[:i]], key[i+1:])
	}
	var b strings.Builder
	b.WriteString("apiVersion: v1\nentries:\n")
	names := make([]string, 0, len(byName))
	for n := range byName {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, name := range names {
		fmt.Fprintf(&b, "  %s:\n", name)
		for _, v := range byName[name] {
			u := "charts/" + name + "-" + v + ".tgz"
			if r.absoluteURL {
				u = r.url() + "/" + u
			}
			fmt.Fprintf(&b, "  - name: %s\n    version: %s\n    urls: [%s]\n", name, v, u)
			if d := r.digests[name+"-"+v]; d != "" {
				fmt.Fprintf(&b, "    digest: %s\n", d)
			}
		}
	}
	return b.String()
}

func chartRepoRegistry(url string) Registry {
	return Registry{Name: "museum", Helm: &HelmSource{URL: url}}.AddedTo(AddonRegistries)
}

func TestChartRepositoryVersions(t *testing.T) {
	repo := newChartRepo(t)
	repo.add("widget", "1.0.0", "", chartArchive(t, "widget", "1.0.0"))
	repo.add("widget", "1.2.0", "", chartArchive(t, "widget", "1.2.0"))
	repo.add("gadget", "3.0.0", "", chartArchive(t, "gadget", "3.0.0"))

	versions, err := ListChartRepositoryVersions(context.Background(), chartRepoRegistry(repo.url()), "widget")
	require.NoError(t, err)
	sort.Strings(versions)
	assert.Equal(t, []string{"1.0.0", "1.2.0"}, versions)

	_, err = ListChartRepositoryVersions(context.Background(), chartRepoRegistry(repo.url()), "nothing")
	assert.ErrorIs(t, err, ErrPackageNotExist)
}

func TestChartRepositoryRevisionIsTheIndexDigest(t *testing.T) {
	repo := newChartRepo(t)
	repo.add("widget", "1.0.0", "sha256:aaa", chartArchive(t, "widget", "1.0.0"))
	repo.add("widget", "2.0.0", "", chartArchive(t, "widget", "2.0.0"))
	reg := chartRepoRegistry(repo.url())

	rev, err := ChartRepositoryRevision(context.Background(), reg, "widget", "1.0.0")
	require.NoError(t, err)
	assert.Equal(t, "1.0.0@sha256:aaa", rev)

	_, err = ChartRepositoryRevision(context.Background(), reg, "widget", "2.0.0")
	assert.ErrorIs(t, err, ErrRevisionUnsupported, "an index entry without a digest names no revision")

	_, err = ChartRepositoryRevision(context.Background(), reg, "widget", "9.9.9")
	assert.ErrorIs(t, err, ErrPackageNotExist)
}

func TestPullChartRepositoryFiles(t *testing.T) {
	repo := newChartRepo(t)
	repo.user, repo.password = "robot", "s3cret"
	repo.add("widget", "1.0.0", "", chartArchive(t, "widget", "1.0.0"))
	reg := chartRepoRegistry(repo.url())
	reg.Helm.Username, reg.Helm.Password = "robot", "s3cret"

	files, err := PullChartRepositoryFiles(context.Background(), reg, "widget", "1.0.0")
	require.NoError(t, err)
	assert.Equal(t, "1.0.0", chartVersionOf(t, files))

	_, err = PullChartRepositoryFiles(context.Background(), reg, "widget", "2.0.0")
	assert.ErrorIs(t, err, ErrPackageNotExist)

	reg.Helm.Password = "wrong"
	_, err = PullChartRepositoryFiles(context.Background(), reg, "widget", "1.0.0")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "401")
}

func TestPullChartRepositoryFilesKeepsCredentialsOnItsOrigin(t *testing.T) {
	var sawAuth bool
	elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		_, _, sawAuth = req.BasicAuth()
		_, _ = w.Write(chartArchive(t, "widget", "1.0.0"))
	}))
	defer elsewhere.Close()
	index := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, "apiVersion: v1\nentries:\n  widget:\n  - name: widget\n    version: 1.0.0\n    urls: [%s/widget-1.0.0.tgz]\n", elsewhere.URL)
	}))
	defer index.Close()
	reg := chartRepoRegistry(index.URL)
	reg.Helm.Username, reg.Helm.Password = "robot", "s3cret"

	files, err := PullChartRepositoryFiles(context.Background(), reg, "widget", "1.0.0")
	require.NoError(t, err)
	assert.Equal(t, "1.0.0", chartVersionOf(t, files))
	assert.False(t, sawAuth, "a chart URL on another origin gets no credentials")
}

func TestChartRepositoryVersionExists(t *testing.T) {
	repo := newChartRepo(t)
	repo.add("widget", "1.0.0", "", chartArchive(t, "widget", "1.0.0"))
	reg := chartRepoRegistry(repo.url())

	ok, err := ChartRepositoryVersionExists(context.Background(), reg, "widget", "1.0.0")
	require.NoError(t, err)
	assert.True(t, ok)
	ok, err = ChartRepositoryVersionExists(context.Background(), reg, "widget", "1.1.0")
	require.NoError(t, err)
	assert.False(t, ok)
	ok, err = ChartRepositoryVersionExists(context.Background(), reg, "fresh", "1.0.0")
	require.NoError(t, err)
	assert.False(t, ok, "a chart the index has never listed is not published")

	_, err = ChartRepositoryVersionExists(context.Background(), chartRepoRegistry("http://127.0.0.1:1"), "widget", "1.0.0")
	require.Error(t, err)
	assert.False(t, errors.Is(err, ErrPackageNotExist))
}

// A credential written into a chart repository URL stays out of the errors that name it.
func TestChartRepositoryErrorsLeaveOutURLCredentials(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	reg := Registry{Name: "charts", Helm: &HelmSource{URL: strings.Replace(srv.URL, "http://", "http://tok3n@", 1)}}.AddedTo(AddonRegistries)
	_, err := ListChartRepositoryVersions(context.Background(), reg, "kit")
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "tok3n")
	_, err = PullChartRepositoryFiles(context.Background(), reg, "kit", "1.0.0")
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "tok3n")
}

// A repository stored with the cm:// scheme is read over HTTPS, as it is pushed to.
func TestChartRepositoryReadsAChartMuseumURLOverHTTPS(t *testing.T) {
	repo := &chartRepo{prefix: "/museum", charts: map[string][]byte{}, digests: map[string]string{}, user: "u", password: "p", absoluteURL: true}
	repo.server = httptest.NewTLSServer(http.HandlerFunc(repo.serve))
	defer repo.server.Close()
	repo.add("widget", "1.0.0", "", chartArchive(t, "widget", "1.0.0"))
	reg := Registry{Name: "museum", Helm: &HelmSource{
		URL:      strings.Replace(repo.url(), "https://", "cm://", 1),
		Username: "u", Password: "p", InsecureSkipTLS: true,
	}}.AddedTo(AddonRegistries)

	versions, err := ListChartRepositoryVersions(context.Background(), reg, "widget")
	require.NoError(t, err)
	assert.Equal(t, []string{"1.0.0"}, versions)
	files, err := PullChartRepositoryFiles(context.Background(), reg, "widget", "1.0.0")
	require.NoError(t, err)
	assert.NotEmpty(t, files)
}
