/*
Copyright 2025 The KubeVela Authors.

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

package goloader

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// sdkTree makes root/go.mod with the given module line and a work directory
// below it, chdirs into the work directory and isolates GOPATH and the
// override variable.
func sdkTree(t *testing.T, moduleLine string) (root string) {
	t.Helper()
	root = t.TempDir()
	require.NoError(t, os.Chmod(root, 0o750)) // t.TempDir follows the umask, which may be 0
	require.NoError(t, os.WriteFile(filepath.Join(root, "go.mod"), []byte(moduleLine+"\n\ngo 1.21\n"), 0o600))
	work := filepath.Join(root, "defs", "work")
	require.NoError(t, os.MkdirAll(work, 0o750))
	t.Setenv("GOPATH", t.TempDir())
	t.Setenv(SDKDirEnv, "")
	t.Chdir(work)
	return root
}

// skipOnWindows skips tests of automatic adoption, which Windows never does.
func skipOnWindows(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("a local SDK is never adopted automatically on Windows")
	}
}

func TestFindKubeVelaRootAdoptsGenuineCheckout(t *testing.T) {
	skipOnWindows(t)
	root := sdkTree(t, "module github.com/oam-dev/kubevela")
	got, err := findKubeVelaRoot()
	require.NoError(t, err)
	assert.Equal(t, root, got)
}

func TestFindKubeVelaRootRefusesLookalikeModule(t *testing.T) {
	for _, line := range []string{
		"module github.com/oam-dev/kubevela-evil",
		"module github.com/oam-dev/kubevela/v2",
		"// module github.com/oam-dev/kubevela\nmodule example.com/other",
	} {
		sdkTree(t, line)
		got, err := findKubeVelaRoot()
		require.NoError(t, err)
		assert.Empty(t, got, "go.mod %q must not be adopted as the SDK", line)
	}
}

func TestFindKubeVelaRootRefusesWorldWritableAncestor(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("ownership and mode checks are Unix only")
	}
	root := sdkTree(t, "module github.com/oam-dev/kubevela")
	require.NoError(t, os.Chmod(root, 0o777)) //nolint:gosec // the test needs a world-writable directory
	got, err := findKubeVelaRoot()
	require.NoError(t, err)
	assert.Empty(t, got, "a directory anyone can write to is not trusted as the SDK")
}

func TestOwnedByCurrentUser(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("ownership checks are Unix only")
	}
	dir := t.TempDir()
	require.NoError(t, os.Chmod(dir, 0o700))
	assert.True(t, trustedLocalPath(dir, -1))
	require.NoError(t, os.Chmod(dir, 0o777)) //nolint:gosec // the test needs a world-writable directory
	assert.False(t, trustedLocalPath(dir, -1), "a world-writable directory is not trusted")
}

// A group-writable directory is trusted only when the group is the invoking
// user's primary group (the user-private-group convention behind umask 002);
// any other group's members could tamper with the SDK.
func TestGroupWritableSDKPath(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("ownership and mode checks are Unix only")
	}
	dir := t.TempDir()
	require.NoError(t, os.Chmod(dir, 0o770))
	require.NoError(t, os.Chown(dir, -1, os.Getgid()))
	assert.True(t, trustedLocalPath(dir, -1), "group-writable by the user's own primary group")

	other := -1
	groups, _ := os.Getgroups()
	for _, g := range groups {
		if g != os.Getgid() {
			other = g
			break
		}
	}
	if other < 0 {
		// TestModeTrusted covers the foreign-group rule without a real group.
		t.Skip("the test user belongs to no supplementary group")
	}
	require.NoError(t, os.Chown(dir, -1, other))
	assert.False(t, trustedLocalPath(dir, -1), "group-writable by another group")
	require.NoError(t, os.Chmod(dir, 0o750))
	assert.True(t, trustedLocalPath(dir, -1), "another group that can only read")
}

// The mode rule itself, for any group: TestGroupWritableSDKPath can only
// exercise a foreign group when the test user has a supplementary group,
// which many CI containers lack.
func TestModeTrusted(t *testing.T) {
	const primary, other = 1000, 2000
	for _, c := range []struct {
		perm os.FileMode
		gid  int
		want bool
	}{
		{0o755, other, true},
		{0o750, other, true},
		{0o775, primary, true},
		{0o775, other, false},
		{0o770, other, false},
		{0o757, primary, false},
		{0o777, primary, false},
	} {
		assert.Equal(t, c.want, modeTrusted(c.perm, c.gid, primary), "%o gid %d", c.perm, c.gid)
	}
}

// A checkout bind-mounted into a container (or checked out by a CI runner and
// used by a root container) is owned by a uid other than the one running vela,
// the same uid that owns the directory vela runs in. That owner, the invoking
// user and root are trusted; any other account (one that could plant a decoy
// SDK in a shared ancestor) is not.
func TestOwnerTrusted(t *testing.T) {
	const me, cwdOwner, attacker = 1000, 501, 1001
	assert.True(t, ownerTrusted(me, me, -1), "the invoking user")
	assert.True(t, ownerTrusted(0, me, -1), "root, who can write anywhere anyway")
	assert.True(t, ownerTrusted(cwdOwner, me, cwdOwner), "the owner of the working directory (bind mounts, CI checkouts)")
	assert.False(t, ownerTrusted(attacker, me, cwdOwner), "another account")
	assert.False(t, ownerTrusted(attacker, me, -1), "another account, working directory owner unknown")
}

func TestFindKubeVelaRootGopathFallback(t *testing.T) {
	skipOnWindows(t)
	sdkTree(t, "module example.com/unrelated")
	gopath := t.TempDir()
	t.Setenv("GOPATH", gopath)
	sdk := filepath.Join(gopath, "src", "github.com", "oam-dev", "kubevela")
	require.NoError(t, os.MkdirAll(sdk, 0o750))

	got, err := findKubeVelaRoot()
	require.NoError(t, err)
	assert.Empty(t, got, "a GOPATH directory without the kubevela go.mod is not adopted")

	require.NoError(t, os.WriteFile(filepath.Join(sdk, "go.mod"), []byte("module github.com/oam-dev/kubevela\n"), 0o600))
	got, err = findKubeVelaRoot()
	require.NoError(t, err)
	assert.Equal(t, sdk, got)

	// A genuine checkout at the relative GOPATH below the working directory,
	// so only the absolute-path guard keeps it from being adopted.
	rel := filepath.Join("relative", "gopath", "src", "github.com", "oam-dev", "kubevela")
	require.NoError(t, os.MkdirAll(rel, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(rel, "go.mod"), []byte("module github.com/oam-dev/kubevela\n"), 0o600))
	t.Setenv("GOPATH", "relative/gopath")
	t.Setenv("HOME", "")
	got, err = findKubeVelaRoot()
	require.NoError(t, err)
	assert.Empty(t, got, "a relative GOPATH is never resolved against the working directory")
}

func TestFindKubeVelaRootOverride(t *testing.T) {
	sdkTree(t, "module github.com/oam-dev/kubevela")
	override := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(override, "go.mod"), []byte("module github.com/oam-dev/kubevela\n"), 0o600))
	t.Setenv(SDKDirEnv, override)
	got, err := findKubeVelaRoot()
	require.NoError(t, err)
	assert.Equal(t, override, got, "the explicit override wins over the ancestor walk")

	bad := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(bad, "go.mod"), []byte("module example.com/other\n"), 0o600))
	t.Setenv(SDKDirEnv, bad)
	_, err = findKubeVelaRoot()
	assert.ErrorContains(t, err, SDKDirEnv)

	t.Setenv(SDKDirEnv, "relative/dir")
	_, err = findKubeVelaRoot()
	assert.ErrorContains(t, err, "absolute")
}
