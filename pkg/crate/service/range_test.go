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
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"helm.sh/helm/v3/pkg/chart/loader"

	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/crate"
	"github.com/oam-dev/kubevela/pkg/registry/component"
)

// rangeFixture is a Service over one OCI registry whose published crate tags
// are *tags, each pull serving a crate whose _crate.cue names the tag pulled,
// with a clock the test moves.
type rangeFixture struct {
	s      *Service
	tags   []string
	lists  int
	pulled []string
	now    time.Time
}

func newRangeFixture(t *testing.T, tags ...string) *rangeFixture {
	t.Helper()
	t.Cleanup(ResetCrateCache)
	f := &rangeFixture{tags: tags, now: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)}
	f.s = NewService(fakeStore{regs: []component.Registry{ociRegistry("catalog")}})
	f.s.revision = func(_ context.Context, _ *component.Registry, _, version, _ string) (string, error) {
		return version + "@sha256:" + version, nil
	}
	f.s.pullChart = func(_ context.Context, _ *component.Registry, name, version string) ([]*loader.BufferedFile, error) {
		f.pulled = append(f.pulled, name+"@"+version)
		if name == "kit-defs" {
			return moduleFiles(version, "web"), nil
		}
		return []*loader.BufferedFile{
			{Name: name + "/_crate.cue", Data: []byte("crate: \"" + name + "\"\nversion: \"" + version + "\"\n")},
			{Name: name + "/v1/_version.cue", Data: []byte("apiVersion: \"v1\"\n")},
			{Name: name + "/v1/definitions/bucket.yaml", Data: []byte("apiVersion: core.oam.dev/v1beta1\nkind: ComponentDefinition\nmetadata:\n  name: bucket\n")},
		}, nil
	}
	f.s.listTags = func(context.Context, *component.Registry, string) ([]string, error) {
		f.lists++
		return f.tags, nil
	}
	f.s.ranges = newRangeCache(func() time.Time { return f.now })
	return f
}

func TestFetchCrateResolvesARangeToTheHighestMatchingTag(t *testing.T) {
	f := newRangeFixture(t, "1.1.0", "1.2.0", "1.2.3", "2.0.0")

	parsed, err := f.s.FetchCrate(context.Background(), "", "s3", "~1.2.0")
	require.NoError(t, err)
	assert.Equal(t, "1.2.3", parsed.Version)
	assert.Equal(t, []string{"s3@1.2.3"}, f.pulled)
	assert.Equal(t, &crate.Source{Name: "s3", Version: "1.2.3", Registry: "catalog", Range: "~1.2.0", Revision: "1.2.3@sha256:1.2.3"}, parsed.Origin)
}

func TestFetchCrateReresolvesARangeAtMostOnceEveryTenMinutes(t *testing.T) {
	f := newRangeFixture(t, "1.2.0", "1.2.3")
	fetch := func() string {
		t.Helper()
		parsed, err := f.s.FetchCrate(context.Background(), "catalog", "s3", "~1.2.0")
		require.NoError(t, err)
		return parsed.Version
	}

	assert.Equal(t, "1.2.3", fetch())
	f.tags = append(f.tags, "1.2.4")
	f.now = f.now.Add(9 * time.Minute)
	assert.Equal(t, "1.2.3", fetch(), "within ten minutes the range is not listed again")
	assert.Equal(t, 1, f.lists)

	f.now = f.now.Add(2 * time.Minute)
	assert.Equal(t, "1.2.4", fetch(), "a matching tag published since installs on the next render after that")
	assert.Equal(t, 2, f.lists)
}

func TestFetchCrateRangesAreResolvedPerRange(t *testing.T) {
	f := newRangeFixture(t, "1.2.3", "1.3.0")
	a, err := f.s.FetchCrate(context.Background(), "catalog", "s3", "~1.2.0")
	require.NoError(t, err)
	b, err := f.s.FetchCrate(context.Background(), "catalog", "s3", "^1.2.0")
	require.NoError(t, err)
	assert.Equal(t, "1.2.3", a.Version)
	assert.Equal(t, "1.3.0", b.Version)
	assert.Equal(t, 2, f.lists)
}

func TestFetchCrateNeverListsForAnExactVersion(t *testing.T) {
	f := newRangeFixture(t, "1.2.3", "1.2.4")
	parsed, err := f.s.FetchCrate(context.Background(), "catalog", "s3", "1.2.3")
	require.NoError(t, err)
	assert.Equal(t, "1.2.3", parsed.Version)
	assert.Zero(t, f.lists)
	assert.Equal(t, &crate.Source{Name: "s3", Version: "1.2.3", Registry: "catalog", Revision: "1.2.3@sha256:1.2.3"}, parsed.Origin)
}

func TestFetchCrateRangeWithNoMatchNamesTheRangeAndTheTags(t *testing.T) {
	f := newRangeFixture(t, "1.2.3", "2.0.0")
	_, err := f.s.FetchCrate(context.Background(), "catalog", "s3", "~3.1.0")
	require.Error(t, err)
	assert.Contains(t, err.Error(), `crate s3`)
	assert.Contains(t, err.Error(), `"~3.1.0"`)
	assert.Contains(t, err.Error(), "1.2.3, 2.0.0")
	assert.Empty(t, f.pulled)

	f.tags = append(f.tags, "3.1.0")
	_, err = f.s.FetchCrate(context.Background(), "catalog", "s3", "~3.1.0")
	require.NoError(t, err, "a failed resolution is not remembered")
}

func TestFetchCrateRangeFailsWhenTheTagsCannotBeListed(t *testing.T) {
	f := newRangeFixture(t)
	f.s.listTags = func(context.Context, *component.Registry, string) ([]string, error) {
		return nil, errors.New("registry unavailable")
	}
	_, err := f.s.FetchCrate(context.Background(), "catalog", "s3", "~1.2.0")
	require.ErrorContains(t, err, "registry unavailable")
	assert.Empty(t, f.pulled)
}

func TestFetchModuleResolvesARange(t *testing.T) {
	f := newRangeFixture(t, "2.3.0", "2.3.4", "2.4.0")
	m, err := f.s.FetchModule(context.Background(), "catalog", "kit-defs", "~2.3.0")
	require.NoError(t, err)
	assert.Equal(t, "2.3.4", m.Version)
	assert.Equal(t, "2.3.4@sha256:2.3.4", m.Revision)
	assert.Equal(t, []string{"kit-defs@2.3.4"}, f.pulled)
}

func TestRenderApplicationRecordsWhereTheCrateWasRead(t *testing.T) {
	f := newRangeFixture(t, "1.2.0", "1.2.3")
	parsed, err := f.s.FetchCrate(context.Background(), "catalog", "s3", "~1.2.0")
	require.NoError(t, err)

	app, err := RenderApplication(parsed, "", nil)
	require.NoError(t, err)
	annos := app["metadata"].(map[string]interface{})["annotations"].(map[string]interface{})
	assert.JSONEq(t, `{"name":"s3","version":"1.2.3","registry":"catalog","range":"~1.2.0","revision":"1.2.3@sha256:1.2.3"}`,
		annos[types.AnnoDefinitionCrateSource].(string))
	assert.Equal(t, "1.2.3", annos[types.AnnoDefinitionCrateVersion])

	parsed.Origin = nil
	app, err = RenderApplication(parsed, "", nil)
	require.NoError(t, err)
	assert.NotContains(t, app["metadata"].(map[string]interface{})["annotations"], types.AnnoDefinitionCrateSource,
		"a crate parsed from files records no origin")
}

// A caller that gives up on a range listing is told which crate and range it gave up on.
func TestFetchCrateNamesTheRangeACancelledCallerGaveUpOn(t *testing.T) {
	f := newRangeFixture(t, "1.2.0")
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	f.s.listTags = func(context.Context, *component.Registry, string) ([]string, error) {
		<-release
		return f.tags, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := f.s.FetchCrate(ctx, "catalog", "s3", "~1.2.0")
	require.ErrorIs(t, err, context.Canceled)
	assert.Contains(t, err.Error(), `registry "catalog"`)
	assert.Contains(t, err.Error(), `s3`)
	assert.Contains(t, err.Error(), `"~1.2.0"`)
}
