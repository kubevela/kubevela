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

package schema

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"cuelang.org/go/cue"
	"github.com/stretchr/testify/require"
)

// Skipping the objects no comprehension writes into changes no shipped
// definition's schema: each is walked with the gate and with every object
// re-evaluating its ancestors' discriminators, and the two must agree.
func TestReachGateKeepsShippedSchemas(t *testing.T) {
	const root = "../../vela-templates/definitions"
	walked, gated := 0, 0
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".cue") || strings.HasSuffix(p, "_test.cue") {
			return err
		}
		//nolint:gosec // the shipped definitions under test
		raw, err := os.ReadFile(p)
		require.NoError(t, err)
		tmpl, ok, err := definitionTemplate(string(raw))
		require.NoError(t, err, p)
		if !ok {
			return nil
		}
		val, src, err := compilePruned(context.Background(), tmpl, "parameter")
		require.NoError(t, err, p)
		param := val.LookupPath(cue.ParsePath("parameter"))
		if !param.Exists() {
			return nil
		}
		render := func(gate bool) string {
			w := newWalker(context.Background(), param, src)
			if w.gated && len(w.scopeReach) > 0 {
				// Only a definition with scoped comprehensions shows anything.
				gated++
			}
			w.gated = w.gated && gate
			f := w.field("", param, cue.Path{}, nil, 0)
			require.NoError(t, w.err, p)
			out, err := json.Marshal(map[string]any{"openapi": f.OpenAPI(), "ui": f.UIParameters()})
			require.NoError(t, err, p)
			return string(out)
		}
		require.Equal(t, render(false), render(true), "%s: the gate changes the schema", p)
		walked++
		return nil
	})
	require.NoError(t, err)
	require.GreaterOrEqual(t, walked, 100, "the shipped definitions are found")
	require.Greater(t, gated, 0, "some shipped definitions are gated")
}
