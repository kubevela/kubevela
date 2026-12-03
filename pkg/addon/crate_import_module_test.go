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

package addon

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/crate"
	"github.com/oam-dev/kubevela/pkg/cue/condition"
)

const moduleImports = `imports: [{
	crate: "microservice"
	modules: {
		v1: {name: "microservice-defs", version: "1.4.0"}
		v2: {name: "microservice-defs", version: "2.0.1", registry: "catalog"}
	}
}]`

func TestParseCrateImportsModuleLines(t *testing.T) {
	imports, err := parseCrateImports(moduleImports)
	require.NoError(t, err)
	require.Len(t, imports, 1)
	assert.Equal(t, CrateImport{Crate: "microservice", Enabled: true, Modules: map[string]crate.Source{
		"v1": {Name: "microservice-defs", Version: "1.4.0"},
		"v2": {Name: "microservice-defs", Version: "2.0.1", Registry: "catalog"},
	}}, imports[0])
}

func TestParseCrateImportsModuleLinesRefuses(t *testing.T) {
	for name, tc := range map[string]struct{ entry, want string }{
		"a registry beside modules": {`registry: "catalog", modules: v1: {name: "m", version: "1.0.0"}`,
			"an import with modules has no registry or version of its own; set them on each module"},
		"a version beside modules": {`version: "1.0.0", modules: v1: {name: "m", version: "1.0.0"}`, "has no registry or version of its own"},
		"no modules":               {`modules: {}`, "modules is empty"},
		"an invalid line":          {`modules: line1: {name: "m", version: "1.0.0"}`, `modules.line1: "line1" is not a line`},
		"a v-prefixed version":     {`modules: v1: {name: "m", version: "v1.0.0"}`, "exact version or a range"},
		"no version":               {`modules: v1: {name: "m"}`, "source.version"},
		"no module name":           {`modules: v1: {version: "1.0.0"}`, "source.name"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := parseCrateImports(`imports: [{crate: "microservice", ` + tc.entry + `}]`)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
		})
	}
}

func TestParseCrateImportsModuleLinesTakeNoRuntimeClusters(t *testing.T) {
	_, err := parseCrateImports(`imports: [{crate: "microservice", runtimeClusters: {clusters: ["a"]},
		modules: v1: {name: "m", version: "1.0.0"}}]`)
	require.ErrorContains(t, err, "installs definitions only")
}

func moduleImportPackage(t *testing.T) *InstallPackage {
	t.Helper()
	imports, err := parseCrateImports(moduleImports)
	require.NoError(t, err)
	return &InstallPackage{Meta: Meta{Name: "platform", Version: "3.1.0"}, Imports: imports}
}

func TestModuleImportIsACrateAtTheAddonVersion(t *testing.T) {
	pkg := moduleImportPackage(t)
	c := pkg.Imports[0].ModuleCrate(pkg.Version)
	assert.Equal(t, "microservice", c.Name)
	assert.Equal(t, "3.1.0", c.Version)
	require.Len(t, c.Lines, 2)
	assert.Equal(t, crate.Line{APIVersion: "v2", Enabled: true, Source: &crate.Source{Name: "microservice-defs", Version: "2.0.1", Registry: "catalog"}}, c.Lines["v2"])
}

func TestRenderCrateComponentsLeavesModuleImportsToTheInlineRender(t *testing.T) {
	comps, err := RenderCrateComponents(moduleImportPackage(t), nil, nil, nil, nil)
	require.NoError(t, err)
	assert.Empty(t, comps)
}

func fetchMicroservice(asked *[]crate.Source) crate.ModuleFetcher {
	return func(_ context.Context, src crate.Source) (*crate.Module, error) {
		*asked = append(*asked, src)
		return &crate.Module{Name: src.Name, Version: src.Version, Revision: "sha256:" + src.Version, Definitions: []map[string]interface{}{
			{"apiVersion": "core.oam.dev/v1beta1", "kind": "ComponentDefinition", "metadata": map[string]interface{}{"name": "web"}},
		}}, nil
	}
}

func TestRenderInlineCrateComponentsInstallsAModuleImport(t *testing.T) {
	var asked []crate.Source
	comps, err := RenderInlineCrateComponents(moduleImportPackage(t), nil, []string{"platform-resources"}, "", nil, nil, nil,
		NewCrateResolver(context.Background(), fetchMicroservice(&asked), nil))
	require.NoError(t, err)
	require.Len(t, comps, 1)
	assert.Equal(t, "crate-microservice", comps[0].Name)
	assert.Equal(t, []string{"platform-resources"}, comps[0].DependsOn)
	assert.Len(t, asked, 2)

	var props struct {
		Objects []struct {
			Metadata struct {
				Annotations map[string]string `json:"annotations"`
			} `json:"metadata"`
			Spec struct {
				Components []struct {
					Name       string `json:"name"`
					Properties struct {
						Objects []struct {
							Metadata struct {
								Name string `json:"name"`
							} `json:"metadata"`
						} `json:"objects"`
					} `json:"properties"`
				} `json:"components"`
			} `json:"spec"`
		} `json:"objects"`
	}
	require.NoError(t, json.Unmarshal(comps[0].Properties.Raw, &props))
	app := props.Objects[0]
	assert.Equal(t, "3.1.0", app.Metadata.Annotations[types.AnnoCrateVersion])
	assert.Contains(t, app.Metadata.Annotations[types.AnnoCrateLineSources], `"revision":"sha256:2.0.1"`)
	var defs []string
	for _, c := range app.Spec.Components {
		for _, o := range c.Properties.Objects {
			defs = append(defs, o.Metadata.Name)
		}
	}
	assert.Equal(t, []string{"microservice-v1-web", "microservice-v2-web"}, defs)
}

func TestRenderInlineCrateComponentsSkipsADisabledModuleImport(t *testing.T) {
	pkg := moduleImportPackage(t)
	pkg.Imports[0].Enabled = false
	comps, err := RenderInlineCrateComponents(pkg, nil, nil, "", nil, nil, nil, nil)
	require.NoError(t, err)
	assert.Empty(t, comps)
}

func TestRenderInlineCrateComponentsWithoutARegistryNamesTheModule(t *testing.T) {
	_, err := RenderInlineCrateComponents(moduleImportPackage(t), nil, nil, "", nil, nil, nil, nil)
	require.ErrorContains(t, err, "line v1 installs module microservice-defs@1.4.0, which needs a registry")
}

func TestPlanSelectsALineOfAModuleImport(t *testing.T) {
	pkg := moduleImportPackage(t)
	_, err := planCrate(context.Background(), pkg, "microservice", CrateConditions{}, condition.Inputs{}, func(Conditional) bool { return true })
	require.NoError(t, err)
}

func TestRenderInlineCrateComponentsFetchesAnInlineLineModule(t *testing.T) {
	var asked []crate.Source
	pkg := &InstallPackage{Meta: Meta{Name: "platform", Version: "3.1.0"}, InlineCrates: []*crate.Crate{{
		Name: "kit", Version: "1.0.0", Lines: map[string]crate.Line{
			"v2": {APIVersion: "v2", Enabled: true, Source: &crate.Source{Name: "kit-defs", Version: "2.3.0"}},
		},
	}}}
	comps, err := RenderInlineCrateComponents(pkg, nil, nil, "", nil, nil, nil, NewCrateResolver(context.Background(), fetchMicroservice(&asked), nil))
	require.NoError(t, err)
	require.Len(t, comps, 1)
	assert.Equal(t, []crate.Source{{Name: "kit-defs", Version: "2.3.0"}}, asked)
	assert.Contains(t, string(comps[0].Properties.Raw), `"name":"kit-v2-web"`)
}

func TestModuleImportsNeedNoCrateComponentGate(t *testing.T) {
	for _, f := range lintFeatureGates(moduleImportPackage(t)) {
		assert.NotContains(t, f.Message, "imports crates")
	}
}
