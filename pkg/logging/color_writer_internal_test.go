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

package logging

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

const srcFile = `package demo

type Server struct{}

func (s *Server) Start() {
	_ = 1
	_ = 2
}
`

// withIndex points the package index at roots and builds it, restoring the
// original afterwards. calls counts how often the roots were asked for, which
// is once per walk.
func withIndex(t *testing.T, roots ...string) *atomic.Int32 {
	t.Helper()
	var calls atomic.Int32
	old := srcIdx
	srcIdx = newSourceIndex(func() []string { calls.Add(1); return roots })
	t.Cleanup(func() { srcIdx = old })
	srcIdx.start()
	require.Eventually(t, srcIdx.ready.Load, 10*time.Second, 5*time.Millisecond)
	return &calls
}

func writeSource(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "pkg"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "pkg", "server.go"), []byte(srcFile), 0o600))
	return dir
}

// The normal case keeps working: colour, and the function name from source.
func TestColorWriterNamesFunctionsFromSource(t *testing.T) {
	withIndex(t, writeSource(t))
	var buf bytes.Buffer
	w := &colorWriter{dst: &buf}
	_, err := w.Write([]byte("I1117 12:34:56.789012    1234 server.go:6] Starting server port=8080\n"))
	require.NoError(t, err)
	out := buf.String()
	require.Contains(t, out, ansiInfo)
	require.Contains(t, out, "server.go:Server.Start:6")
	require.Contains(t, out, "Starting server")
}

// Log text cannot make the writer walk the filesystem or grow its cache: only
// files the start-up index found are ever read.
func TestColorWriterLogTextTriggersNoLookups(t *testing.T) {
	calls := withIndex(t, writeSource(t))
	var buf bytes.Buffer
	w := &colorWriter{dst: &buf}

	// A component name, logged raw, carrying many header-shaped fragments.
	var name strings.Builder
	for i := 0; i < 500; i++ {
		fmt.Fprintf(&name, "\nI1117 12:34:56.789012    1 fake%d.go:1] x", i)
	}
	_, err := w.Write([]byte("I1117 12:34:56.789012    1234 install.go:37] installing release name=" + name.String() + "\n"))
	require.NoError(t, err)
	// Headers naming files that are not Go source, or with paths, are refused.
	for _, base := range []string{"passwd", "../../etc/passwd", "a/b.go", "x.go\x00", "fake1.go"} {
		_, err = w.Write([]byte("I1117 12:34:56.789012    1 " + base + ":1] y\n"))
		require.NoError(t, err)
	}

	require.Equal(t, int32(1), calls.Load(), "the filesystem is walked once, at start-up")
	srcIdx.mu.Lock()
	cached := len(srcIdx.files)
	srcIdx.mu.Unlock()
	require.Zero(t, cached, "names the index did not find are never cached")
	// The continuation lines pass through as text.
	require.Contains(t, buf.String(), "\nI1117 12:34:56.789012    1 fake7.go:1] x\n")
}

// Only the first line of an entry is a header, even when a later line looks
// like one.
func TestColorWriterParsesOnlyFirstLineOfEntry(t *testing.T) {
	withIndex(t, writeSource(t))
	var buf bytes.Buffer
	w := &colorWriter{dst: &buf}
	_, err := w.Write([]byte("I1117 12:34:56.789012    1 a.go:1] first\nI1117 12:34:56.789012    1 server.go:6] spoofed\n"))
	require.NoError(t, err)
	lines := strings.Split(strings.TrimSuffix(buf.String(), "\n"), "\n")
	require.Len(t, lines, 2)
	require.Contains(t, lines[0], ansiInfo)
	require.Equal(t, "I1117 12:34:56.789012    1 server.go:6] spoofed", lines[1])

	// A line written in parts is still one entry's header.
	buf.Reset()
	_, _ = w.Write([]byte("I1117 12:34:56.789012    1 server.go:6] "))
	_, _ = w.Write([]byte("in parts\n"))
	require.Contains(t, buf.String(), "server.go:Server.Start:6")
}

func TestSourceRootsNeverFilesystemRoot(t *testing.T) {
	t.Setenv("VELA_SOURCE_ROOT", string(filepath.Separator)+string(os.PathListSeparator)+"/tmp/src")
	wd, err := os.Getwd()
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.Chdir(wd) })

	// The working directory of the vela-core image.
	require.NoError(t, os.Chdir(string(filepath.Separator)))
	require.Equal(t, []string{"/tmp/src"}, sourceRoots())

	// A directory that is not a Go module checkout is not searched.
	plain := t.TempDir()
	require.NoError(t, os.Chdir(plain))
	require.Equal(t, []string{"/tmp/src"}, sourceRoots())

	// A checkout is.
	require.NoError(t, os.WriteFile(filepath.Join(plain, "go.mod"), []byte("module x\n"), 0o600))
	got := sourceRoots()
	require.Len(t, got, 2)
	require.Equal(t, "/tmp/src", got[0])
}

// Large or irregular files are not parsed.
func TestSourceIndexSkipsLargeFiles(t *testing.T) {
	dir := writeSource(t)
	big := append([]byte("package demo\n\nfunc Big() {\n"), bytes.Repeat([]byte("\t_ = 1\n"), maxSourceFileSize/7+1)...)
	big = append(big, []byte("}\n")...)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "big.go"), big, 0o600))
	withIndex(t, dir)
	require.Equal(t, "", srcIdx.functionAt("big.go", 4))
	require.Equal(t, "Server.Start", srcIdx.functionAt("server.go", 6))
}
