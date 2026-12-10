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

package cli

import (
	"bufio"
	"bytes"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	pkgaddon "github.com/oam-dev/kubevela/pkg/addon"
)

func TestDependencySourceConfirmer(t *testing.T) {
	single := pkgaddon.DependencySource{Addon: "parent", Dependency: "dep-d", Version: "1.0.0", Registry: "a-other", OwnRegistry: "own"}
	shared := single
	shared.AlsoIn = []string{"b-mirror"}
	const line = "Dependency dep-d 1.0.0 of addon parent is not in registry own; it comes from registry a-other.\n"
	const ask = line + "Also in: b-mirror.\nInstall dep-d from registry a-other? (y/n)"

	cases := map[string]struct {
		source    pkgaddon.DependencySource
		input     string
		assumeYes bool
		want      bool
		out       string
	}{
		"one registry has it: printed, not asked": {source: single, want: true, out: line},
		"another has it too: asked, yes":          {source: shared, input: "y\n", want: true, out: ask},
		"another has it too: asked, no":           {source: shared, input: "n\n", want: false, out: ask},
		"no answer is a no":                       {source: shared, input: "", want: false, out: ask},
		"--yes answers":                           {source: shared, assumeYes: true, want: true, out: ask + "y\n"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			var out bytes.Buffer
			ok, err := dependencySourceConfirmer(&out, strings.NewReader(tc.input), tc.assumeYes)(tc.source)
			require.NoError(t, err)
			assert.Equal(t, tc.want, ok)
			assert.Equal(t, tc.out, out.String())
		})
	}
}

func TestDependencySourceConfirmerPrintsNoControlCharacters(t *testing.T) {
	var out bytes.Buffer
	s := pkgaddon.DependencySource{Addon: "p", Dependency: "dep\x1b[2J", Version: "1.0.0\r", Registry: "r\x07", OwnRegistry: "own", AlsoIn: []string{"m\x1b]0;x\x07"}}
	_, err := dependencySourceConfirmer(&out, strings.NewReader("n\n"), false)(s)
	require.NoError(t, err)
	for _, c := range []string{"\x1b", "\r", "\x07"} {
		assert.NotContains(t, out.String(), c)
	}
	assert.Contains(t, out.String(), "dep?[2J 1.0.0?")
}

// The own registry could not be asked: asked even when one registry has it.
func TestDependencySourceConfirmerAsksWhenTheOwnRegistryWasNotRead(t *testing.T) {
	s := pkgaddon.DependencySource{Addon: "parent", Dependency: "dep-d", Version: "1.0.0", Registry: "a-other", OwnRegistry: "own", OwnRegistryUnread: "503 Service Unavailable"}
	var out bytes.Buffer
	ok, err := dependencySourceConfirmer(&out, strings.NewReader("n\n"), false)(s)
	require.NoError(t, err)
	assert.False(t, ok)
	assert.Equal(t, "Registry own could not be asked for dependency dep-d of addon parent (503 Service Unavailable); it comes from registry a-other.\n"+
		"Install dep-d from registry a-other? (y/n)", out.String())
}

// Two prompts reading one stream each get their own line.
func TestDependencySourceConfirmerSharesABufferedReader(t *testing.T) {
	in := bufio.NewReader(strings.NewReader("y\nn\ny\n"))
	first, _ := in.ReadString('\n')
	assert.Equal(t, "y\n", first)
	s := pkgaddon.DependencySource{Dependency: "d", Registry: "a", OwnRegistry: "o", AlsoIn: []string{"b"}}
	confirm := dependencySourceConfirmer(io.Discard, in, false)
	ok, err := confirm(s)
	require.NoError(t, err)
	assert.False(t, ok, "the second line answers the second prompt")
	ok, err = confirm(s)
	require.NoError(t, err)
	assert.True(t, ok, "the third line answers the third prompt")
}

// The shared reader follows os.Stdin when it is replaced, and is kept while it
// is not.
func TestStdinReaderFollowsOsStdin(t *testing.T) {
	saved := os.Stdin
	t.Cleanup(func() { os.Stdin = saved })
	for _, answer := range []string{"y", "n"} {
		r, w, err := os.Pipe()
		require.NoError(t, err)
		_, err = w.WriteString(answer + "\n")
		require.NoError(t, err)
		require.NoError(t, w.Close())
		os.Stdin = r
		assert.Same(t, stdinReader(), stdinReader())
		line, err := stdinReader().ReadString('\n')
		require.NoError(t, err)
		assert.Equal(t, answer+"\n", line)
	}
}
