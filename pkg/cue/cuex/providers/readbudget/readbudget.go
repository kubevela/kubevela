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

// Package readbudget lets the caller of a CUE compile charge what a provider has read before
// the provider hands it to CUE.
//
// A provider that reads from outside the process (an HTTP response, say) holds the bytes it
// read and nothing more; the cost comes once CUE parses them, at many times their size. A
// caller that bounds that cost sets a Reserver on the compile's context, and the provider
// calls Reserve with the bytes it read, before returning them. Without a Reserver, Reserve
// does nothing.
package readbudget

import (
	"context"
	"encoding/json"
	"math"
	"strconv"
	"unicode/utf8"
)

// Reserver is asked for room for n bytes a provider has read. An error refuses them, and the
// provider returns it instead of the bytes.
type Reserver func(ctx context.Context, n int64) error

type reserverKey struct{}

// WithReserver returns a context whose providers reserve what they read with r.
func WithReserver(ctx context.Context, r Reserver) context.Context {
	return context.WithValue(ctx, reserverKey{}, r)
}

// Reserve asks the context's Reserver for room for n bytes read, and returns its refusal.
// Without one it returns nil.
func Reserve(ctx context.Context, n int64) error {
	r, ok := ctx.Value(reserverKey{}).(Reserver)
	if !ok || r == nil {
		return nil
	}
	return r(ctx, n)
}

// JSONSize is the size of v encoded with encoding/json, for a provider that reads a decoded
// value (an object from the API server, a Config's properties) and so has no byte count to
// report. It walks v without encoding it, counting what json.Marshal writes: strings and keys
// with their escapes (json.Marshal escapes <, > and & too), numbers as it formats them. It is
// never less than the encoded size, and equal to it for valid UTF-8 (see stringSize). A value
// of another type is encoded to measure it, and one that cannot be encoded counts as 0.
func JSONSize(v interface{}) int64 {
	var buf [32]byte
	switch t := v.(type) {
	case nil:
		return 4
	case string:
		return stringSize(t)
	case bool:
		if t {
			return 4
		}
		return 5
	case int64:
		return int64(len(strconv.AppendInt(buf[:0], t, 10)))
	case int:
		return int64(len(strconv.AppendInt(buf[:0], int64(t), 10)))
	case int32:
		return int64(len(strconv.AppendInt(buf[:0], int64(t), 10)))
	case float64:
		return floatSize(buf[:0], t, 64)
	case float32:
		return floatSize(buf[:0], float64(t), 32)
	case json.Number:
		if t == "" {
			return 1 // json.Marshal writes an empty Number as 0
		}
		return int64(len(t))
	case map[string]interface{}:
		if t == nil {
			return 4
		}
		n := int64(2)
		for k, child := range t {
			// the key, its colon, and the comma before every entry but the first
			n += stringSize(k) + 1 + JSONSize(child) + 1
		}
		if len(t) > 0 {
			n--
		}
		return n
	case map[string]string:
		if t == nil {
			return 4
		}
		n := int64(2)
		for k, child := range t {
			n += stringSize(k) + 1 + stringSize(child) + 1
		}
		if len(t) > 0 {
			n--
		}
		return n
	case []interface{}:
		if t == nil {
			return 4
		}
		n := int64(2)
		for _, child := range t {
			n += JSONSize(child) + 1
		}
		if len(t) > 0 {
			n--
		}
		return n
	case []string:
		if t == nil {
			return 4
		}
		n := int64(2)
		for _, child := range t {
			n += stringSize(child) + 1
		}
		if len(t) > 0 {
			n--
		}
		return n
	default:
		b, err := json.Marshal(v)
		if err != nil {
			return 0
		}
		return int64(len(b))
	}
}

// stringSize is the size of s as json.Marshal writes it: quoted, with ", \, \b, \f, \n, \r and
// \t escaped in two bytes, other control characters, <, >, &, U+2028 and U+2029 in six (\u00XX).
// Each invalid UTF-8 byte counts six, as \ufffd: encoding/json writes that escape or the three
// bytes of U+FFFD itself, depending on the Go release, and the larger is what is counted.
func stringSize(s string) int64 {
	n := int64(2)
	for i := 0; i < len(s); {
		b := s[i]
		if b < utf8.RuneSelf {
			switch {
			case b == '"' || b == '\\' || b == '\b' || b == '\f' || b == '\n' || b == '\r' || b == '\t':
				n += 2
			case b < 0x20 || b == '<' || b == '>' || b == '&':
				n += 6
			default:
				n++
			}
			i++
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		switch {
		case r == utf8.RuneError && size == 1:
			n += 6
		case r == '\u2028' || r == '\u2029':
			n += 6
		default:
			n += int64(size)
		}
		i += size
	}
	return n
}

// floatSize is the size of f as json.Marshal writes it: the shortest form that reads back, in
// exponent form below 1e-6 and from 1e21 on (with a one-digit negative exponent unpadded),
// plain otherwise. json.Marshal refuses NaN and the infinities; they count as the 4 bytes of null.
func floatSize(buf []byte, f float64, bits int) int64 {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return 4
	}
	format := byte('f')
	if abs := math.Abs(f); abs != 0 {
		if bits == 64 && (abs < 1e-6 || abs >= 1e21) || bits == 32 && (float32(abs) < 1e-6 || float32(abs) >= 1e21) {
			format = 'e'
		}
	}
	b := strconv.AppendFloat(buf, f, format, -1, bits)
	if format == 'e' {
		// json.Marshal writes e-07 as e-7
		if n := len(b); n >= 4 && b[n-4] == 'e' && b[n-3] == '-' && b[n-2] == '0' {
			return int64(n - 1)
		}
	}
	return int64(len(b))
}
