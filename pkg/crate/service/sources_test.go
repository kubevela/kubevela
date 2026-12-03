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

package service

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/oam-dev/kubevela/pkg/crate"
	"github.com/oam-dev/kubevela/pkg/registry/component"
)

// s3Files is crate s3 at version, keyed relative to the crate root.
func s3Files(version string) map[string]string {
	return map[string]string{
		"_crate.cue":                 "crate: \"s3\"\nversion: \"" + version + "\"\n",
		"v1/_version.cue":            "apiVersion: \"v1\"\n",
		"v1/definitions/bucket.yaml": "apiVersion: core.oam.dev/v1beta1\nkind: ComponentDefinition\nmetadata:\n  name: bucket\n",
	}
}

// defsModuleFiles is module s3-defs, keyed relative to the module root.
func defsModuleFiles() map[string]string {
	return map[string]string{
		"module.yaml":          "metadata:\n  name: s3-defs\n",
		"definitions/web.yaml": "apiVersion: core.oam.dev/v1beta1\nkind: ComponentDefinition\nmetadata:\n  name: web\n",
	}
}

// chartArchive packs files as chart name at version, the shape vela crate
// publish and chartmuseum both store.
func chartArchive(t *testing.T, name, version string, files map[string]string) []byte {
	t.Helper()
	all := map[string]string{"Chart.yaml": fmt.Sprintf("apiVersion: v2\nname: %s\nversion: %s\n", name, version)}
	for k, v := range files {
		all[k] = v
	}
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for p, content := range all {
		require.NoError(t, tw.WriteHeader(&tar.Header{Name: name + "/" + p, Mode: 0o644, Size: int64(len(content))}))
		_, err := tw.Write([]byte(content))
		require.NoError(t, err)
	}
	require.NoError(t, tw.Close())
	require.NoError(t, gz.Close())
	return buf.Bytes()
}

// chartMuseum serves an index.yaml and chart archives.
type chartMuseum struct {
	mu        sync.Mutex
	server    *httptest.Server
	charts    map[string][]byte // "<name>-<version>"
	digests   map[string]string
	downloads int
}

func newChartMuseum(t *testing.T, tls bool) *chartMuseum {
	t.Helper()
	m := &chartMuseum{charts: map[string][]byte{}, digests: map[string]string{}}
	handler := http.HandlerFunc(m.serve)
	if tls {
		m.server = httptest.NewTLSServer(handler)
	} else {
		m.server = httptest.NewServer(handler)
	}
	t.Cleanup(m.server.Close)
	return m
}

func (m *chartMuseum) add(name, version, digest string, archive []byte) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.charts[name+"-"+version] = archive
	m.digests[name+"-"+version] = digest
}

func (m *chartMuseum) serve(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if r.URL.Path == "/index.yaml" {
		var b strings.Builder
		b.WriteString("apiVersion: v1\nentries:\n")
		keys := make([]string, 0, len(m.charts))
		for k := range m.charts {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		last := ""
		for _, k := range keys {
			i := strings.LastIndex(k, "-")
			name, version := k[:i], k[i+1:]
			if name != last {
				fmt.Fprintf(&b, "  %s:\n", name)
				last = name
			}
			fmt.Fprintf(&b, "  - name: %s\n    version: %s\n    urls: [charts/%s.tgz]\n", name, version, k)
			if d := m.digests[k]; d != "" {
				fmt.Fprintf(&b, "    digest: %s\n", d)
			}
		}
		_, _ = w.Write([]byte(b.String()))
		return
	}
	archive, ok := m.charts[strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/charts/"), ".tgz")]
	if !ok {
		http.NotFound(w, r)
		return
	}
	m.downloads++
	_, _ = w.Write(archive)
}

func TestFetchCrateFromAChartRepository(t *testing.T) {
	t.Cleanup(ResetCrateCache)
	museum := newChartMuseum(t, false)
	museum.add("s3", "1.0.0", "sha256:d1", chartArchive(t, "s3", "1.0.0", s3Files("1.0.0")))
	museum.add("s3", "1.1.0", "", chartArchive(t, "s3", "1.1.0", s3Files("1.1.0")))
	museum.add("s3-defs", "2.0.0", "sha256:m2", chartArchive(t, "s3-defs", "2.0.0", defsModuleFiles()))
	reg := component.Registry{Name: "museum", Helm: &component.HelmSource{URL: museum.server.URL}}.AddedTo(component.AddonRegistries)
	s := NewService(fakeStore{regs: []component.Registry{reg}})
	ctx := context.Background()

	for i := 0; i < 2; i++ {
		parsed, err := s.FetchCrate(ctx, "museum", "s3", "1.0.0")
		require.NoError(t, err)
		assert.Equal(t, &crate.Source{Name: "s3", Version: "1.0.0", Registry: "museum", Revision: "1.0.0@sha256:d1"}, parsed.Origin)
		assert.Contains(t, parsed.Lines, "v1")
	}
	assert.Equal(t, 1, museum.downloads, "a version whose index digest is unchanged is read once")

	parsed, err := s.FetchCrate(ctx, "museum", "s3", "^1.0.0")
	require.NoError(t, err)
	assert.Equal(t, "1.1.0", parsed.Version)
	assert.Equal(t, "^1.0.0", parsed.Origin.Range)
	assert.Empty(t, parsed.Origin.Revision, "an index entry without a digest names no revision")

	parsed, err = s.FetchCrate(ctx, "museum", "s3", "")
	require.NoError(t, err)
	assert.Equal(t, "1.1.0", parsed.Version, "no version is the highest the index lists")

	m, err := s.FetchModule(ctx, "museum", "s3-defs", "2.0.0")
	require.NoError(t, err)
	assert.Equal(t, "2.0.0@sha256:m2", m.Revision)
	assert.Len(t, m.Definitions, 1)

	_, err = s.FetchCrate(ctx, "museum", "s3", "3.0.0")
	assert.ErrorIs(t, err, crate.ErrCrateNotFound)
}

func TestFetchCrateFromAnHTTPSChartRepositoryInTheCrateList(t *testing.T) {
	t.Cleanup(ResetCrateCache)
	museum := newChartMuseum(t, true)
	museum.add("s3", "1.0.0", "", chartArchive(t, "s3", "1.0.0", s3Files("1.0.0")))
	reg := component.Registry{Name: "museum", Helm: &component.HelmSource{URL: museum.server.URL, InsecureSkipTLS: true}}.AddedTo(component.CrateRegistries)
	s := NewService(fakeStore{regs: []component.Registry{reg}})

	parsed, err := s.FetchCrate(context.Background(), "museum", "s3", "1.0.0")
	require.NoError(t, err)
	assert.Equal(t, "1.0.0", parsed.Version)
}

// fakeRepo is a GitHub, Gitee or GitLab repository read through its API:
// tags naming commits, and each commit's files under the registry path.
type fakeRepo struct {
	tags    map[string]string
	commits map[string]map[string]string
	// refs records the ref each reader was built at.
	refs []string
}

func (f *fakeRepo) reader(_ *component.Registry, ref, packageFile string) (component.AsyncReader, error) {
	f.refs = append(f.refs, ref)
	if packageFile != "" {
		return nil, fmt.Errorf("a git repository is not listed by file")
	}
	return &fakeRepoReader{repo: f, files: f.commits[ref]}, nil
}

type fakeRepoReader struct {
	repo  *fakeRepo
	files map[string]string
}

func (r *fakeRepoReader) ListTags(context.Context) (map[string]string, error) {
	return r.repo.tags, nil
}

func (r *fakeRepoReader) ListPackage(name string) (component.SourceMeta, error) {
	var items []component.Item
	for p := range r.files {
		if strings.HasPrefix(p, name+"/") {
			items = append(items, component.NewOSSItem(component.FileType, p, path.Base(p)))
		}
	}
	if len(items) == 0 {
		return component.SourceMeta{}, fmt.Errorf("%q: %w", name, component.ErrPackageNotExist)
	}
	return component.SourceMeta{Name: name, Items: items}, nil
}

func (r *fakeRepoReader) ListAddonMeta() (map[string]component.SourceMeta, error) {
	return nil, fmt.Errorf("the whole registry must not be listed")
}

func (r *fakeRepoReader) ReadFile(p string) (string, error) {
	content, ok := r.files[p]
	if !ok {
		return "", fmt.Errorf("%s: %w", p, component.ErrPackageNotExist)
	}
	return content, nil
}

func (r *fakeRepoReader) RelativePath(item component.Item) string { return item.GetPath() }

func underRoot(root string, files map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range files {
		out[root+"/"+k] = v
	}
	return out
}

func TestFetchCrateFromAGitRepositoryReadThroughItsAPI(t *testing.T) {
	for kind, reg := range map[string]component.Registry{
		"github": component.Registry{Name: "repo", Git: &component.GitAddonSource{URL: "https://github.com/o/r/tree/master/crates"}}.AddedTo(component.AddonRegistries),
		"gitee":  {Name: "repo", Gitee: &component.GiteeAddonSource{URL: "https://gitee.com/o/r", Path: "crates"}},
		"gitlab": {Name: "repo", Gitlab: &component.GitlabAddonSource{URL: "https://gitlab.com", Repo: "o/r", Path: "crates"}},
	} {
		t.Run(kind, func(t *testing.T) {
			t.Cleanup(ResetCrateCache)
			repo := &fakeRepo{
				tags: map[string]string{"s3-1.0.0": "c1", "s3-1.1.0": "c2", "s3-defs-2.0.0": "c3", "other-9.0.0": "c4"},
				commits: map[string]map[string]string{
					"c1": underRoot("s3", s3Files("1.0.0")),
					"c2": underRoot("s3", s3Files("1.1.0")),
					"c3": underRoot("s3-defs", defsModuleFiles()),
				},
			}
			s := NewService(fakeStore{regs: []component.Registry{reg}})
			s.reader = repo.reader
			ctx := context.Background()

			parsed, err := s.FetchCrate(ctx, "repo", "s3", "1.0.0")
			require.NoError(t, err)
			assert.Equal(t, &crate.Source{Name: "s3", Version: "1.0.0", Registry: "repo", Revision: "c1"}, parsed.Origin)
			assert.Contains(t, repo.refs, "c1", "the package is read at the commit its tag names")

			parsed, err = s.FetchCrate(ctx, "repo", "s3", "^1.0.0")
			require.NoError(t, err)
			assert.Equal(t, "1.1.0", parsed.Version)

			parsed, err = s.FetchCrate(ctx, "repo", "s3", "")
			require.NoError(t, err)
			assert.Equal(t, "1.1.0", parsed.Version)

			m, err := s.FetchModule(ctx, "repo", "s3-defs", "2.0.0")
			require.NoError(t, err)
			assert.Equal(t, "c3", m.Revision)

			_, err = s.FetchCrate(ctx, "repo", "s3", "5.0.0")
			assert.ErrorIs(t, err, crate.ErrCrateNotFound)
			assert.Contains(t, err.Error(), "s3-5.0.0")
		})
	}
}

// fakeBucket is an OSS bucket: one copy of each package, found by file.
type fakeBucket struct{ files map[string]string }

func (b *fakeBucket) reader(_ *component.Registry, ref, packageFile string) (component.AsyncReader, error) {
	if ref != "" {
		return nil, fmt.Errorf("an OSS bucket has no refs")
	}
	return &bucketReader{files: b.files, marker: packageFile}, nil
}

type bucketReader struct {
	files  map[string]string
	marker string
}

func (r *bucketReader) ListAddonMeta() (map[string]component.SourceMeta, error) {
	out := map[string]component.SourceMeta{}
	for p := range r.files {
		dir, rest, _ := strings.Cut(p, "/")
		if rest == r.marker {
			out[dir] = component.SourceMeta{Name: dir}
		}
	}
	for p := range r.files {
		dir, _, _ := strings.Cut(p, "/")
		if meta, ok := out[dir]; ok {
			meta.Items = append(meta.Items, component.NewOSSItem(component.FileType, p, path.Base(p)))
			out[dir] = meta
		}
	}
	return out, nil
}

func (r *bucketReader) ReadFile(p string) (string, error) { return r.files[p], nil }

func (r *bucketReader) RelativePath(item component.Item) string { return item.GetPath() }

func TestFetchCrateFromAnOSSBucket(t *testing.T) {
	t.Cleanup(ResetCrateCache)
	bucket := &fakeBucket{files: underRoot("s3", s3Files("1.2.0"))}
	for k, v := range underRoot("s3-defs", defsModuleFiles()) {
		bucket.files[k] = v
	}
	reg := component.Registry{Name: "bucket", OSS: &component.OSSAddonSource{Endpoint: "oss.example.com", Bucket: "b"}}
	s := NewService(fakeStore{regs: []component.Registry{reg}})
	s.reader = bucket.reader
	ctx := context.Background()

	parsed, err := s.FetchCrate(ctx, "bucket", "s3", "")
	require.NoError(t, err)
	assert.Equal(t, "1.2.0", parsed.Version, "a bucket holds one copy, at the version it declares")
	assert.Empty(t, parsed.Origin.Revision)

	parsed, err = s.FetchCrate(ctx, "bucket", "s3", "^1.0.0")
	require.NoError(t, err)
	assert.Equal(t, "1.2.0", parsed.Version)

	_, err = s.FetchCrate(ctx, "bucket", "s3", "1.0.0")
	require.Error(t, err)
	assert.ErrorIs(t, err, crate.ErrCrateNotFound)
	assert.Contains(t, err.Error(), "holds s3 at 1.2.0 only")

	_, err = s.FetchModule(ctx, "bucket", "s3-defs", "2.0.0")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "an OSS bucket holds one unversioned copy of a module")
}
