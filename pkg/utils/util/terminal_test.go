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
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// hasRawControl reports whether s still holds a byte or rune a terminal could
// act on: a C0 control other than allowed, DEL, a C1 control, an invalid UTF-8
// byte (0x9b alone is CSI on 8-bit terminals), or a bidi/invisible format char.
func hasRawControl(s string, allowed string) bool {
	for i := 0; i < len(s); {
		r, size := decodeRune(s[i:])
		if r < 0 || (isTerminalControl(r, true) && !strings.ContainsRune(allowed, r)) {
			return true
		}
		i += size
	}
	return false
}

func TestSanitizeTerminal(t *testing.T) {
	cases := map[string]struct {
		in, want string
	}{
		"plain":           {"healthy", "healthy"},
		"unicode kept":    {"héllo ✅ 世界", "héllo ✅ 世界"},
		"newline and tab": {"a\n\tb", "a\n\tb"},
		"esc csi":         {"ok\x1b[2K\x1b[1Ahealthy", `ok\u001b[2K\u001b[1Ahealthy`},
		"carriage return": {"bad\rgood", `bad\u000dgood`},
		"crlf line end":   {"one\r\ntwo\r", "one\r\ntwo\\u000d"},
		"osc title bel":   {"\x1b]0;pwned\x07", `\u001b]0;pwned\u0007`},
		"backspace":       {"abc\b\b", `abc\u0008\u0008`},
		"del":             {"a\x7fb", `a\u007fb`},
		"c1 csi rune":     {"a\u009b2Jb", `a\u009b2Jb`},
		"raw 0x9b byte":   {"a\x9b2Jb", `a\x9b2Jb`},
		"bidi override":   {"abc\u202edcba", `abc\u202edcba`},
		"zero width":      {"a\u200bb", `a\u200bb`},
		"arabic mark":     {"a\u061cb", `a\u061cb`},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := SanitizeTerminal(tc.in)
			assert.Equal(t, tc.want, got)
			assert.False(t, hasRawControl(strings.ReplaceAll(got, "\r\n", "\n"), "\n\t"), "raw control left in %q", got)
		})
	}
}

func TestSanitizeTerminalLine(t *testing.T) {
	assert.Equal(t, "web", SanitizeTerminalLine("web"))
	// A newline in a table cell would print a fake row.
	got := SanitizeTerminalLine("web\nfake  row\thealthy\x1b[8m")
	assert.Equal(t, `web\nfake  row\thealthy\u001b[8m`, got)
	assert.False(t, hasRawControl(got, ""))
}

func TestSanitizeTerminalKeepSGR(t *testing.T) {
	green := "\x1b[32mhealthy\x1b[0m"
	assert.Equal(t, green, SanitizeTerminalKeepSGR(green), "the CLI's own colours must survive")
	assert.Equal(t, "\x1b[1;38;5;196mX\x1b[m", SanitizeTerminalKeepSGR("\x1b[1;38;5;196mX\x1b[m"))
	// Anything that moves the cursor, erases, sets titles or uses the clipboard is escaped.
	assert.Equal(t, `\u001b[1A\u001b[2K`, SanitizeTerminalKeepSGR("\x1b[1A\x1b[2K"))
	assert.Equal(t, `\u001b]52;c;aGk=\u0007`, SanitizeTerminalKeepSGR("\x1b]52;c;aGk=\x07"))
	assert.Equal(t, `a\u000db`, SanitizeTerminalKeepSGR("a\rb"))
	assert.Equal(t, "a\n\tb", SanitizeTerminalKeepSGR("a\n\tb"))
	// Conceal hides what follows, so pod log text cannot use it; 8 as a
	// 256-colour or RGB argument is only a colour and stays.
	assert.Equal(t, `\u001b[8mhidden`, SanitizeTerminalKeepSGR("\x1b[8mhidden"))
	assert.Equal(t, `\u001b[0;8m`, SanitizeTerminalKeepSGR("\x1b[0;8m"))
	assert.Equal(t, `\u001b[08m`, SanitizeTerminalKeepSGR("\x1b[08m"))
	assert.Equal(t, "\x1b[38;5;8mgrey\x1b[0m", SanitizeTerminalKeepSGR("\x1b[38;5;8mgrey\x1b[0m"))
	assert.Equal(t, "\x1b[48;2;8;8;8mX", SanitizeTerminalKeepSGR("\x1b[48;2;8;8;8mX"))
	assert.Equal(t, "\x1b[1;4;32;28mX", SanitizeTerminalKeepSGR("\x1b[1;4;32;28mX"))
	// An overlong parameter list is not a colour the CLI writes.
	long := "\x1b[" + strings.Repeat("1;", 40) + "m"
	assert.True(t, strings.HasPrefix(SanitizeTerminalKeepSGR(long), `\u001b[`))
}

// The output layer escapes the way JSON does, so JSON printed through it
// decodes to the same value.
func TestSanitizeTerminalKeepSGRJSONEquivalent(t *testing.T) {
	in := map[string]string{"msg": "a\u007fb\u0085c\u009bd"}
	b, err := json.Marshal(in)
	require.NoError(t, err)
	out := SanitizeTerminalKeepSGR(string(b))
	assert.False(t, hasRawControl(out, "\n\t"))
	assert.Equal(t, `{"msg":"a\u007fb\u0085c\u009bd"}`, out)
	var back map[string]string
	require.NoError(t, json.Unmarshal([]byte(out), &back))
	assert.Equal(t, in, back)
}

func TestIOStreamsNeutraliseControls(t *testing.T) {
	io, buf := NewTestIOStreams()
	io.Info("comp\x1b[2J", "\x1b[31mred\x1b[0m")
	io.Infof("step %s\n", "s\x1b]0;t\x07")
	io.Infonln("x\ry")
	io.Error("e\x1b[1A")
	io.Errorf("f%s\n", "\x9b")
	out := buf.String()
	assert.Contains(t, out, `comp\u001b[2J`)
	assert.Contains(t, out, "\x1b[31mred\x1b[0m")
	assert.Contains(t, out, `step s\u001b]0;t\u0007`)
	assert.Contains(t, out, `x\u000dy`)
	assert.Contains(t, out, `e\u001b[1A`)
	assert.Contains(t, out, `f\x9b`)
}

type phase string

type stringer struct{ s string }

func (x stringer) String() string { return x.s }

func TestSanitizeTerminalArgs(t *testing.T) {
	esc := "\x1b[2K"
	got := SanitizeTerminalArgs("s"+esc, errors.New("e"+esc), stringer{"st" + esc}, phase("p"+esc), 42, nil, true)
	assert.Equal(t, []interface{}{`s\u001b[2K`, `e\u001b[2K`, `st\u001b[2K`, `p\u001b[2K`, 42, nil, true}, got)
	// A table cell cannot add a row.
	assert.Equal(t, []interface{}{`a\nb`}, SanitizeTerminalArgs("a\nb"))
}
