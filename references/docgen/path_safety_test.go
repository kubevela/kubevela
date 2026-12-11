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

package docgen

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/oam-dev/kubevela/apis/types"
)

func TestCapabilityFromDefinitionRevisionChecksEmbeddedName(t *testing.T) {
	rev := newTraitRevision("default", "mytrait", "1.0.0", "p", 1)
	c, err := capabilityFromDefinitionRevision(*rev, "mytrait", nil)
	require.NoError(t, err)
	require.Equal(t, "mytrait", c.Name)

	for _, bad := range []string{"../../../tmp/evil", "other", "a/b", ".."} {
		rev.Spec.TraitDefinition.Name = bad
		_, err = capabilityFromDefinitionRevision(*rev, "mytrait", nil)
		require.Error(t, err, bad)
	}

	// A crate reference matches the installed name it canonicalises to, as
	// the revision search does.
	crateRev := newTraitRevision("default", "kit-v1-web", "1.0.0", "p", 1)
	c, err = capabilityFromDefinitionRevision(*crateRev, "kit/v1/web", nil)
	require.NoError(t, err)
	require.Equal(t, "kit-v1-web", c.Name)
	crateRev.Spec.TraitDefinition.Name = "other"
	_, err = capabilityFromDefinitionRevision(*crateRev, "kit/v1/web", nil)
	require.Error(t, err)

	// An embedded definition with no name takes the name the lookup used.
	rev.Spec.TraitDefinition.Name = ""
	c, err = capabilityFromDefinitionRevision(*rev, "mytrait", nil)
	require.NoError(t, err)
	require.Equal(t, "mytrait", c.Name)
}

func TestMarkdownFilePath(t *testing.T) {
	dir := t.TempDir()
	p, err := markdownFilePath(dir, "webservice")
	require.NoError(t, err)
	require.Equal(t, filepath.Join(dir, "webservice.md"), p)
	p, err = markdownFilePath(dir+"/", "my.def")
	require.NoError(t, err)
	require.Equal(t, filepath.Join(dir, "my.def.md"), p)
	for _, bad := range []string{"", ".", "..", "../x", "a/b", `a\b`, "/etc/passwd", "../../.claude/CLAUDE"} {
		_, err := markdownFilePath(dir, bad)
		require.Error(t, err, bad)
	}
}

func TestCreateMarkdownRefusesNamesOutsideDir(t *testing.T) {
	root := t.TempDir()
	out := filepath.Join(root, "out")
	ref := &MarkdownReference{}
	ref.I18N = &En
	caps := []types.Capability{{
		Name:        "../escaped",
		Type:        types.TypeTrait,
		Category:    types.CUECategory,
		CueTemplate: "parameter: {\n\treplicas: int\n}\n",
	}}
	err := ref.CreateMarkdown(context.Background(), caps, out, false)
	require.Error(t, err)
	_, statErr := os.Stat(filepath.Join(root, "escaped.md"))
	require.True(t, os.IsNotExist(statErr), "file written outside the output directory")
}

// A symlink planted at <name>.md is replaced, not written through.
func TestCreateMarkdownReplacesPlantedSymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks")
	}
	out := t.TempDir()
	target := filepath.Join(t.TempDir(), "victim")
	require.NoError(t, os.WriteFile(target, []byte("keep"), 0600))
	require.NoError(t, os.Symlink(target, filepath.Join(out, "mytrait.md")))
	ref := &MarkdownReference{}
	ref.I18N = &En
	caps := []types.Capability{{
		Name:        "mytrait",
		Type:        types.TypeTrait,
		Category:    types.CUECategory,
		CueTemplate: "parameter: {\n\treplicas: int\n}\n",
	}}
	require.NoError(t, ref.CreateMarkdown(context.Background(), caps, out, false))
	got, err := os.ReadFile(target)
	require.NoError(t, err)
	require.Equal(t, "keep", string(got), "the doc must not be written through a symlink")
	fi, err := os.Lstat(filepath.Join(out, "mytrait.md"))
	require.NoError(t, err)
	require.True(t, fi.Mode().IsRegular())
	doc, err := os.ReadFile(filepath.Join(out, "mytrait.md"))
	require.NoError(t, err)
	require.Contains(t, string(doc), "replicas")
}

// Rewriting an existing doc keeps its mode.
func TestWriteFileReplacingKeepsMode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX permissions")
	}
	p := filepath.Join(t.TempDir(), "a.md")
	require.NoError(t, os.WriteFile(p, []byte("old"), 0600))
	require.NoError(t, os.Chmod(p, 0644))
	require.NoError(t, writeFileReplacing(p, "new"))
	fi, err := os.Stat(p)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0644), fi.Mode().Perm())
	got, err := os.ReadFile(p)
	require.NoError(t, err)
	require.Equal(t, "new", string(got))

	q := filepath.Join(filepath.Dir(p), "b.md")
	require.NoError(t, writeFileReplacing(q, "fresh"))
	fi, err = os.Stat(q)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0600), fi.Mode().Perm())
}

// A read-only doc is not overwritten, as the earlier in-place write refused
// it too.
func TestWriteFileReplacingRefusesReadOnlyFile(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("POSIX permissions, non-root")
	}
	p := filepath.Join(t.TempDir(), "ro.md")
	require.NoError(t, os.WriteFile(p, []byte("keep"), 0444))
	err := writeFileReplacing(p, "new")
	require.ErrorIs(t, err, fs.ErrPermission)
	got, rerr := os.ReadFile(p)
	require.NoError(t, rerr)
	require.Equal(t, "keep", string(got))
}
