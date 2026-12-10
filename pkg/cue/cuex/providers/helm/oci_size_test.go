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
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/stretchr/testify/require"
	"helm.sh/helm/v3/pkg/registry"
	"oras.land/oras-go/v2/content"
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
	httpClient, release := ociPullHTTPClient(ctx, maxBytes)
	t.Cleanup(release)
	pullBudget := httpClient.Transport.(*ociPullBudget)
	delivered := &deliveredCounter{base: httpClient.Transport}
	httpClient.Transport = delivered
	c, err := registry.NewClient(registry.ClientOptHTTPClient(httpClient), registry.ClientOptPlainHTTP(),
		registry.ClientOptWriter(io.Discard))
	require.NoError(t, err)
	res, err := c.Pull(strings.TrimPrefix(srv.URL, "http://") + "/charts/c:1.0.0")
	// As fetchOCIChart reports it.
	return res, &delivered.n, pullBudget.explain(err)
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
	// The registry client is handed no more than the pull budget (the protection). What the
	// registry wrote can exceed that only by what the loopback connection buffered before the
	// pull was cut off, which depends on socket buffers and load and has reached several MiB
	// in CI: it is held well short of the 32 MiB the blob would send.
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
	// The registry may have written one more layer into the connection before the pull stopped.
	require.Less(t, reg.blobBytes.Load(), int64(maxBytes+ociPullMetadataBytes+2*maxBytes))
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

// Bytes a pull reads after its share of helmDownloads was given back are not charged: a read
// that comes late (the registry client still running after the render gave up on it) fails
// instead of holding the shared budget for good.
func TestOCIPullChargesNothingAfterItsRelease(t *testing.T) {
	require.Zero(t, helmDownloads.inUse())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	httpClient, release := ociPullHTTPClient(ctx, 1<<20)
	// The release is idempotent, so the explicit calls below stay; this one gives the shared
	// budget back if an assertion fails first.
	t.Cleanup(release)
	b := httpClient.Transport.(*ociPullBudget)
	body := &ociPullBody{ReadCloser: io.NopCloser(bytes.NewReader(bytes.Repeat([]byte("c"), 8<<10))), b: b}
	buf := make([]byte, 4<<10)
	n, err := body.Read(buf)
	require.NoError(t, err)
	require.Equal(t, int64(n), helmDownloads.inUse())

	release()
	require.Zero(t, helmDownloads.inUse())
	_, err = body.Read(buf)
	require.Error(t, err, "a read after the release is refused")
	require.Zero(t, helmDownloads.inUse(), "a read after the release stays charged")
	release()
	require.Zero(t, helmDownloads.inUse(), "a second release gives back nothing more")
}

// A pull cut off by its context gives back its share of helmDownloads once the registry
// operation has ended, so nothing it read stays charged.
func TestOCIPullCutOffReturnsTheDownloadBudget(t *testing.T) {
	require.Zero(t, helmDownloads.inUse())
	const first = 64 << 10
	layer := bytes.Repeat([]byte("c"), 2*first)
	unblock := make(chan struct{})
	reg := newFakeOCIRegistry()
	d := digestOf(layer)
	reg.blobs[d] = func(w io.Writer) {
		_, _ = w.Write(layer[:first])
		<-unblock
		_, _ = w.Write(layer[first:])
	}
	reg.addManifest("1.0.0", reg.addBlob(registry.ConfigMediaType, chartConfig), ociDesc{MediaType: registry.ChartLayerMediaType, Digest: d, Size: int64(len(layer))})
	srv := httptest.NewServer(reg)
	defer srv.Close()
	defer func() {
		select {
		case <-unblock:
		default:
			close(unblock)
		}
	}()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	httpClient, release := ociPullHTTPClient(ctx, 1<<20)
	t.Cleanup(release) // idempotent; awaitOCIPull calls it too
	c, err := registry.NewClient(registry.ClientOptHTTPClient(httpClient), registry.ClientOptPlainHTTP(), registry.ClientOptWriter(io.Discard))
	require.NoError(t, err)
	ref := strings.TrimPrefix(srv.URL, "http://") + "/charts/c:1.0.0"

	done := make(chan error, 1)
	go func() {
		_, err := awaitOCIPull(ctx, func() (*registry.PullResult, error) { return c.Pull(ref) }, release)
		done <- err
	}()
	// The pull is part-way through the layer, holding what it has read.
	require.Eventually(t, func() bool { return helmDownloads.inUse() >= first/2 }, 30*time.Second, 5*time.Millisecond)
	cancel()
	require.ErrorIs(t, <-done, context.Canceled)
	close(unblock)
	require.Eventually(t, func() bool { return helmDownloads.inUse() == 0 }, 30*time.Second, 5*time.Millisecond,
		"the cut-off pull still holds %d bytes of the download budget", helmDownloads.inUse())
}

// A pull whose context ended before it started gives back its share too.
func TestOCIPullNeverStartedReturnsTheDownloadBudget(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	released := 0
	_, err := awaitOCIPull(ctx, func() (*registry.PullResult, error) {
		t.Fatal("a pull with an ended context was started")
		return nil, nil
	}, func() { released++ })
	require.ErrorIs(t, err, context.Canceled)
	require.Equal(t, 1, released)
}

// A pull that reaches its bound on the read that checks a blob has ended is reported with the
// bound, not with what the registry client makes of it. oras checks that a blob ends by reading
// one more byte and reports any error from that read as "trailing data", so before explain the
// error depended on which of the concurrent blob copies reached the bound first.
func TestOCIPullReportsTheBoundItRanInto(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	httpClient, release := ociPullHTTPClient(ctx, 1024)
	t.Cleanup(release)
	b := httpClient.Transport.(*ociPullBudget)
	// A blob of exactly the pull's budget, followed by one byte more.
	blob := bytes.Repeat([]byte("c"), int(b.budget))
	body := &ociPullBody{ReadCloser: io.NopCloser(bytes.NewReader(append(blob, 'c'))), b: b}
	_, err := content.ReadAll(body, ocispec.Descriptor{MediaType: registry.ChartLayerMediaType, Digest: digest.FromBytes(blob), Size: int64(len(blob))})
	require.ErrorIs(t, err, content.ErrTrailingData, "oras no longer drops the read's error; explain may be simpler now")
	explained := b.explain(err)
	require.ErrorContains(t, explained, "the OCI chart pull read more than")
	require.ErrorContains(t, explained, "trailing data")

	// A pull that ran into no bound reports the client's error as it is, and success as success.
	require.NoError(t, b.explain(nil))
	fresh, releaseFresh := ociPullHTTPClient(ctx, 1024)
	t.Cleanup(releaseFresh)
	plain := errors.New("manifest unknown")
	require.Equal(t, plain, fresh.Transport.(*ociPullBudget).explain(plain))
}
