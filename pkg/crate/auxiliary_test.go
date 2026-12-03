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
)

// A crate without its auxiliary keeps its lines and definitions, and the
// crate it came from is left as it was, since a fetched crate is shared.
func TestWithoutAuxiliary(t *testing.T) {
	def := map[string]interface{}{"kind": "ComponentDefinition"}
	parsed := &Crate{
		Name:      "s3",
		Auxiliary: []map[string]interface{}{{"kind": "CompositeResourceDefinition"}},
		Lines: map[string]Line{
			"v1": {APIVersion: "v1", Enabled: true, Auxiliary: []map[string]interface{}{{"kind": "Composition"}}, Definitions: []map[string]interface{}{def}},
			"v2": {APIVersion: "v2"},
		},
	}

	out := WithoutAuxiliary(parsed)

	assert.Empty(t, out.Auxiliary)
	assert.Empty(t, out.Lines["v1"].Auxiliary)
	assert.True(t, out.Lines["v1"].Enabled)
	assert.Equal(t, []map[string]interface{}{def}, out.Lines["v1"].Definitions)
	assert.Contains(t, out.Lines, "v2")

	assert.Len(t, parsed.Auxiliary, 1)
	assert.Len(t, parsed.Lines["v1"].Auxiliary, 1)
}
