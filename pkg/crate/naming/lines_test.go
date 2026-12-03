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

package naming

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSelectLines(t *testing.T) {
	sel, err := SelectLines([]string{"v2"}, nil)
	require.NoError(t, err)
	assert.Equal(t, map[string]bool{AllLines: false, "v2": true}, sel, "onlyLines turns every other line off")

	sel, err = SelectLines(nil, []string{"v1alpha1"})
	require.NoError(t, err)
	assert.Equal(t, map[string]bool{"v1alpha1": false}, sel, "skipLines leaves every other line to the crate")

	sel, err = SelectLines(nil, nil)
	require.NoError(t, err)
	assert.Nil(t, sel)

	_, err = SelectLines([]string{"v2"}, []string{"v1"})
	require.ErrorContains(t, err, "onlyLines and skipLines cannot be set together")

	_, err = SelectLines(nil, []string{"*"})
	require.ErrorContains(t, err, `skipLines names "*", which is not a line`)
}

func TestSkippedLines(t *testing.T) {
	assert.Equal(t, []string{"v1", "v3"}, SkippedLines(map[string]bool{"v3": false, "v2": true, "v1": false}))
	assert.Nil(t, SkippedLines(map[string]bool{"v2": true}))
}
