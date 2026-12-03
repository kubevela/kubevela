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
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/oam-dev/kubevela/pkg/crate/naming"
)

// keepDefReplacing is keepDef declaring it replaces olds.
func keepDefReplacing(t *testing.T, name string, olds ...string) map[string]interface{} {
	d := keepDef(name)
	labels, value, err := naming.ReplacesStamp(olds)
	require.NoError(t, err)
	l := map[string]interface{}{}
	for k, v := range labels {
		l[k] = v
	}
	meta := d["metadata"].(map[string]interface{})
	meta["labels"] = l
	meta["annotations"] = map[string]interface{}{naming.AnnoReplacesKey: value}
	return d
}

// What a definition the crate installs replaces is kept, deprecated, while
// an Application uses it, as an addon keeps a definition it replaces: one
// pinned to it is never redirected. Once unused it is collected, and its
// Applications resolve to the replacing definition.
func TestKeepInstalledKeepsWhatTheCrateReplacesWhileUsed(t *testing.T) {
	decided := &Crate{Name: "kit", Version: "2.0.0", Lines: map[string]Line{
		"v1": {APIVersion: "v1", Enabled: false, Definitions: []map[string]interface{}{keepDef("a")}},
		"v2": {APIVersion: "v2", Enabled: true, Definitions: []map[string]interface{}{
			keepDefReplacing(t, "a", "kit/v1/a", "kit/v0/a", "kit/v0/c", "kit/v2/gone", "kit/v3/a"),
		}},
	}}
	installed := []Installed{
		{Line: "v1", Member: "a", Used: true, Object: installedDef("kit", "v1", "a", nil)},
		{Line: "v0", Member: "a", Used: true, Object: installedDef("kit", "v0", "a", nil)},
		{Line: "v2", Member: "gone", Used: true, Object: installedDef("kit", "v2", "gone", nil)},
		{Line: "v0", Member: "b", Used: true, Object: installedDef("kit", "v0", "b", nil)},
		{Line: "v0", Member: "c", Object: installedDef("kit", "v0", "c", nil)},
		{Line: "v3", Member: "a", Object: installedDef("kit", "v3", "a", nil)},
	}
	kept := KeepInstalled(decided, installed, "kit@2.0.0")
	assert.True(t, kept.Lines["v1"].Enabled, "a turned-off line whose replaced definition is used installs again")
	assert.Equal(t, []string{"a"}, members(kept.Lines["v1"]))
	assert.Equal(t, []string{"a", "gone"}, members(kept.Lines["v2"]), "a dropped member that is replaced is kept while used")
	assert.Equal(t, []string{"a", "b"}, members(kept.Lines["v0"]), "a dropped line kept whole leaves out a replaced member no Application uses")
	assert.NotContains(t, kept.Lines, "v3")

	installed[0].Used = false
	kept = KeepInstalled(decided, installed, "kit@2.0.0")
	require.Contains(t, kept.Lines, "v1")
	assert.False(t, kept.Lines["v1"].Enabled, "unused, the turned-off line stays off")
}

// A replacement of another kind does not stand in for it.
func TestKeepInstalledKeepsWhatAnotherKindReplaces(t *testing.T) {
	trait := keepDefReplacing(t, "a", "kit/v1/a")
	trait["kind"] = "TraitDefinition"
	decided := &Crate{Name: "kit", Version: "2.0.0", Lines: map[string]Line{
		"v2": {APIVersion: "v2", Enabled: true, Definitions: []map[string]interface{}{trait}},
	}}
	kept := KeepInstalled(decided, []Installed{{Line: "v1", Member: "a", Used: true, Object: installedDef("kit", "v1", "a", nil)}}, "kit@2.0.0")
	assert.Equal(t, []string{"a"}, members(kept.Lines["v1"]))
}

// A line an installer keeps deprecated installs without the definitions the
// crate's other lines replace: its Applications resolve to those.
func TestDecideLeavesWhatTheCrateReplacesOutOfADeprecatedLine(t *testing.T) {
	trait := keepDefReplacing(t, "c", "kit/v1/c")
	trait["kind"] = "TraitDefinition"
	parsed := &Crate{Name: "kit", Version: "2.0.0", Lines: map[string]Line{
		"v1": {APIVersion: "v1", Enabled: true, Definitions: []map[string]interface{}{keepDef("a"), keepDef("b"), keepDef("c")}},
		"v2": {APIVersion: "v2", Enabled: true, Definitions: []map[string]interface{}{keepDefReplacing(t, "a", "kit/v1/a"), trait}},
	}}
	decided, err := Decide(context.Background(), parsed, Install{Lines: map[string]bool{"v1": false}, Deprecated: map[string]string{"v1": "addon:x@2.0.0"}}, nil)
	require.NoError(t, err)
	require.True(t, decided.Lines["v1"].Enabled)
	assert.Equal(t, []string{"b", "c"}, members(decided.Lines["v1"]), "a replacement of another kind does not stand in")

	decided, err = Decide(context.Background(), parsed, Install{}, nil)
	require.NoError(t, err)
	assert.Equal(t, []string{"a", "b", "c"}, members(decided.Lines["v1"]), "a line the crate enables installs whole")
}
