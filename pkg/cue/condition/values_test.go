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

package condition

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestValuesComputeFromTheParameters(t *testing.T) {
	v, err := ParseValues("metadata.cue: crates.kit", `{
	installer: parameter.installWith
	tag:       "v" + parameter.version
	size:      "small"
	features: llm: parameter.llm
}`, addonScope(t))
	require.NoError(t, err)
	assert.Equal(t, [][]string{{"installWith"}, {"llm"}, {"version"}}, v.Reads.Parameters)

	got, err := v.Eval(context.Background(), Inputs{Parameter: map[string]any{"installWith": "flux", "llm": true}})
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"installer": "flux", "tag": "v2.5.0", "size": "small", "features": map[string]any{"llm": true}}, got)
}

// A field reading a parameter left unset is left out, so the crate's own
// default applies.
func TestValuesLeaveOutAFieldReadingAnUnsetParameter(t *testing.T) {
	v, err := ParseValues("metadata.cue: crates.kit", `{size: "small", features: llm: parameter.llm}`, addonScope(t))
	require.NoError(t, err)
	got, err := v.Eval(context.Background(), Inputs{})
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"size": "small", "features": map[string]any{}}, got)
}

func TestValuesRefusals(t *testing.T) {
	cases := map[string]struct {
		src     string
		wantErr string
	}{
		"an undeclared parameter": {`{region: parameter.regoin}`, "metadata.cue: crates.kit: parameters: reads parameter.regoin, which the parameters do not declare"},
		"another root":            {`{region: context.cluster}`, "metadata.cue: crates.kit: parameters: may read only parameter; found context"},
		"not a struct":            {`parameter.version`, "metadata.cue: crates.kit: parameters: must be a struct"},
		"a comprehension":         {`{if parameter.llm {gpu: true}}`, "metadata.cue: crates.kit: parameters: write each value as a field, not as a comprehension or an embedded value"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := ParseValues("metadata.cue: crates.kit", tc.src, addonScope(t))
			require.Error(t, err)
			assert.Equal(t, tc.wantErr, err.Error())
		})
	}
}

func TestValuesThatAreNotConcreteFailNamingTheField(t *testing.T) {
	v, err := ParseValues("metadata.cue: crates.kit", `{size: string}`, addonScope(t))
	require.NoError(t, err)
	_, err = v.Eval(context.Background(), Inputs{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "metadata.cue: crates.kit: parameters: size: incomplete value string")
}
