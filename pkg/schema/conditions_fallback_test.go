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
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/stretchr/testify/require"
)

// generateWithin runs GenerateParameterSchemas on template, failing the test past a time bound.
func generateWithin(t *testing.T, template string) (*ParameterSchemas, error) {
	t.Helper()
	var ps *ParameterSchemas
	err := runWithin(t, func(ctx context.Context) (err error) {
		ps, err = GenerateParameterSchemas(ctx, template)
		return err
	})
	return ps, err
}

// runWithin runs f under a context it cancels if f does not return within a generous bound,
// waiting for f to stop before failing the test, so no worker outlives it.
func runWithin(t *testing.T, f func(ctx context.Context) error) error {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	done := make(chan error, 1)
	go func() { done <- f(ctx) }()
	select {
	case err := <-done:
		return err
	case <-time.After(60 * time.Second):
		cancel()
		<-done
		t.Fatal("schema generation did not finish within its budget")
		return nil
	}
}

func schemaAccepts(t *testing.T, s *openapi3.Schema, v map[string]any) {
	t.Helper()
	require.NoError(t, s.VisitJSON(v), "the schema refuses %v", v)
}

// A template whose conditional fields take more evaluations to read than the generator spends
// gets a schema with those fields as optional, unconditional properties of their declared types,
// not a bare object.
func TestOverBudgetConditionalFieldsKeepTheirTypes(t *testing.T) {
	ps, err := generateWithin(t, conjunctionOf(32))
	require.NoError(t, err)
	s := ps.OpenAPI
	require.NotNil(t, s.Properties["x"], "the conditional field is in the schema: %v", s.Properties)
	require.True(t, s.Properties["x"].Value.Type.Is(openapi3.TypeString))
	require.NotContains(t, s.Required, "x", "the conditional field is optional")
	for i := 0; i < 32; i++ {
		b := s.Properties[fmt.Sprintf("b%d", i)]
		require.NotNil(t, b, "b%d is in the schema", i)
		require.True(t, b.Value.Type.Is(openapi3.TypeBoolean))
	}
	require.Empty(t, s.OneOf)
	require.Empty(t, s.AllOf)

	// Every value the template takes is accepted: with the condition met and not.
	all := func(v bool) map[string]any {
		out := map[string]any{}
		for i := 0; i < 32; i++ {
			out[fmt.Sprintf("b%d", i)] = v
		}
		return out
	}
	met := all(true)
	met["x"] = "set"
	schemaAccepts(t, s, met)
	schemaAccepts(t, s, all(false))
	require.Error(t, s.VisitJSON(map[string]any{"b0": "not a bool"}), "declared types still apply")
}

// A field more than one flattened body declares, or one the struct declares as well, is not
// narrowed to any one body's type: the fallback refuses nothing a branch accepts.
func TestOverBudgetFallbackIsPermissive(t *testing.T) {
	var b strings.Builder
	b.WriteString("parameter: {\n\tz: string\n")
	terms := make([]string, 32)
	negated := make([]string, 32)
	for i := range terms {
		fmt.Fprintf(&b, "\tb%d: bool\n", i)
		terms[i] = fmt.Sprintf("b%d", i)
		negated[i] = "!" + terms[i]
	}
	fmt.Fprintf(&b, "\tif %s {\n\t\tz: \"fixed\"\n\t\ty: int\n\t\tif b0 {w: string}\n\t}\n", strings.Join(terms, " && "))
	fmt.Fprintf(&b, "\tif %s {\n\t\ty: string\n\t}\n}\n", strings.Join(negated, " && "))

	ps, err := generateWithin(t, b.String())
	require.NoError(t, err)
	s := ps.OpenAPI
	require.NotNil(t, s.Properties["y"])
	require.NotNil(t, s.Properties["w"], "a nested body is flattened too")
	require.True(t, s.Properties["w"].Value.Type.Is(openapi3.TypeString))
	require.True(t, s.Properties["z"].Value.Type.Is(openapi3.TypeString))
	for _, extra := range []map[string]any{{"y": 1}, {"y": "s"}, {"z": "fixed"}, {"z": "other"}, {"w": "s"}} {
		v := map[string]any{"z": "base"}
		for i := 0; i < 32; i++ {
			v[fmt.Sprintf("b%d", i)] = i%2 == 0
		}
		for k, x := range extra {
			v[k] = x
		}
		schemaAccepts(t, s, v)
	}
}

// A conditional parameter field the template adds from a top-level `if` is flattened too, so an
// over-budget template of that shape still gets a schema with the field's declared type.
func TestOverBudgetTopLevelConditionalFieldsKeepTheirTypes(t *testing.T) {
	var b strings.Builder
	b.WriteString("parameter: {\n")
	terms := make([]string, 32)
	for i := range terms {
		fmt.Fprintf(&b, "\tb%d: *false | bool\n", i)
		terms[i] = fmt.Sprintf("parameter.b%d", i)
	}
	fmt.Fprintf(&b, "}\nif %s {\n\tparameter: x: string\n}\n", strings.Join(terms, " && "))
	ps, err := generateWithin(t, b.String())
	require.NoError(t, err)
	s := ps.OpenAPI
	require.NotNil(t, s.Properties["x"], "the conditional field is in the schema: %v", s.Properties)
	require.True(t, s.Properties["x"].Value.Type.Is(openapi3.TypeString))
	require.NotContains(t, s.Required, "x")
	require.NotNil(t, s.Properties["b31"])
}
