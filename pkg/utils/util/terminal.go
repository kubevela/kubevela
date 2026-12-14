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

package util

import (
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Strings the CLI reads from a cluster or a remote registry (component and
// step names, status messages, addon descriptions) are written by whoever may
// create those objects or serve that registry. Written to a terminal as they
// are, escape sequences in them move the cursor, erase or rewrite earlier
// lines, set the window title or the clipboard, and so make the output lie.
//
// The helpers below escape every such character visibly instead (ESC becomes
// the six characters \u001b, a stray 0x9b byte becomes \x9b). The escapes are
// the ones JSON uses, so JSON text passed through them decodes to the same
// value.

// maxSGRParams bounds the parameter bytes of an SGR sequence the output layer
// lets through. The CLI's own colours (fatih/color) use a handful.
const maxSGRParams = 32

// SanitizeTerminal escapes terminal control characters in s: C0 controls other
// than newline, tab and the CR of a CRLF line end, DEL, C1 controls, invalid UTF-8 bytes, and the
// invisible bidi and zero-width format characters that can reorder or hide
// text. Use it on a cluster or registry string printed as a block of text.
func SanitizeTerminal(s string) string {
	return sanitize(s, "\n\t", true, false)
}

// SanitizeTerminalLine is SanitizeTerminal for a single-line value such as a
// table cell: newline and tab are escaped too, so a value cannot add a row.
func SanitizeTerminalLine(s string) string {
	return sanitize(s, "", true, false)
}

// SanitizeTerminalKeepSGR is the output-layer check applied by IOStreams. It
// escapes the same C0, DEL, C1 and invalid bytes as SanitizeTerminal, but
// keeps well-formed SGR (colour and style) sequences, which the CLI itself
// writes, and leaves bidi and zero-width characters alone (they are valid in
// YAML and JSON output, which must stay unchanged). An SGR sequence cannot
// move the cursor; one that sets conceal (which would hide the text after it)
// is escaped. Cluster strings are escaped completely before they are coloured.
func SanitizeTerminalKeepSGR(s string) string {
	return sanitize(s, "\n\t", false, true)
}

// SanitizeTerminalArgs applies SanitizeTerminalLine to every string, error,
// fmt.Stringer or other string-kinded value (such as a named phase type) in a,
// for table rows built from cluster data.
func SanitizeTerminalArgs(a ...interface{}) []interface{} {
	out := make([]interface{}, len(a))
	for i, v := range a {
		switch x := v.(type) {
		case string:
			out[i] = SanitizeTerminalLine(x)
		case error:
			out[i] = SanitizeTerminalLine(x.Error())
		case fmt.Stringer:
			out[i] = SanitizeTerminalLine(x.String())
		default:
			if rv := reflect.ValueOf(v); rv.Kind() == reflect.String {
				out[i] = SanitizeTerminalLine(rv.String())
			} else {
				out[i] = v
			}
		}
	}
	return out
}

func decodeRune(s string) (rune, int) {
	r, size := utf8.DecodeRuneInString(s)
	if r == utf8.RuneError && size <= 1 {
		return -1, 1
	}
	return r, size
}

// isTerminalControl reports whether r can change what a terminal shows other
// than as a printable glyph. format adds the invisible bidi and zero-width
// characters. ZWJ and ZWNJ are left out: emoji sequences and several scripts
// need them, and they reorder nothing.
func isTerminalControl(r rune, format bool) bool {
	switch {
	case r < 0x20, r == 0x7f, r >= 0x80 && r <= 0x9f:
		return true
	case !format:
		return false
	case r >= 0x202a && r <= 0x202e, r >= 0x2066 && r <= 0x2069,
		r == 0x061c, r == 0x200b, r == 0x200e, r == 0x200f, r == 0x2060, r == 0xfeff:
		return true
	}
	return false
}

// sgrLen returns the length of the SGR sequence at the start of s (ESC [
// digits and semicolons m), or 0. A sequence that conceals text is not kept.
func sgrLen(s string) int {
	if len(s) < 3 || s[0] != 0x1b || s[1] != '[' {
		return 0
	}
	for i := 2; i < len(s) && i < 2+maxSGRParams+1; i++ {
		c := s[i]
		switch {
		case c == 'm':
			if sgrConceals(s[2:i]) {
				return 0
			}
			return i + 1
		case c == ';' || (c >= '0' && c <= '9'):
		default:
			return 0
		}
	}
	return 0
}

// sgrConceals reports whether the SGR parameter list params sets conceal
// (code 8). The arguments of an extended colour (38, 48 or 58 followed by
// 5;n or 2;r;g;b) are colour values, not codes, so an 8 there is a colour.
func sgrConceals(params string) bool {
	codes := strings.Split(params, ";")
	for i := 0; i < len(codes); i++ {
		code, err := strconv.Atoi(codes[i])
		if err != nil {
			continue // empty means 0 (reset)
		}
		switch code {
		case 8:
			return true
		case 38, 48, 58:
			if i+1 < len(codes) {
				switch codes[i+1] {
				case "5":
					i += 2
				case "2":
					i += 4
				}
			}
		}
	}
	return false
}

func needsSanitize(s string, allowed string, format bool) bool {
	for i := 0; i < len(s); {
		c := s[i]
		if c >= 0x20 && c < 0x7f {
			i++
			continue
		}
		r, size := decodeRune(s[i:])
		if r < 0 || (isTerminalControl(r, format) && !strings.ContainsRune(allowed, r)) {
			return true
		}
		i += size
	}
	return false
}

func sanitize(s string, allowed string, format, keepSGR bool) string {
	if !needsSanitize(s, allowed, format) {
		return s
	}
	var b strings.Builder
	b.Grow(len(s) + 16)
	for i := 0; i < len(s); {
		if keepSGR {
			if n := sgrLen(s[i:]); n > 0 {
				b.WriteString(s[i : i+n])
				i += n
				continue
			}
		}
		r, size := decodeRune(s[i:])
		switch {
		case r < 0:
			fmt.Fprintf(&b, `\x%02x`, s[i])
		case r == '\r' && i+1 < len(s) && s[i+1] == '\n' && strings.ContainsRune(allowed, '\n'):
			// A CRLF line end returns to a line about to be left anyway, so
			// multi-line text keeps it (Windows-style pod logs, for one).
			b.WriteByte('\r')
		case isTerminalControl(r, format) && !strings.ContainsRune(allowed, r):
			switch r {
			case '\n':
				b.WriteString(`\n`)
			case '\t':
				b.WriteString(`\t`)
			default:
				fmt.Fprintf(&b, `\u%04x`, r)
			}
		default:
			b.WriteString(s[i : i+size])
		}
		i += size
	}
	return b.String()
}
