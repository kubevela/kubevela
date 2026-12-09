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
	"strings"
	"sync/atomic"

	"github.com/klauspost/compress/zstd"
	"github.com/kubevela/pkg/util/compression"
)

// DefaultMaxDecompressedSpecBytes is the default of MaxDecompressedSpecBytes. The API server only
// caps the compressed object (the 1.5 MiB etcd request limit), and a gzip or zstd stream can expand
// by a factor of a thousand or more, so the decoder needs a ceiling of its own: these objects are
// decoded by the controller's cluster-wide informers, and one object decompressing without bound
// would exhaust the controller's memory. The JSON these objects hold compresses about 8 to 13 times
// (see the measurements in github.com/kubevela/pkg/util/compression), so a spec that fills the etcd
// limit decompresses to about 20 MiB; 64 MiB leaves room for unusually repetitive specs while
// bounding what one object can cost.
const DefaultMaxDecompressedSpecBytes int64 = 64 << 20

// specDecodeLimits are the ceiling and the zstd decoder built for it, swapped together so a decode
// never pairs a decoder with another ceiling.
type specDecodeLimits struct {
	max  int64
	zstd *zstd.Decoder
}

var specLimits atomic.Pointer[specDecodeLimits]

func init() {
	if err := SetMaxDecompressedSpecBytes(DefaultMaxDecompressedSpecBytes); err != nil {
		panic(err)
	}
}

// MaxDecompressedSpecBytes is the most bytes the compressed spec of one ApplicationRevision or
// ResourceTracker may expand to; see DefaultMaxDecompressedSpecBytes.
func MaxDecompressedSpecBytes() int64 {
	return specLimits.Load().max
}

// MinMaxDecompressedSpecBytes is the least ceiling vela-core's --max-decompressed-spec-bytes flag
// (and the chart) accepts: the zstd decoders work in a window of at least minZstdWindow (8 MiB)
// whatever the ceiling, so a lower ceiling would still bound the output but not what a decode
// may hold.
const MinMaxDecompressedSpecBytes int64 = minZstdWindow

// SetMaxDecompressedSpecBytes sets MaxDecompressedSpecBytes. It refuses a ceiling that is not
// positive. A ceiling below MinMaxDecompressedSpecBytes, which the flag refuses, bounds the
// output only (tests use one to exceed it cheaply); the decoder's memory stays bounded by its
// 8 MiB window. It is meant to be called once at start, before anything is decoded; a decode already
// running keeps the ceiling it started with.
func SetMaxDecompressedSpecBytes(n int64) error {
	if n <= 0 {
		return fmt.Errorf("the decompressed spec ceiling must be positive, got %d", n)
	}
	// The decoder built here, stored with the ceiling in specDecodeLimits.zstd, decodes the zstd
	// specs the controller writes (compression.CompressedText encodes with EncodeAll). One
	// decoder serves the process: it is safe for concurrent DecodeAll calls and reuses its block
	// decoders between them, which a decoder created per object cannot. Concurrency 0 sizes its pool to GOMAXPROCS, so the controller's workers and
	// informers do not queue on it. With the cap limit, DecodeAll writes no more than the
	// capacity of the buffer it is given, so the caller decides the allocation; the default
	// decoder would allow up to 64 GiB. A replaced decoder is not closed, since a decode may
	// still be using it; built with no reader, it holds no goroutines.
	l := &specDecodeLimits{max: n}
	d, err := zstd.NewReader(nil,
		zstd.WithDecoderConcurrency(0),
		zstd.WithDecodeAllCapLimit(true),
		zstd.WithDecoderMaxMemory(l.window()),
		zstd.WithDecoderMaxWindow(l.window()))
	if err != nil {
		return fmt.Errorf("cannot build the zstd spec decoder: %w", err)
	}
	l.zstd = d
	specLimits.Store(l)
	return nil
}

// minZstdWindow is the smallest window and memory limit the zstd decoders are given: the 8 MiB
// window zstd encoders use by default, so a low ceiling still reads their frames and refuses them
// as too large rather than as undecodable. These bound what decoding costs; the output is bounded
// by max on its own.
const minZstdWindow = 8 << 20

func (l *specDecodeLimits) window() uint64 {
	return uint64(max(l.max, minZstdWindow))
}

// unsizedZstdFrameBuffer is the buffer a zstd frame that does not state its size is first decoded
// into. EncodeAll leaves the size out only for small inputs (a few hundred bytes), so the specs the
// controller writes fit; anything longer is read again through the streaming reader.
const unsizedZstdFrameBuffer = 64 << 10

// decodeZstd decompresses raw, refusing output past MaxDecompressedSpecBytes. It decodes in one
// call into a buffer of the size the frame header states (or unsizedZstdFrameBuffer when it states
// none). Output that does not fit (a streamed frame, a frame larger than it claims, or further
// frames) is read again through a streaming reader of its own: slower, but its output never grows
// a buffer far past the ceiling.
func decodeZstd(limits *specDecodeLimits, raw []byte) ([]byte, error) {
	var h zstd.Header
	if err := h.Decode(raw); err != nil {
		return nil, fmt.Errorf("cannot decode the zstd compressed data: %w", err)
	}
	size := uint64(unsizedZstdFrameBuffer)
	if h.HasFCS {
		// #nosec G115 -- limits.max is positive: SetMaxDecompressedSpecBytes refuses any other.
		if h.FrameContentSize > uint64(limits.max) {
			return nil, tooLargeError(compression.Zstd, limits.max)
		}
		size = h.FrameContentSize
	}
	decoded, err := limits.zstd.DecodeAll(raw, make([]byte, 0, size))
	if err == nil {
		// An unsized frame's buffer may be larger than a low ceiling.
		if int64(len(decoded)) > limits.max {
			return nil, tooLargeError(compression.Zstd, limits.max)
		}
		return decoded, nil
	}
	if !errors.Is(err, zstd.ErrDecoderSizeExceeded) {
		return nil, fmt.Errorf("cannot decode the zstd compressed data: %w", err)
	}
	// One goroutine and a window no larger than the ceiling.
	zr, err := zstd.NewReader(bytes.NewReader(raw),
		zstd.WithDecoderConcurrency(1),
		zstd.WithDecoderLowmem(true),
		zstd.WithDecoderMaxMemory(limits.window()),
		zstd.WithDecoderMaxWindow(limits.window()))
	if err != nil {
		return nil, fmt.Errorf("cannot decode the zstd compressed data: %w", err)
	}
	defer zr.Close()
	return readCapped(zr, compression.Zstd, limits.max)
}

// First and largest chunk readCapped reads into: small specs cost one small buffer, and a large
// one is read in chunks of at most maxReadChunk.
const (
	firstReadChunk = 64 << 10
	maxReadChunk   = 4 << 20
)

// readCapped reads r to its end, or to one byte past limit, which tells a
// payload of exactly the ceiling from a longer one.
//
// It reads into chunks, growing from firstReadChunk to maxReadChunk, and copies them once into a
// buffer of the size read, so it allocates about twice what it returns, and about the ceiling for
// a payload it refuses. io.ReadAll, which grows one buffer, allocated several times the ceiling
// before Go 1.26.
func readCapped(r io.Reader, t compression.Type, limit int64) ([]byte, error) {
	lr := io.LimitReader(r, limit+1)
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
			return nil, tooLargeError(t, limit)
		}
		if err != nil {
			return nil, fmt.Errorf("cannot decode the %s compressed data: %w", t, err)
		}
		if size < maxReadChunk {
			size *= 2
		}
	}
	if int64(total) > limit {
		return nil, tooLargeError(t, limit)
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
// MaxDecompressedSpecBytes(), failing as soon as the output goes past them.
func decodeCompressedText(c compression.CompressedText, obj interface{}) error {
	raw, err := base64.StdEncoding.DecodeString(c.Data)
	if err != nil {
		return fmt.Errorf("cannot decode the %s compressed data: %w", c.Type, err)
	}
	limits := specLimits.Load()
	var decoded []byte
	switch c.Type {
	case compression.Gzip:
		gz, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			return fmt.Errorf("cannot decode the gzip compressed data: %w", err)
		}
		defer func() { _ = gz.Close() }()
		decoded, err = readCapped(gz, compression.Gzip, limits.max)
		if err != nil {
			return err
		}
	case compression.Zstd:
		decoded, err = decodeZstd(limits, raw)
		if err != nil {
			return err
		}
	default:
		return compression.NewUnsupportedCompressionTypeError(string(c.Type))
	}
	return json.Unmarshal(decoded, obj)
}

// ErrDecompressedSpecTooLarge is in the chain of a DecodeError when the compressed spec expands past
// MaxDecompressedSpecBytes, so a caller can tell a spec a higher ceiling would decode from a
// corrupt one.
var ErrDecompressedSpecTooLarge = errors.New("the most a spec may hold")

func tooLargeError(t compression.Type, limit int64) error {
	return fmt.Errorf("the %s compressed data expands to more than %d bytes, %w", t, limit, ErrDecompressedSpecTooLarge)
}

// undecodedCompressionError is the error a spec whose compressed data could not be decoded
// reports, built from the reason recorded when it was read (UndecodedReason), or nil when there is
// none. It does not decode the payload again: callers check it on every use, and each decode may
// cost up to MaxDecompressedSpecBytes(). A reason recorded for a spec that expanded past the
// ceiling has ErrDecompressedSpecTooLarge in its chain.
func undecodedCompressionError(kind, decodeErr string) error {
	if decodeErr == "" {
		return nil
	}
	// The reason is a string, so the sentinel is matched by its text, which ends only what
	// tooLargeError writes. The message is the same either way.
	if rest, ok := strings.CutSuffix(decodeErr, ErrDecompressedSpecTooLarge.Error()); ok {
		return fmt.Errorf("the compressed spec of this %s cannot be used: %s%w", kind, rest, ErrDecompressedSpecTooLarge)
	}
	return fmt.Errorf("the compressed spec of this %s cannot be used: %s", kind, decodeErr)
}
