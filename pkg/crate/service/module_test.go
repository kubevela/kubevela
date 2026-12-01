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
	"encoding/json"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"helm.sh/helm/v3/pkg/chart/loader"

	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/crate"
	"github.com/oam-dev/kubevela/pkg/crate/service/api"
	"github.com/oam-dev/kubevela/pkg/registry/component"
)

func moduleFiles(version string, names ...string) []*loader.BufferedFile {
	files := []*loader.BufferedFile{{Name: "kit-defs/module.yaml", Data: []byte("metadata:\n  name: kit-defs\n")}}
	for _, n := range names {
		files = append(files, &loader.BufferedFile{Name: "kit-defs/definitions/" + n + ".yaml",
			Data: []byte("apiVersion: core.oam.dev/v1beta1\nkind: ComponentDefinition\nmetadata:\n  name: " + n + "\n  annotations:\n    version: \"" + version + "\"\n")})
	}
	return files
}

func TestFetchModuleIsCachedByRevision(t *testing.T) {
	t.Cleanup(ResetCrateCache)
	reg := ociRegistry("catalog")
	pulls, revision := 0, "sha256:one"
	var asked []string
	s := NewService(fakeStore{regs: []component.Registry{reg}})
	s.revision = func(_ context.Context, _ *component.Registry, name, version, _ string) (string, error) {
		return revision, nil
	}
	s.pullChart = func(_ context.Context, _ *component.Registry, name, version string) ([]*loader.BufferedFile, error) {
		pulls++
		asked = append(asked, name+"@"+version)
		return moduleFiles(version, "web"), nil
	}

	for i := 0; i < 2; i++ {
		m, err := s.FetchModule(context.Background(), "catalog", "kit-defs", "2.3.0")
		require.NoError(t, err)
		assert.Equal(t, "kit-defs", m.Name)
		assert.Equal(t, "2.3.0", m.Version)
		assert.Equal(t, "sha256:one", m.Revision)
		require.Len(t, m.Definitions, 1)
	}
	assert.Equal(t, 1, pulls, "an unchanged revision reads nothing")
	assert.Equal(t, []string{"kit-defs@2.3.0"}, asked)

	revision = "sha256:two"
	m, err := s.FetchModule(context.Background(), "catalog", "kit-defs", "2.3.0")
	require.NoError(t, err)
	assert.Equal(t, "sha256:two", m.Revision)
	assert.Equal(t, 2, pulls, "a moved revision reads again")
}

func TestFetchModuleIsNotACrate(t *testing.T) {
	t.Cleanup(ResetCrateCache)
	s := newServiceWithFakes(fakeStore{regs: []component.Registry{ociRegistry("catalog")}}, map[string]string{
		"kit-defs/module.yaml":              "metadata:\n  name: kit-defs\n",
		"kit-defs/definitions/web.yaml":     "apiVersion: core.oam.dev/v1beta1\nkind: ComponentDefinition\nmetadata:\n  name: web\n",
		"kit-defs/definitions/nested/x.cue": "this is not cue {",
	})
	_, err := s.FetchModule(context.Background(), "catalog", "kit-defs", "2.3.0")
	require.ErrorContains(t, err, `registry "catalog", module kit-defs@2.3.0`)
}

func TestFetchModuleNamesAModuleThatIsNotPublished(t *testing.T) {
	t.Cleanup(ResetCrateCache)
	s := NewService(fakeStore{regs: []component.Registry{ociRegistry("catalog")}})
	s.revision = unrevisioned
	s.pullChart = func(context.Context, *component.Registry, string, string) ([]*loader.BufferedFile, error) {
		return nil, errors.New(`GET https://reg/v2/kit-defs/tags/list: NAME_UNKNOWN: repository name not known to registry`)
	}
	_, err := s.FetchModule(context.Background(), "catalog", "kit-defs", "2.3.0")
	require.ErrorContains(t, err, `module kit-defs@2.3.0 is not published to registry "catalog"`)
}

// sourcedFixture is a crate whose v1 ships a file and whose v2 names a module.
func sourcedFixture(registry string) *crate.Crate {
	return &crate.Crate{Name: "kit", Version: "1.0.0", Lines: map[string]crate.Line{
		"v1": {APIVersion: "v1", Enabled: true, Definitions: []map[string]interface{}{
			{"apiVersion": "core.oam.dev/v1beta1", "kind": "ComponentDefinition", "metadata": map[string]interface{}{"name": "local"}},
		}},
		"v2": {APIVersion: "v2", Enabled: true, Source: &crate.Source{Name: "kit-defs", Version: "2.3.0", Registry: registry}},
	}}
}

type moduleCalls struct {
	asked []string
	err   error
}

func (m *moduleCalls) fetch(_ context.Context, registry, name, version string) (*crate.Module, error) {
	m.asked = append(m.asked, registry+"/"+name+"@"+version)
	if m.err != nil {
		return nil, m.err
	}
	return &crate.Module{Name: name, Version: version, Revision: "sha256:two", Definitions: []map[string]interface{}{
		{"apiVersion": "core.oam.dev/v1beta1", "kind": "ComponentDefinition", "metadata": map[string]interface{}{"name": "web"}},
	}}, nil
}

func TestRenderCrateInstallsALineModuleUnderTheLineIdentity(t *testing.T) {
	calls := &moduleCalls{}
	r := &rendererImpl{clusterFn: hubCluster, fetchModuleFn: calls.fetch,
		fetchFn: func(context.Context, string, string, string) (*crate.Crate, error) { return sourcedFixture(""), nil }}

	res, err := r.RenderCrate(context.Background(), api.CrateRequest{Registry: "ecr", Crate: "kit"})
	require.NoError(t, err)
	assert.Equal(t, []string{"ecr/kit-defs@2.3.0"}, calls.asked, "a source without a registry is read from the crate's own")

	var v2 map[string]interface{}
	for _, c := range components(t, res.Application) {
		if c["name"] == "kit-v2-defs" {
			v2 = c
		}
	}
	require.NotNil(t, v2, "the module's definitions install as line v2's")
	def := v2["properties"].(map[string]interface{})["objects"].([]interface{})[0].(map[string]interface{})
	meta := def["metadata"].(map[string]interface{})
	assert.Equal(t, "kit-v2-web", meta["name"])
	assert.Equal(t, "v2", meta["labels"].(map[string]interface{})[types.LabelDefinitionCrateAPIVersion])
	assert.Equal(t, map[string]interface{}{"crate": "kit", "apiVersion": "v2"}, def["spec"])

	annos := res.Application["metadata"].(map[string]interface{})["annotations"].(map[string]interface{})
	var sources map[string]crate.Source
	require.NoError(t, json.Unmarshal([]byte(annos[types.AnnoDefinitionCrateSources].(string)), &sources))
	assert.Equal(t, map[string]crate.Source{"v2": {Name: "kit-defs", Version: "2.3.0", Revision: "sha256:two"}}, sources)
}

func TestRenderCrateReadsASourceFromTheRegistryItNames(t *testing.T) {
	calls := &moduleCalls{}
	r := &rendererImpl{clusterFn: hubCluster, fetchModuleFn: calls.fetch,
		fetchFn: func(context.Context, string, string, string) (*crate.Crate, error) {
			return sourcedFixture("catalog"), nil
		}}
	_, err := r.RenderCrate(context.Background(), api.CrateRequest{Registry: "ecr", Crate: "kit"})
	require.NoError(t, err)
	assert.Equal(t, []string{"catalog/kit-defs@2.3.0"}, calls.asked)
}

func TestRenderCrateFailsWhenALineModuleCannotBeFetched(t *testing.T) {
	boom := errors.New("registry unreachable")
	r := &rendererImpl{clusterFn: hubCluster, fetchModuleFn: (&moduleCalls{err: boom}).fetch,
		fetchFn: func(context.Context, string, string, string) (*crate.Crate, error) { return sourcedFixture(""), nil }}
	_, err := r.RenderCrate(context.Background(), api.CrateRequest{Crate: "kit"})
	assert.ErrorIs(t, err, boom)
	assert.ErrorContains(t, err, "crate kit line v2: fetch module kit-defs@2.3.0")
}

func TestRenderApplicationRecordsNoSourcesForACrateWithoutThem(t *testing.T) {
	app, err := RenderApplication(fixtureCrate(), "", nil)
	require.NoError(t, err)
	annos := app["metadata"].(map[string]interface{})["annotations"].(map[string]interface{})
	assert.NotContains(t, annos, types.AnnoDefinitionCrateSources)
}
