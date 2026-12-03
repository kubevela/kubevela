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

package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/oam-dev/kubevela/pkg/crate"
	"github.com/oam-dev/kubevela/pkg/registry/component"
	"github.com/oam-dev/kubevela/pkg/registry/component/gittest"
)

// gitCrateFiles is crate s3 at version, and module s3-defs, under crates/.
func gitCrateFiles(version string) map[string]string {
	return map[string]string{
		"crates/s3/_crate.cue":                 "crate: \"s3\"\nversion: \"" + version + "\"\n",
		"crates/s3/v1/_version.cue":            "apiVersion: \"v1\"\n",
		"crates/s3/v1/definitions/bucket.yaml": "apiVersion: core.oam.dev/v1beta1\nkind: ComponentDefinition\nmetadata:\n  name: bucket\n",
		"crates/s3-defs/module.yaml":           "metadata:\n  name: s3-defs\n",
		"crates/s3-defs/definitions/web.yaml":  "apiVersion: core.oam.dev/v1beta1\nkind: ComponentDefinition\nmetadata:\n  name: web\n",
	}
}

// gitFixture serves one repository as crate registry "team" and returns a
// Service reading it for real.
func gitFixture(t *testing.T) (*gittest.Server, *gittest.Repo, *Service) {
	t.Helper()
	t.Cleanup(ResetCrateCache)
	srv := gittest.NewServer()
	t.Cleanup(srv.Close)
	repo := srv.Repo("crates")
	reg := component.Registry{Name: "team", Git: &component.GitAddonSource{URL: srv.RepoURL("crates"), Path: "crates"}}
	return srv, repo, NewService(fakeStore{regs: []component.Registry{reg}})
}

func TestFetchCrateFromAGitRegistry(t *testing.T) {
	srv, repo, s := gitFixture(t)
	commit := repo.Commit(gitCrateFiles("1.0.0"))
	repo.Tag("s3-1.0.0", commit, false)

	for i := 0; i < 2; i++ {
		parsed, err := s.FetchCrate(context.Background(), "team", "s3", "1.0.0")
		require.NoError(t, err)
		assert.Equal(t, "1.0.0", parsed.Version)
		assert.Contains(t, parsed.Lines, "v1")
		assert.Equal(t, &crate.Source{Name: "s3", Version: "1.0.0", Registry: "team", Revision: commit}, parsed.Origin)
	}
	assert.Equal(t, 1, srv.Uploads, "an unchanged tag is cached by its commit and not fetched again")

	moved := repo.Commit(map[string]string{"crates/s3/v1/definitions/queue.yaml": "apiVersion: core.oam.dev/v1beta1\nkind: ComponentDefinition\nmetadata:\n  name: queue\n"})
	repo.Tag("s3-1.0.0", moved, false)
	parsed, err := s.FetchCrate(context.Background(), "team", "s3", "1.0.0")
	require.NoError(t, err)
	assert.Equal(t, moved, parsed.Origin.Revision)
	assert.Len(t, parsed.Lines["v1"].Definitions, 2, "a moved tag is read again")
	assert.Equal(t, 2, srv.Uploads)
}

func TestFetchCrateFromAGitRegistryByRange(t *testing.T) {
	_, repo, s := gitFixture(t)
	for _, v := range []string{"1.0.0", "1.0.3", "1.1.0"} {
		repo.Tag("s3-"+v, repo.Commit(gitCrateFiles(v)), false)
	}

	parsed, err := s.FetchCrate(context.Background(), "team", "s3", "~1.0.0")
	require.NoError(t, err)
	assert.Equal(t, "1.0.3", parsed.Version)
	assert.Equal(t, "~1.0.0", parsed.Origin.Range)

	parsed, err = s.FetchCrate(context.Background(), "team", "s3", "")
	require.NoError(t, err)
	assert.Equal(t, "1.1.0", parsed.Version, "no version is the highest tagged")

	_, err = s.FetchCrate(context.Background(), "team", "s3", "~2.0.0")
	require.ErrorContains(t, err, "1.0.0, 1.0.3, 1.1.0")
}

func TestFetchCrateFromAGitRegistryThatDoesNotHaveIt(t *testing.T) {
	_, repo, s := gitFixture(t)
	repo.Tag("s3-1.0.0", repo.Commit(gitCrateFiles("1.0.0")), false)

	_, err := s.FetchCrate(context.Background(), "team", "s3", "1.0.1")
	require.ErrorIs(t, err, crate.ErrCrateNotFound)
	assert.Contains(t, err.Error(), "s3-1.0.1")
}

func TestFetchModuleFromAGitRegistry(t *testing.T) {
	_, repo, s := gitFixture(t)
	commit := repo.Commit(gitCrateFiles("1.0.0"))
	repo.Tag("s3-defs-2.0.0", commit, false)
	repo.Tag("s3-defs-2.0.1", commit, false)

	m, err := s.FetchModule(context.Background(), "team", "s3-defs", "^2.0.0")
	require.NoError(t, err)
	assert.Equal(t, "2.0.1", m.Version)
	assert.Equal(t, commit, m.Revision)
	require.Len(t, m.Definitions, 1)
}
