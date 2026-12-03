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

package component

import (
	"context"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/oam-dev/kubevela/pkg/registry/component/gittest"
)

func crateFiles(name, version string) map[string]string {
	return map[string]string{
		"crates/" + name + "/_crate.cue":                 "crate: \"" + name + "\"\nversion: \"" + version + "\"\n",
		"crates/" + name + "/v1/_version.cue":            "apiVersion: \"v1\"\n",
		"crates/" + name + "/v1/definitions/bucket.yaml": "kind: ComponentDefinition\n",
		"crates/" + name + "-defs/module.yaml":           "metadata:\n  name: " + name + "-defs\n",
		"crates/" + name + "-defs/definitions/web.yaml":  "kind: ComponentDefinition\n",
		"README.md": "a crate registry\n",
	}
}

func TestGitPackageTags(t *testing.T) {
	perPackage := &GitAddonSource{URL: "https://example.com/r.git"}
	assert.Equal(t, "s3-1.2.0", perPackage.PackageTag("s3", "1.2.0"))
	oneCrate := &GitAddonSource{URL: "https://example.com/r.git", TagFormat: GitTagVersion}
	assert.Equal(t, "v1.2.0", oneCrate.PackageTag("s3", "1.2.0"))
}

func TestListGitPackageVersions(t *testing.T) {
	srv := gittest.NewServer()
	defer srv.Close()
	repo := srv.Repo("crates")
	c := repo.Commit(crateFiles("s3", "1.0.0"))
	repo.Tag("s3-1.0.0", c, false)
	repo.Tag("s3-1.2.0", c, true)
	repo.Tag("s3-defs-9.0.0", c, false)
	repo.Tag("s3-latest", c, false)
	repo.Tag("v3.0.0", c, false)

	versions, err := ListGitPackageVersions(context.Background(), &GitAddonSource{URL: srv.RepoURL("crates")}, "s3")
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"1.0.0", "1.2.0"}, versions, "another package's tags and non-versions are not this package's versions")

	versions, err = ListGitPackageVersions(context.Background(), &GitAddonSource{URL: srv.RepoURL("crates"), TagFormat: GitTagVersion}, "s3")
	require.NoError(t, err)
	assert.Equal(t, []string{"3.0.0"}, versions)
}

func TestFetchGitPackageReadsTheDirectoryAtTheTag(t *testing.T) {
	srv := gittest.NewServer()
	defer srv.Close()
	repo := srv.Repo("crates")
	first := repo.Commit(crateFiles("s3", "1.0.0"))
	repo.Tag("s3-1.0.0", first, true)
	second := repo.Commit(crateFiles("s3", "1.1.0"))
	repo.Tag("s3-1.1.0", second, false)
	src := &GitAddonSource{URL: srv.RepoURL("crates"), Path: "crates"}

	commit, err := GitPackageCommit(context.Background(), src, "s3", "1.0.0")
	require.NoError(t, err)
	assert.NotEmpty(t, commit)

	files, err := FetchGitPackage(context.Background(), src, "s3", "1.0.0", commit)
	require.NoError(t, err)
	assert.Equal(t, []string{"_crate.cue", "v1/_version.cue", "v1/definitions/bucket.yaml"}, sortedKeys(files))
	assert.Contains(t, string(files["_crate.cue"]), `version: "1.0.0"`)

	files, err = FetchGitPackage(context.Background(), src, "s3-defs", "1.1.0", "")
	require.ErrorContains(t, err, `s3-defs-1.1.0`, "a module is tagged under its own name")
	assert.Nil(t, files)

	_, err = FetchGitPackage(context.Background(), src, "s3", "1.1.0", first)
	require.ErrorContains(t, err, "moved", "a tag that no longer names the commit that was checked is not read")

	_, err = FetchGitPackage(context.Background(), &GitAddonSource{URL: src.URL, Path: "elsewhere"}, "s3", "1.1.0", "")
	require.ErrorIs(t, err, ErrPackageNotExist)
}

// With v{version}, the repository's own directory for the package wins; a
// one-crate repository without one keeps the crate at the path itself.
func TestFetchGitPackageAtTheRootOfAOneCrateRepository(t *testing.T) {
	srv := gittest.NewServer()
	defer srv.Close()
	repo := srv.Repo("kit")
	root := repo.Commit(map[string]string{
		"_crate.cue":                 "crate: \"kit\"\nversion: \"1.0.0\"\n",
		"v1/_version.cue":            "apiVersion: \"v1\"\n",
		"v1/definitions/bucket.yaml": "kind: ComponentDefinition\n",
	})
	repo.Tag("v1.0.0", root, false)
	src := &GitAddonSource{URL: srv.RepoURL("kit"), TagFormat: GitTagVersion}

	files, err := FetchGitPackage(context.Background(), src, "kit", "1.0.0", "")
	require.NoError(t, err)
	assert.Equal(t, []string{"_crate.cue", "v1/_version.cue", "v1/definitions/bucket.yaml"}, sortedKeys(files))

	named := repo.Commit(map[string]string{
		"kit/_crate.cue": "crate: \"kit\"\nversion: \"1.1.0\"\n",
	})
	repo.Tag("v1.1.0", named, false)
	files, err = FetchGitPackage(context.Background(), src, "kit", "1.1.0", "")
	require.NoError(t, err)
	assert.Equal(t, []string{"_crate.cue"}, sortedKeys(files), "<path>/<name> wins over the path itself")
	assert.Contains(t, string(files["_crate.cue"]), `version: "1.1.0"`)

	nested := srv.Repo("nested")
	c := nested.Commit(map[string]string{"crates/_crate.cue": "crate: \"kit\"\nversion: \"2.0.0\"\n", "README.md": "x\n"})
	nested.Tag("v2.0.0", c, false)
	files, err = FetchGitPackage(context.Background(), &GitAddonSource{URL: srv.RepoURL("nested"), Path: "crates", TagFormat: GitTagVersion}, "kit", "2.0.0", "")
	require.NoError(t, err)
	assert.Equal(t, []string{"_crate.cue"}, sortedKeys(files), "the fallback is --path, not the repository root")

	nested.Tag("kit-2.0.0", c, false)
	_, err = FetchGitPackage(context.Background(), &GitAddonSource{URL: srv.RepoURL("nested"), Path: "crates"}, "kit", "2.0.0", "")
	require.ErrorIs(t, err, ErrPackageNotExist, "{name}-{version} has no fallback: its tag names one package of many")
}

func TestFetchGitPackageRefusesWhatItCannotRead(t *testing.T) {
	srv := gittest.NewServer()
	defer srv.Close()
	repo := srv.Repo("crates")
	files := crateFiles("s3", "1.0.0")
	files["crates/s3/v1/definitions/big.yaml"] = "version https://git-lfs.github.com/spec/v1\noid sha256:abc\nsize 12\n"
	c := repo.Commit(files)
	repo.Tag("s3-1.0.0", c, false)
	src := &GitAddonSource{URL: srv.RepoURL("crates"), Path: "crates"}

	_, err := FetchGitPackage(context.Background(), src, "s3", "1.0.0", "")
	require.ErrorContains(t, err, "Git LFS")

	repo.Commit(map[string]string{"crates/s3/v1/definitions/big.yaml": "", "crates/s3/v1/definitions/huge.yaml": strings.Repeat("x", 4096)})
	c = repo.Commit(nil)
	repo.Tag("s3-1.0.1", c, false)
	defer setMaxGitFetchBytesForTest(1024)()
	_, err = FetchGitPackage(context.Background(), src, "s3", "1.0.1", "")
	require.ErrorIs(t, err, ErrGitPackageTooLarge)
}

func TestGitRegistryTokenIsSent(t *testing.T) {
	srv := gittest.NewServer()
	defer srv.Close()
	srv.Token = "s3cret"
	repo := srv.Repo("crates")
	repo.Tag("s3-1.0.0", repo.Commit(crateFiles("s3", "1.0.0")), false)

	_, err := ListGitPackageVersions(context.Background(), &GitAddonSource{URL: srv.RepoURL("crates")}, "s3")
	require.Error(t, err)
	versions, err := ListGitPackageVersions(context.Background(), &GitAddonSource{URL: srv.RepoURL("crates"), Token: "s3cret"}, "s3")
	require.NoError(t, err)
	assert.Equal(t, []string{"1.0.0"}, versions)
}

func TestCheckGitRegistryURL(t *testing.T) {
	assert.NoError(t, CheckGitRegistryURL("https://github.com/org/crates.git", true))
	assert.NoError(t, CheckGitRegistryURL("http://git.vela-system.svc/crates.git", false))
	assert.ErrorContains(t, CheckGitRegistryURL("http://git.example.com/crates.git", true), "https")
	assert.ErrorContains(t, CheckGitRegistryURL("git@github.com:org/crates.git", false), "https")
	assert.ErrorContains(t, CheckGitRegistryURL("file:///srv/crates", false), "https")
	assert.ErrorContains(t, CheckGitRegistryURL("https://", false), "host")
}

func sortedKeys(m map[string][]byte) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// A credential written into a registry URL stays out of the errors that name it.
func TestGitPackageErrorsLeaveOutURLCredentials(t *testing.T) {
	g := &GitAddonSource{URL: "https://git:s3cret@127.0.0.1:1/team.git"}
	_, err := ListGitPackageVersions(context.Background(), g, "kit")
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "s3cret")
	assert.Contains(t, err.Error(), "https://127.0.0.1:1/team.git")
	_, err = FetchGitPackage(context.Background(), g, "kit", "1.0.0", "")
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "s3cret")
}
