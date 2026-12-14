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

	"github.com/oam-dev/kubevela/pkg/utils/system"
)

func TestStoreReposKeepsTokenPrivate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX permissions")
	}
	home := t.TempDir()
	t.Setenv(system.VelaHomeEnv, home)
	centers := filepath.Join(home, "centers")
	homeBefore, err := os.Stat(home)
	require.NoError(t, err)

	// Fresh install: no centers directory yet.
	require.NoError(t, StoreRepos([]RegistryConfig{{Name: "r", URL: "https://github.com/o/r", Token: "secret"}}))
	cfg := filepath.Join(centers, "config.yaml")
	st, err := os.Stat(cfg)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0600), st.Mode().Perm())
	dst, err := os.Stat(centers)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0700), dst.Mode().Perm())

	// Existing install from an older vela: 0755 directory, 0644 file.
	require.NoError(t, os.Chmod(centers, 0755))
	require.NoError(t, os.Chmod(cfg, 0644))
	require.NoError(t, StoreRepos([]RegistryConfig{{Name: "r", URL: "https://github.com/o/r", Token: "secret2"}}))
	st, err = os.Stat(cfg)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0600), st.Mode().Perm())
	dst, err = os.Stat(centers)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0700), dst.Mode().Perm())

	repos, err := ListRegistryConfig()
	require.NoError(t, err)
	require.Equal(t, "secret2", repos[0].Token)

	// The VELA_HOME root itself is left alone.
	hst, err := os.Stat(home)
	require.NoError(t, err)
	require.Equal(t, homeBefore.Mode().Perm(), hst.Mode().Perm())
}

// A config written by an older vela is made private when vela reads it, not
// only when a registry is next changed.
func TestListRegistryConfigTightensExistingConfig(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX permissions")
	}
	home := t.TempDir()
	t.Setenv(system.VelaHomeEnv, home)
	centers := filepath.Join(home, "centers")
	require.NoError(t, os.MkdirAll(centers, 0755))
	require.NoError(t, os.Chmod(centers, 0755))
	cfg := filepath.Join(centers, "config.yaml")
	require.NoError(t, os.WriteFile(cfg, []byte("- name: r\n  url: https://github.com/o/r\n  token: secret\n"), 0600))
	require.NoError(t, os.Chmod(cfg, 0644))

	repos, err := ListRegistryConfig()
	require.NoError(t, err)
	require.Equal(t, "secret", repos[0].Token)
	st, err := os.Stat(cfg)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0600), st.Mode().Perm())
	dst, err := os.Stat(centers)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0700), dst.Mode().Perm())
}

// Reading never chmods through a symlink planted at the config path.
func TestListRegistryConfigLeavesSymlinkTargetAlone(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks")
	}
	home := t.TempDir()
	t.Setenv(system.VelaHomeEnv, home)
	centers := filepath.Join(home, "centers")
	require.NoError(t, os.MkdirAll(centers, 0700))
	target := filepath.Join(t.TempDir(), "elsewhere.yaml")
	require.NoError(t, os.WriteFile(target, []byte("- name: r\n  url: u\n"), 0600))
	require.NoError(t, os.Chmod(target, 0644))
	require.NoError(t, os.Symlink(target, filepath.Join(centers, "config.yaml")))

	_, err := ListRegistryConfig()
	require.NoError(t, err)
	st, err := os.Stat(target)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0644), st.Mode().Perm())
}

func TestStoreReposReplacesPlantedSymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks")
	}
	home := t.TempDir()
	t.Setenv(system.VelaHomeEnv, home)
	centers := filepath.Join(home, "centers")
	require.NoError(t, os.MkdirAll(centers, 0755))
	target := filepath.Join(t.TempDir(), "elsewhere")
	require.NoError(t, os.WriteFile(target, []byte("x"), 0644))
	require.NoError(t, os.Symlink(target, filepath.Join(centers, "config.yaml")))

	require.NoError(t, StoreRepos([]RegistryConfig{{Name: "r", URL: "u", Token: "secret"}}))
	got, err := os.ReadFile(target)
	require.NoError(t, err)
	require.Equal(t, "x", string(got), "the token must not be written through a symlink")
	fi, err := os.Lstat(filepath.Join(centers, "config.yaml"))
	require.NoError(t, err)
	require.True(t, fi.Mode().IsRegular())
}
