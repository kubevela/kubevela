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

package utils

import (
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	gitssh "github.com/go-git/go-git/v5/plumbing/transport/ssh"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/ssh"

	"github.com/oam-dev/kubevela/pkg/legacy"
)

// A clone made for one definition is not served to a same-named definition in another
// namespace that presents no credentials: that one clones for itself, and fails when it cannot
// reach the repository. The first definition keeps its own cached clone.
func TestATerraformCloneIsNotSharedAcrossNamespaces(t *testing.T) {
	require.Equal(t, legacy.Audit, LegacyTerraformSharedCache, "audit by default on this release line")
	prev := LegacyTerraformSharedCache
	t.Cleanup(func() { LegacyTerraformSharedCache = prev })
	LegacyTerraformSharedCache = legacy.Off
	t.Setenv("HOME", t.TempDir())
	url := moduleRepo(t, map[string]string{"private/variables.tf": moduleVars}, nil)

	conf, err := GetTerraformConfigurationFromRemoteFor("team-a", "db", url, "private", nil)
	require.NoError(t, err)
	require.Equal(t, moduleVars, conf)

	// The repository now refuses anyone without team-a's credentials: here, it is gone.
	require.NoError(t, os.RemoveAll(strings.TrimPrefix(url, "file://")))

	_, err = GetTerraformConfigurationFromRemoteFor("team-b", "db", url, "private", nil)
	require.Error(t, err, "team-b must clone for itself, not read team-a's clone")
	require.ErrorContains(t, err, "--legacy-terraform-shared-cache=audit or on")
	require.NotContains(t, err.Error(), "team-a", "the refusal does not name another namespace's definition")

	conf, err = GetTerraformConfigurationFromRemoteFor("team-a", "db", url, "private", nil)
	require.NoError(t, err, "team-a's cached clone is unaffected")
	require.Equal(t, moduleVars, conf)
}

// With --legacy-terraform-shared-cache=audit, a definition whose own clone fails is still served
// by a same-named definition's clone of the same repository, and each use is reported.
func TestATerraformCloneIsSharedInAudit(t *testing.T) {
	prev := LegacyTerraformSharedCache
	t.Cleanup(func() { LegacyTerraformSharedCache = prev })
	LegacyTerraformSharedCache = legacy.Audit
	t.Setenv("HOME", t.TempDir())
	url := moduleRepo(t, map[string]string{"private/variables.tf": moduleVars}, nil)

	_, err := GetTerraformConfigurationFromRemoteFor("team-a", "db", url, "private", nil)
	require.NoError(t, err)
	require.NoError(t, os.RemoveAll(strings.TrimPrefix(url, "file://")))

	before := testutil.ToFloat64(legacy.Uses.WithLabelValues(FlagTerraformSharedCache))
	conf, err := GetTerraformConfigurationFromRemoteFor("team-b", "db", url, "private", nil)
	require.NoError(t, err, "team-b reads team-a's clone, as before")
	require.Equal(t, moduleVars, conf)
	require.Equal(t, before+1, testutil.ToFloat64(legacy.Uses.WithLabelValues(FlagTerraformSharedCache)), "and the use is counted")

	_, err = GetTerraformConfigurationFromRemoteFor("team-b", "other", url, "private", nil)
	require.Error(t, err, "only a clone of the same definition name is shared")
}

// With --legacy-terraform-shared-cache=off, another definition's clone is not read at all.
func TestASharedCloneIsNotReadWhenOff(t *testing.T) {
	prev, prevRead := LegacyTerraformSharedCache, readModuleConfig
	t.Cleanup(func() { LegacyTerraformSharedCache, readModuleConfig = prev, prevRead })
	t.Setenv("HOME", t.TempDir())
	url := moduleRepo(t, map[string]string{"private/variables.tf": moduleVars}, nil)
	_, err := GetTerraformConfigurationFromRemoteFor("team-a", "db", url, "private", nil)
	require.NoError(t, err)
	require.NoError(t, os.RemoveAll(strings.TrimPrefix(url, "file://")))

	LegacyTerraformSharedCache = legacy.Off
	reads := 0
	readModuleConfig = func(cachePath, remotePath string) (string, error) {
		reads++
		return prevRead(cachePath, remotePath)
	}
	_, err = GetTerraformConfigurationFromRemoteFor("team-b", "db", url, "private", nil)
	require.ErrorContains(t, err, "--legacy-terraform-shared-cache=audit or on")
	require.NotContains(t, err.Error(), "team-a", "the refusal does not name another namespace's definition")
	require.Zero(t, reads, "team-a's clone is not read")
}

// In audit, a shared clone that cannot serve the module does not stop the search: the next
// clone of the same repository is tried.
func TestTheNextSharedCloneIsTried(t *testing.T) {
	prev := LegacyTerraformSharedCache
	t.Cleanup(func() { LegacyTerraformSharedCache = prev })
	LegacyTerraformSharedCache = legacy.Audit
	home := t.TempDir()
	t.Setenv("HOME", home)
	url := moduleRepo(t, map[string]string{"private/variables.tf": moduleVars}, nil)
	for _, ns := range []string{"team-a", "team-c"} {
		_, err := GetTerraformConfigurationFromRemoteFor(ns, "db", url, "private", nil)
		require.NoError(t, err)
	}
	require.NoError(t, os.RemoveAll(strings.TrimPrefix(url, "file://")))
	prevRead := readModuleConfig
	t.Cleanup(func() { readModuleConfig = prevRead })
	teamA := filepath.Join(home, ".vela", "terraform", "team-a") + string(filepath.Separator)
	readModuleConfig = func(cachePath, remotePath string) (string, error) {
		if strings.HasPrefix(cachePath, teamA) {
			return "", errors.New("team-a's clone no longer has the module")
		}
		return prevRead(cachePath, remotePath)
	}

	conf, err := GetTerraformConfigurationFromRemoteFor("team-b", "db", url, "private", nil)
	require.NoError(t, err, "team-c's clone serves it")
	require.Equal(t, moduleVars, conf)
}

// A clone an earlier release left in ~/.vela/terraform/<name> is the old shared cache too.
func TestTheOldSharedCloneServesInAudit(t *testing.T) {
	prev := LegacyTerraformSharedCache
	t.Cleanup(func() { LegacyTerraformSharedCache = prev })
	LegacyTerraformSharedCache = legacy.Audit
	home := t.TempDir()
	t.Setenv("HOME", home)
	url := moduleRepo(t, map[string]string{"private/variables.tf": moduleVars}, nil)
	old := filepath.Join(home, ".vela", "terraform", "db")
	require.NoError(t, os.MkdirAll(filepath.Dir(old), 0o700))
	require.NoError(t, cloneTerraformModule(old, url, nil))
	recordCacheRemote(old, url)
	require.NoError(t, os.RemoveAll(strings.TrimPrefix(url, "file://")))

	conf, err := GetTerraformConfigurationFromRemoteFor("team-b", "db", url, "private", nil)
	require.NoError(t, err)
	require.Equal(t, moduleVars, conf)
}

func testSSHKey(t *testing.T) *gitssh.PublicKeys {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	signer, err := ssh.NewSignerFromKey(priv)
	require.NoError(t, err)
	return &gitssh.PublicKeys{User: "git", Signer: signer}
}

// The clone's identity covers the namespace, the name, the whole URL including userinfo, and
// the SSH key, so a request with other credentials never lands on the same clone.
func TestModuleCacheIdentity(t *testing.T) {
	key1, key2 := testSSHKey(t), testSSHKey(t)
	base := moduleCacheIdentity("team-a", "db", "https://tok@git.example/m.git", key1)
	require.Len(t, base, 32)
	require.Equal(t, base, moduleCacheIdentity("team-a", "db", "https://tok@git.example/m.git", key1), "stable")
	for name, other := range map[string]string{
		"namespace":   moduleCacheIdentity("team-b", "db", "https://tok@git.example/m.git", key1),
		"name":        moduleCacheIdentity("team-a", "db2", "https://tok@git.example/m.git", key1),
		"userinfo":    moduleCacheIdentity("team-a", "db", "https://git.example/m.git", key1),
		"ssh key":     moduleCacheIdentity("team-a", "db", "https://tok@git.example/m.git", key2),
		"no ssh key":  moduleCacheIdentity("team-a", "db", "https://tok@git.example/m.git", nil),
		"field split": moduleCacheIdentity("team-a", "dbhttps://tok@git.example/m.git", "", key1),
	} {
		require.NotEqual(t, base, other, name)
	}
	require.NotContains(t, base, "tok")
}

// Concurrent lookups of one definition never read a clone another lookup is replacing.
func TestConcurrentLookupsOfOneDefinition(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	url := moduleRepo(t, map[string]string{"variables.tf": moduleVars}, nil)
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			conf, err := GetTerraformConfigurationFromRemoteFor("team-a", "db", url, "", nil)
			if err == nil && conf != moduleVars {
				err = os.ErrInvalid
			}
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}
}
