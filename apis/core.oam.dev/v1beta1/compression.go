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
	"errors"
	"fmt"
	"io"

	"github.com/klauspost/compress/zstd"
	"github.com/kubevela/pkg/util/compression"
)

// MaxDecompressedSpecBytes is the most bytes the compressed spec of one ApplicationRevision or
// ResourceTracker may expand to. The API server only caps the compressed object (the 1.5 MiB etcd
// request limit), and a gzip or zstd stream can expand by a factor of a thousand or more, so the
// decoder needs a ceiling of its own: these objects are decoded by the controller's cluster-wide
// informers, and one object decompressing without bound would exhaust the controller's memory.
// The JSON these objects hold compresses about 8 to 13 times (see the measurements in
// github.com/kubevela/pkg/util/compression), so a spec that fills the etcd limit decompresses to
// about 20 MiB; 64 MiB leaves room for unusually repetitive specs while bounding what one object
// can cost.
const MaxDecompressedSpecBytes int64 = 64 << 20

// zstdSpecDecoder decodes the zstd specs the controller writes (compression.CompressedText
// encodes with EncodeAll). One decoder serves the process: it is safe for concurrent DecodeAll
// calls and reuses its block decoders between them, which a decoder created per object cannot.
// Concurrency 0 sizes its pool to GOMAXPROCS, so the controller's workers and informers do not
// queue on it. With the cap limit, DecodeAll writes no more than the capacity of the buffer it is
// given, so the caller decides the allocation; the default decoder would allow up to 64 GiB.
var zstdSpecDecoder = func() *zstd.Decoder {
	d, err := zstd.NewReader(nil,
		zstd.WithDecoderConcurrency(0),
		zstd.WithDecodeAllCapLimit(true),
		zstd.WithDecoderMaxMemory(uint64(MaxDecompressedSpecBytes)),
		zstd.WithDecoderMaxWindow(uint64(MaxDecompressedSpecBytes)))
	if err != nil {
		// Only invalid options fail, and these are constant.
		panic(err)
	}
	return d
}()

// unsizedZstdFrameBuffer is the buffer a zstd frame that does not state its size is first decoded
// into. EncodeAll leaves the size out only for small inputs (a few hundred bytes), so the specs the
// controller writes fit; anything longer is read again through the streaming reader.
const unsizedZstdFrameBuffer = 64 << 10

// decodeZstd decompresses raw, refusing output past MaxDecompressedSpecBytes. It decodes in one
// call into a buffer of the size the frame header states (or unsizedZstdFrameBuffer when it states
// none). Output that does not fit (a streamed frame, a frame larger than it claims, or further
// frames) is read again through a streaming reader of its own: slower, but its output never grows
// a buffer far past the ceiling.
func decodeZstd(raw []byte) ([]byte, error) {
	var h zstd.Header
	if err := h.Decode(raw); err != nil {
		return nil, fmt.Errorf("cannot decode the zstd compressed data: %w", err)
	}
	size := uint64(unsizedZstdFrameBuffer)
	if h.HasFCS {
		if h.FrameContentSize > uint64(MaxDecompressedSpecBytes) {
			return nil, tooLargeError(compression.Zstd)
		}
		size = h.FrameContentSize
	}
	decoded, err := zstdSpecDecoder.DecodeAll(raw, make([]byte, 0, size))
	if err == nil {
		return decoded, nil
	}
	if !errors.Is(err, zstd.ErrDecoderSizeExceeded) {
		return nil, fmt.Errorf("cannot decode the zstd compressed data: %w", err)
	}
	// One goroutine and a window no larger than the ceiling.
	zr, err := zstd.NewReader(bytes.NewReader(raw),
		zstd.WithDecoderConcurrency(1),
		zstd.WithDecoderLowmem(true),
		zstd.WithDecoderMaxMemory(uint64(MaxDecompressedSpecBytes)),
		zstd.WithDecoderMaxWindow(uint64(MaxDecompressedSpecBytes)))
	if err != nil {
		return nil, fmt.Errorf("cannot decode the zstd compressed data: %w", err)
	}
	defer zr.Close()
	return readCapped(zr, compression.Zstd)
}

// First and largest chunk readCapped reads into: small specs cost one small buffer, and a large
// one is read in chunks of at most maxReadChunk.
const (
	firstReadChunk = 64 << 10
	maxReadChunk   = 4 << 20
)

// readCapped reads r to its end, or to one byte past MaxDecompressedSpecBytes, which tells a
// payload of exactly the ceiling from a longer one.
//
// It reads into chunks, growing from firstReadChunk to maxReadChunk, and copies them once into a
// buffer of the size read, so it allocates about twice what it returns, and about the ceiling for
// a payload it refuses. io.ReadAll, which grows one buffer, allocated several times the ceiling
// before Go 1.26.
func readCapped(r io.Reader, t compression.Type) ([]byte, error) {
	lr := io.LimitReader(r, MaxDecompressedSpecBytes+1)
	var chunks [][]byte
	total, size := 0, firstReadChunk
	for {
		chunk := make([]byte, size)
		n, err := io.ReadFull(lr, chunk)
		if n > 0 {
			chunks = append(chunks, chunk[:n])
			total += n
		}
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			break
		}
		if errors.Is(err, zstd.ErrDecoderSizeExceeded) {
			return nil, tooLargeError(t)
		}
		if err != nil {
			return nil, fmt.Errorf("cannot decode the %s compressed data: %w", t, err)
		}
		if size < maxReadChunk {
			size *= 2
		}
	}
	if int64(total) > MaxDecompressedSpecBytes {
		return nil, tooLargeError(t)
	}
	if len(chunks) == 1 {
		return chunks[0], nil
	}
	decoded := make([]byte, 0, total)
	for _, c := range chunks {
		decoded = append(decoded, c...)
	}
	return decoded, nil
}

// decodeCompressedText decodes c into obj, as c.DecodeTo does, but decompresses at most
// MaxDecompressedSpecBytes, failing as soon as the output goes past them.
func decodeCompressedText(c compression.CompressedText, obj interface{}) error {
	raw, err := base64.StdEncoding.DecodeString(c.Data)
	if err != nil {
		return fmt.Errorf("cannot decode the %s compressed data: %w", c.Type, err)
	}
	var decoded []byte
	switch c.Type {
	case compression.Gzip:
		gz, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			return fmt.Errorf("cannot decode the gzip compressed data: %w", err)
		}
		defer func() { _ = gz.Close() }()
		decoded, err = readCapped(gz, compression.Gzip)
		if err != nil {
			return err
		}
	case compression.Zstd:
		decoded, err = decodeZstd(raw)
		if err != nil {
			return err
		}
	default:
		return compression.NewUnsupportedCompressionTypeError(string(c.Type))
	}
	return json.Unmarshal(decoded, obj)
}

func tooLargeError(t compression.Type) error {
	return fmt.Errorf("the %s compressed data expands to more than %d bytes, the most a spec may hold", t, MaxDecompressedSpecBytes)
}

// undecodedCompressionError is the error a spec whose compressed data could not be decoded
// reports, built from the reason recorded when it was read (UndecodedReason), or nil when there is
// none. It does not decode the payload again: callers check it on every use, and each decode may
// cost up to MaxDecompressedSpecBytes.
func undecodedCompressionError(kind, decodeErr string) error {
	if decodeErr == "" {
		return nil
	}
	return fmt.Errorf("the compressed spec of this %s cannot be used: %s", kind, decodeErr)
}
