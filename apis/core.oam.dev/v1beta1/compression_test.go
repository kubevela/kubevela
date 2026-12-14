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

package v1beta1

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"runtime"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"
	"github.com/kubevela/pkg/util/compression"
	"github.com/stretchr/testify/require"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
)

// bombSize is how far the hostile payloads below expand: four times the ceiling, so an
// unbounded decoder would allocate far more than a bounded one may.
const bombSize = 4 * DefaultMaxDecompressedSpecBytes

// compressedDigits returns base64 of n ASCII digits compressed with t, built by streaming so the
// test never holds the expanded payload.
func compressedDigits(t *testing.T, ct compression.Type, n int64) string {
	t.Helper()
	var buf bytes.Buffer
	var w io.WriteCloser
	switch ct {
	case compression.Gzip:
		gz, err := gzip.NewWriterLevel(&buf, gzip.BestCompression)
		require.NoError(t, err)
		w = gz
	case compression.Zstd:
		zw, err := zstd.NewWriter(&buf, zstd.WithEncoderLevel(zstd.SpeedFastest))
		require.NoError(t, err)
		w = zw
	}
	// A JSON string of digits, so only the size, not a syntax error, can stop the decode.
	_, err := w.Write([]byte(`{"application":{"spec":{"components":[]}},"x":"`))
	require.NoError(t, err)
	_, err = io.CopyN(w, digitReader{}, n)
	require.NoError(t, err)
	_, err = w.Write([]byte(`"}`))
	require.NoError(t, err)
	require.NoError(t, w.Close())
	return base64.StdEncoding.EncodeToString(buf.Bytes())
}

type digitReader struct{}

func (digitReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = '0'
	}
	return len(p), nil
}

func allocatedDuring(f func()) uint64 {
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	f()
	runtime.ReadMemStats(&after)
	return after.TotalAlloc - before.TotalAlloc
}

func TestCompressedRevisionIsDecodedWithinTheCeiling(t *testing.T) {
	for _, ct := range []compression.Type{compression.Gzip, compression.Zstd} {
		t.Run(string(ct), func(t *testing.T) {
			data := compressedDigits(t, ct, bombSize)
			doc := fmt.Sprintf(`{"spec":{"compression":{"type":%q,"data":%q}}}`, ct, data)

			rev := &ApplicationRevision{}
			var err error
			allocated := allocatedDuring(func() { err = json.Unmarshal([]byte(doc), rev) })
			require.NoError(t, err, "an over-limit revision must not fail the read")
			require.Less(t, allocated, uint64(3*MaxDecompressedSpecBytes()), "the decode must stop at the ceiling")

			decodeErr := rev.Spec.DecodeError()
			require.Error(t, decodeErr)
			require.Contains(t, decodeErr.Error(), fmt.Sprintf("more than %d bytes", MaxDecompressedSpecBytes()))
			require.Empty(t, rev.Spec.Application.Spec.Components)
			require.Equal(t, data, rev.Spec.Compression.Data, "the compressed form is kept")

			rt := &ResourceTracker{}
			rtDoc := fmt.Sprintf(`{"spec":{"compression":{"type":%q,"data":%q}}}`, ct, data)
			require.NoError(t, json.Unmarshal([]byte(rtDoc), rt))
			require.ErrorContains(t, rt.Spec.DecodeError(), fmt.Sprintf("more than %d bytes", MaxDecompressedSpecBytes()))
			require.Nil(t, rt.Spec.ManagedResources)
		})
	}
}

// One undecodable revision in a list does not fail the list; the others decode as before.
func TestUndecodableRevisionDoesNotFailItsList(t *testing.T) {
	good := &ApplicationRevision{}
	good.Name = "good"
	good.Spec.Application = Application{Spec: ApplicationSpec{Components: []common.ApplicationComponent{{Name: "web"}}}}
	good.Spec.Compression.SetType(compression.Zstd)
	goodJSON, err := json.Marshal(good)
	require.NoError(t, err)

	for _, bad := range []string{
		`{"metadata":{"name":"unknown"},"spec":{"compression":{"type":"brotli","data":"eHh4"}}}`,
		`{"metadata":{"name":"garbage"},"spec":{"compression":{"type":"gzip","data":"eHh4"}}}`,
		`{"metadata":{"name":"notbase64"},"spec":{"compression":{"type":"zstd","data":"!!"}}}`,
		`{"metadata":{"name":"empty"},"spec":{"compression":{"type":"gzip"}}}`,
	} {
		list := &ApplicationRevisionList{}
		doc := `{"items":[` + bad + `,` + string(goodJSON) + `]}`
		require.NoError(t, json.Unmarshal([]byte(doc), list), bad)
		require.Len(t, list.Items, 2)
		require.Error(t, list.Items[0].Spec.DecodeError(), bad)
		require.NoError(t, list.Items[1].Spec.DecodeError())
		require.Equal(t, "web", list.Items[1].Spec.Application.Spec.Components[0].Name)

		// Written back as it was read, not replaced by the empty fields it decoded to.
		out, err := json.Marshal(&list.Items[0])
		require.NoError(t, err, bad)
		var again ApplicationRevision
		require.NoError(t, json.Unmarshal(out, &again))
		require.Equal(t, list.Items[0].Spec.Compression, again.Spec.Compression)
		// A deep copy keeps the failure.
		require.Error(t, list.Items[0].DeepCopy().Spec.DecodeError())
	}
}

// Large revisions and trackers the controller writes still round-trip under the ceiling,
// including a zstd frame whose window is the whole payload.
func TestLargeCompressedSpecsRoundTrip(t *testing.T) {
	big := strings.Repeat("abcdefghij0123456789", 1<<20/20*24) // ~24 MiB of compressible text
	for _, ct := range []compression.Type{compression.Gzip, compression.Zstd} {
		rev := &ApplicationRevision{}
		rev.Spec.Application = Application{Spec: ApplicationSpec{Components: []common.ApplicationComponent{{Name: big}}}}
		rev.Spec.Compression.SetType(ct)
		b, err := json.Marshal(rev)
		require.NoError(t, err)
		out := &ApplicationRevision{}
		require.NoError(t, json.Unmarshal(b, out))
		require.NoError(t, out.Spec.DecodeError())
		require.Equal(t, big, out.Spec.Application.Spec.Components[0].Name)
		require.Empty(t, out.Spec.Compression.Data)

		rt := &ResourceTracker{}
		rt.Spec.ManagedResources = []ManagedResource{{OAMObjectReference: common.OAMObjectReference{Component: big}}}
		rt.Spec.Compression.SetType(ct)
		b, err = json.Marshal(rt)
		require.NoError(t, err)
		rtOut := &ResourceTracker{}
		require.NoError(t, json.Unmarshal(b, rtOut))
		require.NoError(t, rtOut.Spec.DecodeError())
		require.Equal(t, big, rtOut.Spec.ManagedResources[0].Component)
	}
}

// DecodeError reports the failure recorded when the object was read; it does not decode the
// payload again. Callers check it on every reconcile, and a re-decode would cost up to
// MaxDecompressedSpecBytes() each time.
func TestDecodeErrorDoesNotDecodeAgain(t *testing.T) {
	data := compressedDigits(t, compression.Zstd, bombSize)
	doc := fmt.Sprintf(`{"spec":{"compression":{"type":"zstd","data":%q}}}`, data)
	rev := &ApplicationRevision{}
	require.NoError(t, json.Unmarshal([]byte(doc), rev))
	rt := &ResourceTracker{}
	require.NoError(t, json.Unmarshal([]byte(doc), rt))
	revCopy, rtCopy := rev.DeepCopy(), rt.DeepCopy()

	const calls = 10
	allocated := allocatedDuring(func() {
		for i := 0; i < calls; i++ {
			require.ErrorContains(t, rev.Spec.DecodeError(), fmt.Sprintf("more than %d bytes", MaxDecompressedSpecBytes()))
			require.ErrorContains(t, rt.Spec.DecodeError(), fmt.Sprintf("more than %d bytes", MaxDecompressedSpecBytes()))
			require.ErrorContains(t, revCopy.Spec.DecodeError(), fmt.Sprintf("more than %d bytes", MaxDecompressedSpecBytes()))
			require.ErrorContains(t, rtCopy.Spec.DecodeError(), fmt.Sprintf("more than %d bytes", MaxDecompressedSpecBytes()))
		}
	})
	require.Less(t, allocated, uint64(1<<20), "DecodeError must not decode the payload again")

	// The recorded reason is never serialized.
	out, err := json.Marshal(rev)
	require.NoError(t, err)
	require.NotContains(t, string(out), "more than")
	out, err = json.Marshal(rt)
	require.NoError(t, err)
	require.NotContains(t, string(out), "more than")
}

// compressedJSONOfSize returns base64 of a JSON document of exactly size bytes, compressed with
// ct. For zstd, withSize writes the content size in the frame header (as EncodeAll does); without
// it the frame is streamed and carries no size, so only the decoder's running count can stop it.
func compressedJSONOfSize(t *testing.T, ct compression.Type, size int64, withSize bool) string {
	t.Helper()
	const prefix, suffix = `{"x":"`, `"}`
	var buf bytes.Buffer
	var w io.WriteCloser
	switch ct {
	case compression.Gzip:
		gz, err := gzip.NewWriterLevel(&buf, gzip.BestSpeed)
		require.NoError(t, err)
		w = gz
	case compression.Zstd:
		zw, err := zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedFastest))
		require.NoError(t, err)
		if withSize {
			zw.ResetContentSize(&buf, size)
		} else {
			zw.Reset(&buf)
		}
		w = zw
	}
	_, err := w.Write([]byte(prefix))
	require.NoError(t, err)
	_, err = io.CopyN(w, digitReader{}, size-int64(len(prefix)+len(suffix)))
	require.NoError(t, err)
	_, err = w.Write([]byte(suffix))
	require.NoError(t, err)
	require.NoError(t, w.Close())
	return base64.StdEncoding.EncodeToString(buf.Bytes())
}

// A spec of exactly MaxDecompressedSpecBytes() decodes; one byte more is refused, for gzip and for
// zstd frames with and without a content size in their header.
func TestDecodeCompressedTextBoundary(t *testing.T) {
	for _, tc := range []struct {
		name     string
		ct       compression.Type
		withSize bool
	}{
		{"gzip", compression.Gzip, false},
		{"zstd streamed", compression.Zstd, false},
		{"zstd with content size", compression.Zstd, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var v struct {
				X string `json:"x"`
			}
			at := compression.CompressedText{Type: tc.ct, Data: compressedJSONOfSize(t, tc.ct, MaxDecompressedSpecBytes(), tc.withSize)}
			require.NoError(t, decodeCompressedText(at, &v))
			require.Len(t, v.X, int(MaxDecompressedSpecBytes())-8)
			v.X = ""

			over := compression.CompressedText{Type: tc.ct, Data: compressedJSONOfSize(t, tc.ct, MaxDecompressedSpecBytes()+1, tc.withSize)}
			var err error
			allocated := allocatedDuring(func() { err = decodeCompressedText(over, &v) })
			require.ErrorContains(t, err, fmt.Sprintf("more than %d bytes", MaxDecompressedSpecBytes()))
			require.Less(t, allocated, uint64(3*MaxDecompressedSpecBytes()))
		})
	}
}

// A zstd frame whose header claims far more than the ceiling is refused before its output is
// allocated, as is a streamed one that runs past it.
func TestZstdBombIsRefusedWithBoundedAllocation(t *testing.T) {
	for _, withSize := range []bool{false, true} {
		t.Run(fmt.Sprintf("withSize=%t", withSize), func(t *testing.T) {
			bomb := compression.CompressedText{Type: compression.Zstd, Data: compressedJSONOfSize(t, compression.Zstd, bombSize, withSize)}
			var v map[string]interface{}
			var err error
			allocated := allocatedDuring(func() { err = decodeCompressedText(bomb, &v) })
			require.ErrorContains(t, err, fmt.Sprintf("more than %d bytes", MaxDecompressedSpecBytes()))
			require.Less(t, allocated, uint64(3*MaxDecompressedSpecBytes()))
		})
	}
}

// The zstd specs the controller writes take the one-call decode: either the frame header states
// their size, or they are small enough for unsizedZstdFrameBuffer.
func TestControllerWrittenZstdSpecsTakeTheOneCallDecode(t *testing.T) {
	for _, n := range []int{0, 1, 3, 10, 30, 1000} {
		rt := &ResourceTracker{}
		for i := 0; i < n; i++ {
			rt.Spec.ManagedResources = append(rt.Spec.ManagedResources, ManagedResource{OAMObjectReference: common.OAMObjectReference{Component: fmt.Sprintf("c%d", i)}})
		}
		var c compression.CompressedText
		c.SetType(compression.Zstd)
		require.NoError(t, c.EncodeFrom(rt.Spec.ManagedResources))
		raw, err := base64.StdEncoding.DecodeString(c.Data)
		require.NoError(t, err)
		var h zstd.Header
		require.NoError(t, h.Decode(raw))
		size := uint64(unsizedZstdFrameBuffer)
		if h.HasFCS {
			size = h.FrameContentSize
		}
		decoded, err := specLimits.Load().zstd.DecodeAll(raw, make([]byte, 0, size))
		require.NoError(t, err, "n=%d", n)
		want, err := json.Marshal(rt.Spec.ManagedResources)
		require.NoError(t, err)
		require.Equal(t, string(want), string(decoded))
	}
}

// Input of more than one frame is decoded in full when it fits, and refused with bounded
// allocation when a later frame, which states no size, runs past the ceiling.
func TestZstdMultipleFrames(t *testing.T) {
	enc, err := zstd.NewWriter(nil)
	require.NoError(t, err)
	first := enc.EncodeAll([]byte(`{"x":"`), nil)
	second := enc.EncodeAll([]byte(`00"}`), nil)
	var v struct {
		X string `json:"x"`
	}
	ok := compression.CompressedText{Type: compression.Zstd, Data: base64.StdEncoding.EncodeToString(append(append([]byte{}, first...), second...))}
	require.NoError(t, decodeCompressedText(ok, &v))
	require.Equal(t, "00", v.X)

	streamed, err := base64.StdEncoding.DecodeString(compressedJSONOfSize(t, compression.Zstd, bombSize, false))
	require.NoError(t, err)
	bomb := compression.CompressedText{Type: compression.Zstd, Data: base64.StdEncoding.EncodeToString(append(append([]byte{}, first...), streamed...))}
	allocated := allocatedDuring(func() { err = decodeCompressedText(bomb, &v) })
	require.ErrorContains(t, err, fmt.Sprintf("more than %d bytes", MaxDecompressedSpecBytes()))
	require.Less(t, allocated, uint64(3*MaxDecompressedSpecBytes()))
}

// The ceiling can be set (vela-core's --max-decompressed-spec-bytes): a spec over a lowered
// ceiling is refused, with ErrDecompressedSpecTooLarge in its DecodeError chain and the ceiling in
// the message, and decodes again once it is raised. A ceiling that is not positive is refused.
func TestSetMaxDecompressedSpecBytes(t *testing.T) {
	t.Cleanup(func() { require.NoError(t, SetMaxDecompressedSpecBytes(DefaultMaxDecompressedSpecBytes)) })
	require.Equal(t, DefaultMaxDecompressedSpecBytes, MaxDecompressedSpecBytes())
	require.Error(t, SetMaxDecompressedSpecBytes(0))
	require.Error(t, SetMaxDecompressedSpecBytes(-1))
	require.Equal(t, DefaultMaxDecompressedSpecBytes, MaxDecompressedSpecBytes())

	for name, tc := range map[string]struct {
		ct       compression.Type
		withSize bool
	}{
		"gzip": {compression.Gzip, false}, "zstd with size": {compression.Zstd, true}, "zstd without size": {compression.Zstd, false},
	} {
		ct := tc.ct
		t.Run(name, func(t *testing.T) {
			// Without a size, zstd decodes into a 64 KiB buffer first, larger than this ceiling.
			payload := compressedJSONOfSize(t, ct, 4096, tc.withSize)
			read := func() *ResourceTracker {
				raw, err := json.Marshal(map[string]interface{}{"spec": map[string]interface{}{"compression": map[string]interface{}{"type": ct, "data": payload}}})
				require.NoError(t, err)
				rt := &ResourceTracker{}
				require.NoError(t, json.Unmarshal(raw, rt))
				return rt
			}
			require.NoError(t, SetMaxDecompressedSpecBytes(4095))
			err := read().Spec.DecodeError()
			require.ErrorIs(t, err, ErrDecompressedSpecTooLarge)
			require.ErrorContains(t, err, "more than 4095 bytes, the most a spec may hold")

			require.NoError(t, SetMaxDecompressedSpecBytes(4096))
			// The payload is a JSON object, not a list, so it fails as JSON, not as too large.
			err = read().Spec.DecodeError()
			require.Error(t, err)
			require.NotErrorIs(t, err, ErrDecompressedSpecTooLarge)
		})
	}
}
