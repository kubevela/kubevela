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

	"github.com/oam-dev/kubevela/pkg/crate/naming"
)

// onlyLines never turns on a line the crate leaves out.
func TestDecideOnlyLinesNeverForcesALineOn(t *testing.T) {
	sel, err := naming.SelectLines([]string{"v1", "v2"}, nil)
	require.NoError(t, err)
	c := &Crate{Name: "kit", Version: "1.0.0", Lines: map[string]Line{
		"v1": {APIVersion: "v1", Enabled: false},
		"v2": {APIVersion: "v2", Enabled: true},
		"v3": {APIVersion: "v3", Enabled: true},
	}}
	decided, err := Decide(t.Context(), c, Install{Lines: sel}, nil)
	require.NoError(t, err)
	assert.False(t, decided.Lines["v1"].Enabled)
	assert.True(t, decided.Lines["v2"].Enabled)
	assert.False(t, decided.Lines["v3"].Enabled)
}
