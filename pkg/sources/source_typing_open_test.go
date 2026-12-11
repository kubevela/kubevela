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

package sources

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

// A validation's resources need pruning only once something in it was typed:
// until then it renders the concrete values a real render does.
func TestRenderMayBeOpen(t *testing.T) {
	require.False(t, RenderMayBeOpen(context.Background()), "a real render")
	//lint:ignore SA1012 RenderMayBeOpen documents a nil context as allowed; this checks it.
	require.False(t, RenderMayBeOpen(nil), "no context") //nolint:staticcheck // as above

	ctx := WithTypeOnly(context.Background())
	require.False(t, RenderMayBeOpen(ctx), "a validation that typed nothing")
	require.True(t, OpenParams(ctx), "its properties are still rendered as CUE")

	_, typed, err := ParamsAsCUEReportingTypes(map[string]any{"replicas": 2, "meta": map[string]any{"team": "billing"}})
	require.NoError(t, err)
	require.False(t, typed, "plain values carry no type")
	_, typed, err = ParamsAsCUEReportingTypes(map[string]any{"meta": map[string]any{"team": CUEType("string")}})
	require.NoError(t, err)
	require.True(t, typed, "a nested type is reported")
	_, typed, err = ParamsAsCUEReportingTypes(map[string]any{"ports": []any{CUEType("int")}})
	require.NoError(t, err)
	require.True(t, typed, "a type in a list is reported")

	derived := context.WithValue(ctx, struct{ k string }{"other"}, 1)
	MarkTyped(derived)
	require.True(t, RenderMayBeOpen(ctx), "marking a derived context marks the validation it belongs to")

	require.True(t, RenderMayBeOpen(WithOpenValues(WithTypeOnly(context.Background()))), "a validation whose context is open")
	require.True(t, RenderMayBeOpen(WithComponentPlaceholders(context.Background())), "a placeholder dry-run")

	other := WithTypeOnly(context.Background())
	require.False(t, RenderMayBeOpen(other), "each validation starts closed")
	MarkTyped(context.Background())
	require.False(t, RenderMayBeOpen(context.Background()), "marking a real render does nothing")
}
