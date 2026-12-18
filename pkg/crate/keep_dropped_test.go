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

package crate

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/oam-dev/kubevela/pkg/oam"
)

func kindObject(name string) map[string]interface{} {
	return map[string]interface{}{"apiVersion": "apiextensions.k8s.io/v1", "kind": "CustomResourceDefinition", "metadata": map[string]interface{}{"name": name}}
}

// A crate its installer no longer installs keeps each line in use, whole
// and deprecated, and the crate-level auxiliary objects; the rest goes.
func TestKeepDroppedKeepsTheLinesInUseAndTheCrateAuxiliary(t *testing.T) {
	installed := []Installed{
		{Line: "v1", Member: "a", Used: true, Object: installedDef("kit", "v1", "a", nil)},
		{Line: "v1", Member: "b", Object: installedDef("kit", "v1", "b", map[string]interface{}{oam.AnnotationDefinitionDeprecatedBy: "addon:x@1.5.0"})},
		{Line: "v2", Member: "a", Object: installedDef("kit", "v2", "a", nil)},
	}
	crateAux := []Installed{{Auxiliary: true, Placement: oam.PlacementHub, Object: kindObject("widgets.kit.io")}}
	kept := KeepDropped("kit", "1.0.0", crateAux, installed, "addon:x@2.0.0")
	require.NotNil(t, kept)
	assert.Equal(t, "kit", kept.Name)
	assert.Equal(t, "1.0.0", kept.Version)
	assert.False(t, kept.NeedsDecide())
	assert.Equal(t, []map[string]interface{}{kindObject("widgets.kit.io")}, kept.Auxiliary)
	assert.Equal(t, oam.PlacementHub, kept.Placement)
	require.Contains(t, kept.Lines, "v1")
	assert.NotContains(t, kept.Lines, "v2", "no Application uses v2")
	assert.Equal(t, []string{"a", "b"}, members(kept.Lines["v1"]), "a line is kept whole")
	_, by := deprecatedMark(kept.Lines["v1"].Definitions[0])
	assert.Equal(t, "addon:x@2.0.0", by)
	_, by = deprecatedMark(kept.Lines["v1"].Definitions[1])
	assert.Equal(t, "addon:x@1.5.0", by, "the version that first deprecated it stays")
}

func TestKeepDroppedKeepsNothingUnused(t *testing.T) {
	installed := []Installed{{Line: "v1", Member: "a", Object: installedDef("kit", "v1", "a", nil)}}
	assert.Nil(t, KeepDropped("kit", "1.0.0", []Installed{{Auxiliary: true, Object: kindObject("widgets.kit.io")}}, installed, "addon:x@2.0.0"))
	assert.Nil(t, KeepDropped("kit", "1.0.0", nil, []Installed{{Line: "v1", Member: "a", Used: true}}, "addon:x@2.0.0"),
		"a use known with no installed object keeps nothing to install")
}

// A crate-level auxiliary object that installed on the runtime clusters
// keeps installing there.
func TestKeepDroppedKeepsWhereTheCrateAuxiliaryInstalled(t *testing.T) {
	installed := []Installed{{Line: "v1", Member: "a", Used: true, Object: installedDef("kit", "v1", "a", nil)}}
	crateAux := []Installed{
		{Auxiliary: true, Placement: oam.PlacementRuntime, Object: kindObject("widgets.kit.io")},
		{Auxiliary: true, Placement: oam.PlacementHub, Object: kindObject("hub.kit.io")},
	}
	kept := KeepDropped("kit", "1.0.0", crateAux, installed, "addon:x@2.0.0")
	require.NotNil(t, kept)
	assert.Equal(t, oam.PlacementRuntime, kept.Placement)
	require.Len(t, kept.Auxiliary, 2)
	hub := kept.Auxiliary[1]["metadata"].(map[string]interface{})["annotations"].(map[string]interface{})
	assert.Equal(t, oam.PlacementHub, hub[oam.AnnotationPlacement])
}
