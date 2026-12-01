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

package goloader

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAnalyzeGoFileFindsSources(t *testing.T) {
	file := filepath.Join(t.TempDir(), "app.go")
	require.NoError(t, os.WriteFile(file, []byte(`package sources

import "github.com/oam-dev/kubevela/pkg/definition/defkit"

func AppSource() *defkit.SourceDefinition {
	return defkit.NewSource("app")
}
`), 0o600))
	defs, err := AnalyzeGoFile(file)
	require.NoError(t, err)
	require.Len(t, defs, 1)
	assert.Equal(t, "source", defs[0].Type)
	assert.Equal(t, "app", defs[0].Name)
}

func TestModulesLoadSourcesByDefault(t *testing.T) {
	assert.Contains(t, DefaultModuleLoadOptions().Types, "source")
}

func TestLoadedModuleCountsSources(t *testing.T) {
	module := &LoadedModule{Definitions: []LoadResult{
		{Definition: DefinitionInfo{Name: "app", Type: "source"}},
		{Definition: DefinitionInfo{Name: "web", Type: "component"}},
	}}
	assert.Len(t, module.GetSources(), 1)
	assert.Contains(t, module.Summary(), "Sources:        1")
}

func TestModuleSourcesDirHoldsSources(t *testing.T) {
	found := false
	for _, conv := range conventionalDirs {
		if conv.dir == "sources" {
			found = true
			assert.Equal(t, []string{"source"}, conv.defTypes)
		}
	}
	assert.True(t, found, "a module's sources/ directory is scanned for sources")
}
