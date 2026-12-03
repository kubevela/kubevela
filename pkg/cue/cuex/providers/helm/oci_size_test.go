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
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"helm.sh/helm/v3/pkg/registry"
)

// fakeOCIRegistry serves one repository, charts/c, from in-memory manifests and blobs, as an OCI
// distribution registry does. A blob may be declared with a size other than its content's, and
// served for ever; blobBytes counts what the registry sent for blobs.
type fakeOCIRegistry struct {
	manifests map[string][]byte // by tag and by digest
	mediaType map[string]string
	blobs     map[string]func(w io.Writer)
	blobBytes atomic.Int64
}

type ociDesc struct {
	MediaType string `json:"mediaType"`
	Digest    string `json:"digest"`
	Size      int64  `json:"size"`
}

func digestOf(b []byte) string { return fmt.Sprintf("sha256:%x", sha256.Sum256(b)) }

func newFakeOCIRegistry() *fakeOCIRegistry {
	return &fakeOCIRegistry{manifests: map[string][]byte{}, mediaType: map[string]string{}, blobs: map[string]func(io.Writer){}}
}

// addBlob stores content and returns its descriptor.
func (r *fakeOCIRegistry) addBlob(mediaType string, content []byte) ociDesc {
	d := digestOf(content)
	r.blobs[d] = func(w io.Writer) { _, _ = w.Write(content) }
	return ociDesc{MediaType: mediaType, Digest: d, Size: int64(len(content))}
}

// addManifest stores a chart manifest under tag (and its digest) and returns its descriptor.
func (r *fakeOCIRegistry) addManifest(tag string, config ociDesc, layers ...ociDesc) ociDesc {
	m, _ := json.Marshal(map[string]any{
		"schemaVersion": 2,
		"mediaType":     "application/vnd.oci.image.manifest.v1+json",
		"config":        config,
		"layers":        layers,
	})
	return r.putManifest(tag, "application/vnd.oci.image.manifest.v1+json", m)
}

func (r *fakeOCIRegistry) putManifest(tag, mediaType string, m []byte) ociDesc {
	d := digestOf(m)
	for _, k := range []string{tag, d} {
		r.manifests[k] = m
		r.mediaType[k] = mediaType
	}
	return ociDesc{MediaType: mediaType, Digest: d, Size: int64(len(m))}
}

func (r *fakeOCIRegistry) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	const prefix = "/v2/charts/c/"
	switch {
	case req.URL.Path == "/v2/" || req.URL.Path == "/v2":
		w.WriteHeader(http.StatusOK)
	case strings.HasPrefix(req.URL.Path, prefix+"manifests/"):
		ref := strings.TrimPrefix(req.URL.Path, prefix+"manifests/")
		m, ok := r.manifests[ref]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", r.mediaType[ref])
		w.Header().Set("Docker-Content-Digest", digestOf(m))
		w.Header().Set("Content-Length", strconv.Itoa(len(m)))
		if req.Method != http.MethodHead {
			_, _ = w.Write(m)
		}
	case strings.HasPrefix(req.URL.Path, prefix+"blobs/"):
		write, ok := r.blobs[strings.TrimPrefix(req.URL.Path, prefix+"blobs/")]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		write(countingWriter{w: w, n: &r.blobBytes})
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

type countingWriter struct {
	w io.Writer
	n *atomic.Int64
}

func (c countingWriter) Write(p []byte) (int, error) {
	k, err := c.w.Write(p)
	c.n.Add(int64(k))
	return k, err
}

var chartConfig = []byte(`{"apiVersion":"v2","name":"c","version":"1.0.0"}`)

// pullWithCap pulls charts/c:1.0.0 from reg through the client fetchOCIChart builds for a
// chart cap of maxBytes.
func pullWithCap(t *testing.T, reg *fakeOCIRegistry, maxBytes int64) (*registry.PullResult, error) {
	t.Helper()
	res, _, err := pullWithBudget(t, reg, maxBytes)
	return res, err
}

// deliveredCounter counts the body bytes the pull budget handed to the registry client.
type deliveredCounter struct {
	base http.RoundTripper
	n    atomic.Int64
}

func (d *deliveredCounter) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := d.base.RoundTrip(req)
	if err == nil {
		resp.Body = &deliveredBody{ReadCloser: resp.Body, n: &d.n}
	}
	return resp, err
}

type deliveredBody struct {
	io.ReadCloser
	n *atomic.Int64
}

func (b *deliveredBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.n.Add(int64(n))
	return n, err
}

// pullWithBudget is pullWithCap that also returns how many body bytes the pull budget let
// through to the registry client.
func pullWithBudget(t *testing.T, reg *fakeOCIRegistry, maxBytes int64) (*registry.PullResult, *atomic.Int64, error) {
	t.Helper()
	srv := httptest.NewServer(reg)
	t.Cleanup(srv.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	httpClient := ociPullHTTPClient(ctx, maxBytes)
	delivered := &deliveredCounter{base: httpClient.Transport}
	httpClient.Transport = delivered
	c, err := registry.NewClient(registry.ClientOptHTTPClient(httpClient), registry.ClientOptPlainHTTP(),
		registry.ClientOptWriter(io.Discard))
	require.NoError(t, err)
	res, err := c.Pull(strings.TrimPrefix(srv.URL, "http://") + "/charts/c:1.0.0")
	return res, &delivered.n, err
}

func TestOCIChartPullWithinTheCapSucceeds(t *testing.T) {
	reg := newFakeOCIRegistry()
	chart := bytes.Repeat([]byte("c"), 1<<20)
	reg.addManifest("1.0.0", reg.addBlob(registry.ConfigMediaType, chartConfig), reg.addBlob(registry.ChartLayerMediaType, chart))
	res, err := pullWithCap(t, reg, 2<<20)
	require.NoError(t, err)
	require.Equal(t, chart, res.Chart.Data)
}

// A layer declared larger than the cap is refused before it is downloaded.
func TestOCIChartPullRefusesALayerDeclaredOverTheCap(t *testing.T) {
	reg := newFakeOCIRegistry()
	const maxBytes = 1 << 20
	reg.addManifest("1.0.0", reg.addBlob(registry.ConfigMediaType, chartConfig),
		reg.addBlob(registry.ChartLayerMediaType, bytes.Repeat([]byte("c"), maxBytes+1)))
	_, err := pullWithCap(t, reg, maxBytes)
	require.ErrorContains(t, err, fmt.Sprintf("declares %d bytes, more than the %d-byte limit", maxBytes+1, maxBytes))
	require.Less(t, reg.blobBytes.Load(), int64(maxBytes), "the oversized layer must not be downloaded")
}

// A layer declared within the cap whose blob runs on for ever is cut off at the cap: the
// declared size does not help it.
func TestOCIChartPullCutsOffABlobLongerThanDeclared(t *testing.T) {
	reg := newFakeOCIRegistry()
	const maxBytes = 1 << 20
	layer := ociDesc{MediaType: registry.ChartLayerMediaType, Digest: digestOf([]byte("x")), Size: 1}
	reg.blobs[layer.Digest] = func(w io.Writer) {
		chunk := bytes.Repeat([]byte("x"), 32<<10)
		for i := 0; i < 1024; i++ { // 32 MiB at most, far past the cap
			if _, err := w.Write(chunk); err != nil {
				return
			}
		}
	}
	reg.addManifest("1.0.0", reg.addBlob(registry.ConfigMediaType, chartConfig), layer)
	_, delivered, err := pullWithBudget(t, reg, maxBytes)
	require.Error(t, err)
	// The registry client is handed no more than the pull budget; what the registry wrote can
	// exceed that only by what the connection buffered, which with this release's Helm (oras-go
	// v1) runs to several MiB on loopback, far short of the 32 MiB the blob would send.
	require.LessOrEqual(t, delivered.Load(), int64(maxBytes+ociPullMetadataBytes))
	require.Less(t, reg.blobBytes.Load(), int64(16*maxBytes))
}

// An index fanning out to many chart manifests, each within the cap, is bounded as one pull.
func TestOCIChartPullBoundsTheWholePull(t *testing.T) {
	reg := newFakeOCIRegistry()
	const maxBytes = 1 << 20
	cfg := reg.addBlob(registry.ConfigMediaType, chartConfig)
	var manifests []ociDesc
	for i := 0; i < 8; i++ {
		layer := reg.addBlob(registry.ChartLayerMediaType, bytes.Repeat([]byte{byte('a' + i)}, maxBytes-1024))
		manifests = append(manifests, reg.addManifest(fmt.Sprintf("m%d", i), cfg, layer))
	}
	idx, _ := json.Marshal(map[string]any{
		"schemaVersion": 2,
		"mediaType":     "application/vnd.oci.image.index.v1+json",
		"manifests":     manifests,
	})
	reg.putManifest("1.0.0", "application/vnd.oci.image.index.v1+json", idx)
	_, delivered, err := pullWithBudget(t, reg, maxBytes)
	require.ErrorContains(t, err, "the OCI chart pull read more than")
	require.LessOrEqual(t, delivered.Load(), int64(maxBytes+ociPullMetadataBytes))
	// With this release's Helm (oras-go v1) the connection buffers several MiB past the budget
	// before the pull stops, as in TestOCIChartPullCutsOffABlobLongerThanDeclared; the pull still
	// stops before the registry has sent every layer the index fans out to.
	require.Less(t, reg.blobBytes.Load(), int64(8*(maxBytes-1024)))
}

// A manifest declaring a child manifest over the cap is refused too.
func TestOCIChartPullRefusesAManifestDeclaredOverTheCap(t *testing.T) {
	reg := newFakeOCIRegistry()
	const maxBytes = 1 << 20
	idx, _ := json.Marshal(map[string]any{
		"schemaVersion": 2,
		"mediaType":     "application/vnd.oci.image.index.v1+json",
		"manifests":     []ociDesc{{MediaType: "application/vnd.oci.image.manifest.v1+json", Digest: digestOf([]byte("m")), Size: 64 << 30}},
	})
	reg.putManifest("1.0.0", "application/vnd.oci.image.index.v1+json", idx)
	_, err := pullWithCap(t, reg, maxBytes)
	require.ErrorContains(t, err, fmt.Sprintf("declares %d bytes, more than the %d-byte limit", int64(64<<30), maxBytes))
}

// A blob response whose Content-Length is over the cap is refused unread, whatever the manifest
// declared for it.
func TestOCIChartPullRefusesAResponseLongerThanTheCap(t *testing.T) {
	reg := newFakeOCIRegistry()
	const maxBytes = 1 << 20
	layer := ociDesc{MediaType: registry.ChartLayerMediaType, Digest: digestOf([]byte("y")), Size: 1}
	reg.blobs[layer.Digest] = func(w io.Writer) {
		if rw, ok := w.(countingWriter).w.(http.ResponseWriter); ok {
			rw.Header().Set("Content-Length", strconv.Itoa(4*maxBytes))
		}
		_, _ = w.Write(bytes.Repeat([]byte("y"), 4*maxBytes))
	}
	reg.addManifest("1.0.0", reg.addBlob(registry.ConfigMediaType, chartConfig), layer)
	_, err := pullWithCap(t, reg, maxBytes)
	require.ErrorContains(t, err, fmt.Sprintf("declares %d bytes, more than the %d-byte limit", 4*maxBytes, maxBytes))
}
