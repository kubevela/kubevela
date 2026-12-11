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
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestEditBufferIsPrivate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX permissions")
	}
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)

	buf, err := newEditBuffer("webservice", "original")
	require.NoError(t, err)
	defer func() { _ = buf.Close() }()

	dir := filepath.Dir(buf.Path)
	require.NotEqual(t, filepath.Clean(tmp), filepath.Clean(dir), "buffer must not sit directly in the shared temp dir")
	st, err := os.Stat(dir)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0700), st.Mode().Perm())
	fst, err := os.Stat(buf.Path)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0600), fst.Mode().Perm())
	got, err := os.ReadFile(buf.Path)
	require.NoError(t, err)
	require.Equal(t, "original", string(got))

	// Nothing is left in the shared temp dir after Close.
	require.NoError(t, buf.Close())
	_, err = os.Stat(dir)
	require.True(t, os.IsNotExist(err))
	entries, err := os.ReadDir(tmp)
	require.NoError(t, err)
	require.Empty(t, entries)
}

func TestEditBufferNameIsSanitised(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	buf, err := newEditBuffer("../../evil", "x")
	require.NoError(t, err)
	defer func() { _ = buf.Close() }()
	require.Equal(t, filepath.Dir(buf.Path), buf.dir)
	require.Equal(t, "evil.cue", filepath.Base(buf.Path))
}

func TestEditorCommandPassesPathAsArgument(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs sh")
	}
	t.Setenv("TMPDIR", t.TempDir())
	src := filepath.Join(t.TempDir(), "src.cue")
	require.NoError(t, os.WriteFile(src, []byte("edited"), 0600))

	buf, err := newEditBuffer("x", "original")
	require.NoError(t, err)
	defer func() { _ = buf.Close() }()
	// A path with shell metacharacters must reach the editor verbatim and never be evaluated.
	evil := filepath.Join(buf.dir, "a b $(touch pwned) `touch pwned2`.cue")
	require.NoError(t, os.Rename(buf.Path, evil))
	buf.Path = evil

	// EDITOR keeps its shell semantics (arguments, quoting): "cp <src>" edits the buffer.
	cmd := editorCommand("cp '"+src+"'", buf.Path)
	cmd.Dir = buf.dir
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	got, err := os.ReadFile(buf.Path)
	require.NoError(t, err)
	require.Equal(t, "edited", string(got))
	for _, n := range []string{"pwned", "pwned2"} {
		_, err := os.Stat(filepath.Join(buf.dir, n))
		require.True(t, os.IsNotExist(err), "path was evaluated by the shell")
	}
}
