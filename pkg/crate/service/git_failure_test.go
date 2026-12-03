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
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/oam-dev/kubevela/pkg/crate"
	"github.com/oam-dev/kubevela/pkg/crate/service/api"
)

// gitRenderer renders through a Service reading the git fixture for real.
func gitRenderer(s *Service) *rendererImpl {
	return &rendererImpl{clusterFn: hubCluster, fetchFn: s.FetchCrate, fetchModuleFn: s.FetchModule}
}

func TestRenderCrateFailsWhenTheGitTagIsMissing(t *testing.T) {
	_, repo, s := gitFixture(t)
	repo.Tag("s3-1.0.0", repo.Commit(gitCrateFiles("1.0.0")), false)

	res, err := gitRenderer(s).RenderCrate(context.Background(), api.CrateRequest{Registry: "team", Crate: "s3", Version: "1.0.1"})
	require.ErrorIs(t, err, crate.ErrCrateNotFound)
	assert.Nil(t, res, "a failed render hands back nothing to apply, so what is installed stays")
}

func TestRenderCrateFailsWhenARangeMatchesNothing(t *testing.T) {
	_, repo, s := gitFixture(t)
	repo.Tag("s3-1.0.0", repo.Commit(gitCrateFiles("1.0.0")), false)

	res, err := gitRenderer(s).RenderCrate(context.Background(), api.CrateRequest{Registry: "team", Crate: "s3", Version: "^2.0.0"})
	require.ErrorContains(t, err, `no published version matches range "^2.0.0"; versions seen: 1.0.0`)
	assert.Nil(t, res)
}

func TestRenderCrateFailsWhenALineModuleFromGitIsMissing(t *testing.T) {
	_, repo, s := gitFixture(t)
	files := gitCrateFiles("1.0.0")
	files["crates/s3/v2/_version.cue"] = "apiVersion: \"v2\"\nsource: {name: \"s3-defs\", version: \"~3.0.0\"}\n"
	commit := repo.Commit(files)
	repo.Tag("s3-1.0.0", commit, false)
	repo.Tag("s3-defs-2.0.0", commit, false)

	res, err := gitRenderer(s).RenderCrate(context.Background(), api.CrateRequest{Registry: "team", Crate: "s3", Version: "1.0.0"})
	require.ErrorContains(t, err, "crate s3 line v2: fetch module s3-defs@~3.0.0")
	assert.Nil(t, res)

	repo.Tag("s3-defs-3.0.2", commit, false)
	s.ranges = newRangeCache(func() time.Time { return time.Now().Add(time.Hour) })
	res, err = gitRenderer(s).RenderCrate(context.Background(), api.CrateRequest{Registry: "team", Crate: "s3", Version: "1.0.0"})
	require.NoError(t, err, "the next render after a matching tag is published installs it")
	assert.NotNil(t, res)
}

func TestRenderCrateFromGitWhenTheRepositoryGoesAway(t *testing.T) {
	srv, repo, s := gitFixture(t)
	repo.Tag("s3-1.0.0", repo.Commit(gitCrateFiles("1.0.0")), false)
	now := time.Now()
	s.ranges = newRangeCache(func() time.Time { return now })
	r := gitRenderer(s)

	_, err := r.RenderCrate(context.Background(), api.CrateRequest{Registry: "team", Crate: "s3", Version: "1.0.0"})
	require.NoError(t, err)
	_, err = r.RenderCrate(context.Background(), api.CrateRequest{Registry: "team", Crate: "s3", Version: "~1.0.0"})
	require.NoError(t, err)
	srv.Close()

	res, err := r.RenderCrate(context.Background(), api.CrateRequest{Registry: "team", Crate: "s3", Version: "1.0.0"})
	require.NoError(t, err, "an exact version already read renders from what was read at its commit")
	assert.NotNil(t, res)

	now = now.Add(RangeResolveInterval)
	res, err = r.RenderCrate(context.Background(), api.CrateRequest{Registry: "team", Crate: "s3", Version: "~1.0.0"})
	require.Error(t, err, "a range due to be listed again fails the render while its versions cannot be listed")
	assert.Nil(t, res)
}
