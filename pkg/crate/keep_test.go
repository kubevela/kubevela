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

func keepDef(name string) map[string]interface{} {
	return map[string]interface{}{"apiVersion": "core.oam.dev/v1beta1", "kind": "ComponentDefinition",
		"metadata": map[string]interface{}{"name": name}, "spec": map[string]interface{}{"workload": map[string]interface{}{"type": "autodetects.core.oam.dev"}}}
}

// installedDef is a definition as the crate Application applied it.
func installedDef(crateName, line, member string, extra map[string]interface{}) map[string]interface{} {
	annotations := map[string]interface{}{"definition.oam.dev/crate-full-name": crateName + "-" + line + "-" + member,
		"app.oam.dev/last-applied-configuration": "{}"}
	for k, v := range extra {
		annotations[k] = v
	}
	return map[string]interface{}{"apiVersion": "core.oam.dev/v1beta1", "kind": "ComponentDefinition",
		"metadata": map[string]interface{}{"name": crateName + "-" + line + "-" + member, "namespace": "vela-system",
			"resourceVersion": "7", "uid": "u", "generation": int64(2), "managedFields": []interface{}{},
			"labels":      map[string]interface{}{"definition.oam.dev/crate": crateName, "app.oam.dev/name": "crate-" + crateName, "team": "a"},
			"annotations": annotations},
		"spec":   map[string]interface{}{"workload": map[string]interface{}{"type": "autodetects.core.oam.dev"}, "crate": crateName, "apiVersion": line},
		"status": map[string]interface{}{"configMapRef": "x"}}
}

func deprecatedMark(d map[string]interface{}) (string, string) {
	meta := d["metadata"].(map[string]interface{})
	labels, _ := meta["labels"].(map[string]interface{})
	annotations, _ := meta["annotations"].(map[string]interface{})
	label, _ := labels[oam.LabelDefinitionDeprecated].(string)
	by, _ := annotations[oam.AnnotationDefinitionDeprecatedBy].(string)
	return label, by
}

func members(l Line) []string {
	var out []string
	for _, d := range l.Definitions {
		out = append(out, memberName(d))
	}
	return out
}

// A line the crate turns off is installed again, whole and deprecated, while
// an Application uses any of its definitions; unused, it stays off.
func TestKeepInstalledTurnsALineInUseBackOn(t *testing.T) {
	decided := &Crate{Name: "kit", Version: "2.0.0", Lines: map[string]Line{
		"v1": {APIVersion: "v1", Enabled: false, Definitions: []map[string]interface{}{keepDef("a"), keepDef("b")}},
		"v2": {APIVersion: "v2", Enabled: true, Definitions: []map[string]interface{}{keepDef("a")}},
	}}
	kept := KeepInstalled(decided, []Installed{{Line: "v1", Member: "a", Used: true}, {Line: "v1", Member: "b"}, {Line: "v2", Member: "a", Used: true}}, "kit@2.0.0")
	require.True(t, kept.Lines["v1"].Enabled)
	assert.Equal(t, []string{"a", "b"}, members(kept.Lines["v1"]))
	for _, d := range kept.Lines["v1"].Definitions {
		label, by := deprecatedMark(d)
		assert.Equal(t, "true", label)
		assert.Equal(t, "kit@2.0.0", by)
	}
	label, _ := deprecatedMark(kept.Lines["v2"].Definitions[0])
	assert.Empty(t, label, "a line the crate installs is not deprecated")
	assert.False(t, decided.Lines["v1"].Enabled, "the decided crate is left as it was")
	label, _ = deprecatedMark(decided.Lines["v1"].Definitions[0])
	assert.Empty(t, label)

	kept = KeepInstalled(decided, []Installed{{Line: "v1", Member: "a"}}, "kit@2.0.0")
	assert.False(t, kept.Lines["v1"].Enabled, "unused: the line stays off")
}

// A line or member the crate no longer has is installed as the cluster
// holds it, deprecated, keeping the version that first deprecated it.
func TestKeepInstalledKeepsWhatTheCrateDropped(t *testing.T) {
	decided := &Crate{Name: "kit", Version: "2.0.0", Lines: map[string]Line{
		"v2": {APIVersion: "v2", Enabled: true, Definitions: []map[string]interface{}{keepDef("a")}},
	}}
	installed := []Installed{
		{Line: "v1", Member: "a", Used: true, Object: installedDef("kit", "v1", "a", nil)},
		{Line: "v1", Member: "b", Object: installedDef("kit", "v1", "b", map[string]interface{}{oam.AnnotationDefinitionDeprecatedBy: "kit@1.5.0"})},
		{Line: "v2", Member: "gone", Used: true, Object: installedDef("kit", "v2", "gone", nil)},
		{Line: "v3", Member: "unused", Object: installedDef("kit", "v3", "unused", nil)},
	}
	kept := KeepInstalled(decided, installed, "kit@2.0.0")

	require.Contains(t, kept.Lines, "v1")
	assert.True(t, kept.Lines["v1"].Enabled)
	assert.Equal(t, []string{"a", "b"}, members(kept.Lines["v1"]), "a dropped line in use is kept whole")
	a := kept.Lines["v1"].Definitions[0]
	label, by := deprecatedMark(a)
	assert.Equal(t, "true", label)
	assert.Equal(t, "kit@2.0.0", by)
	_, by = deprecatedMark(kept.Lines["v1"].Definitions[1])
	assert.Equal(t, "kit@1.5.0", by, "the version that first deprecated it")
	assert.Equal(t, map[string]interface{}{"name": "a",
		"labels":      map[string]interface{}{"definition.oam.dev/crate": "kit", "team": "a", oam.LabelDefinitionDeprecated: "true"},
		"annotations": map[string]interface{}{"definition.oam.dev/crate-full-name": "kit-v1-a", oam.AnnotationDefinitionDeprecatedBy: "kit@2.0.0"}},
		a["metadata"], "applied by its Application again, so what the cluster set is dropped")
	assert.NotContains(t, a, "status")

	assert.Equal(t, []string{"a", "gone"}, members(kept.Lines["v2"]), "a dropped member in use is kept")
	label, _ = deprecatedMark(kept.Lines["v2"].Definitions[0])
	assert.Empty(t, label)
	label, _ = deprecatedMark(kept.Lines["v2"].Definitions[1])
	assert.Equal(t, "true", label)
	assert.NotContains(t, kept.Lines, "v3", "unused: a dropped line goes")
	assert.Len(t, decided.Lines, 1, "the decided crate is left as it was")
}

// A definition known only by its use, not its object, cannot be kept once
// the crate drops it; one the crate still installs needs nothing.
func TestKeepInstalledNeedsTheObjectOfWhatTheCrateDropped(t *testing.T) {
	decided := &Crate{Name: "kit", Version: "2.0.0", Lines: map[string]Line{
		"v2": {APIVersion: "v2", Enabled: true, Definitions: []map[string]interface{}{keepDef("a")}},
	}}
	kept := KeepInstalled(decided, []Installed{{Line: "v1", Member: "a", Used: true}, {Line: "v2", Member: "a", Used: true}}, "kit@2.0.0")
	assert.Equal(t, decided, kept)
}

func auxObject(name string, annotations map[string]interface{}) map[string]interface{} {
	meta := map[string]interface{}{"name": name, "namespace": "vela-system"}
	if annotations != nil {
		meta["annotations"] = annotations
	}
	return map[string]interface{}{"apiVersion": "v1", "kind": "ConfigMap", "metadata": meta}
}

// A dropped line kept in use keeps the auxiliary objects the crate
// Application last installed it with, each where it installed; unused, they
// go with the line.
func TestKeepInstalledKeepsADroppedLinesAuxiliaryObjects(t *testing.T) {
	decided := &Crate{Name: "kit", Version: "2.0.0", Placement: oam.PlacementHub, Lines: map[string]Line{
		"v2": {APIVersion: "v2", Enabled: true, Definitions: []map[string]interface{}{keepDef("a")}},
	}}
	marked := map[string]interface{}{oam.AnnotationPlacement: oam.PlacementHub}
	installed := []Installed{
		{Line: "v1", Member: "a", Used: true, Object: installedDef("kit", "v1", "a", nil)},
		{Line: "v1", Auxiliary: true, Placement: oam.PlacementHub, Object: auxObject("hub-cm", nil)},
		{Line: "v1", Auxiliary: true, Placement: oam.PlacementRuntime, Object: auxObject("runtime-cm", nil)},
		{Line: "v1", Auxiliary: true, Placement: oam.PlacementHub, Object: auxObject("marked-cm", marked)},
		{Line: "v3", Member: "unused", Object: installedDef("kit", "v3", "unused", nil)},
		{Line: "v3", Auxiliary: true, Placement: oam.PlacementHub, Object: auxObject("v3-cm", nil)},
	}
	kept := KeepInstalled(decided, installed, "kit@2.0.0")

	require.Contains(t, kept.Lines, "v1")
	v1 := kept.Lines["v1"]
	assert.Equal(t, []string{"a"}, members(v1), "the definitions are kept as before")
	assert.Equal(t, oam.PlacementRuntime, v1.Placement, "an object with no marker follows the installer's placement, whatever the crate's default")
	assert.Equal(t, []map[string]interface{}{
		auxObject("hub-cm", map[string]interface{}{oam.AnnotationPlacement: oam.PlacementHub}),
		auxObject("runtime-cm", nil),
		auxObject("marked-cm", marked),
	}, v1.Auxiliary)
	assert.NotContains(t, kept.Lines, "v3", "unused: a dropped line goes with its auxiliary objects")

	installed[0].Used = false
	assert.NotContains(t, KeepInstalled(decided, installed, "kit@2.0.0").Lines, "v1")

	installed[0].Used = true
	flat := []Installed{installed[0], installed[1]}
	v1 = KeepInstalled(decided, flat, "kit@2.0.0").Lines["v1"]
	assert.Equal(t, oam.PlacementHub, v1.Placement, "a line a flat crate Application installed stays on the hub")
	assert.Equal(t, []map[string]interface{}{auxObject("hub-cm", nil)}, v1.Auxiliary, "kept as installed")
}

// An auxiliary object of a line the crate still has is the crate's own to
// install, so the cluster's copy is not added to it.
func TestKeepInstalledLeavesALineTheCrateHasItsOwnAuxiliary(t *testing.T) {
	own := auxObject("own-cm", nil)
	decided := &Crate{Name: "kit", Version: "2.0.0", Lines: map[string]Line{
		"v1": {APIVersion: "v1", Enabled: false, Auxiliary: []map[string]interface{}{own}, Definitions: []map[string]interface{}{keepDef("a")}},
	}}
	kept := KeepInstalled(decided, []Installed{
		{Line: "v1", Member: "a", Used: true, Object: installedDef("kit", "v1", "a", nil)},
		{Line: "v1", Auxiliary: true, Placement: oam.PlacementHub, Object: auxObject("old-cm", nil)},
	}, "kit@2.0.0")
	require.True(t, kept.Lines["v1"].Enabled)
	assert.Equal(t, []map[string]interface{}{own}, kept.Lines["v1"].Auxiliary)
}
