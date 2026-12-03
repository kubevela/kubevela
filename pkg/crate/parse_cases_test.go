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
	"testing/fstest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseCrateRefusesABrokenParameterSchema(t *testing.T) {
	fsys := crossplaneFS("")
	fsys["_crate.cue"] = &fstest.MapFile{Data: []byte("crate: \"crossplane\"\nversion: \"1.0.0\"\nparameter: {major: int & string}\n")}
	_, err := ParseCrate(fsys)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "parse crate: _crate.cue: parameter:")
}

func TestParseCrateRefusesACrateEnabledThatIsNotABool(t *testing.T) {
	_, err := ParseCrate(crossplaneFS("enabled: 3\n"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "parse crate: enabled in _crate.cue must be a bool or a condition, found 3")
}

func TestParseCrateReadsALiteralCrateEnabled(t *testing.T) {
	parsed, err := ParseCrate(crossplaneFS("enabled: false\n"))
	require.NoError(t, err)
	assert.True(t, parsed.Disabled)
	assert.Nil(t, parsed.Condition)
}

func TestReadEnabledReportsAnUnreadableFile(t *testing.T) {
	_, _, err := readEnabled(fstest.MapFS{}, "v1/_version.cue", conditionScope(nil))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "v1/_version.cue")
}
