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

	"cuelang.org/go/cue"
	"github.com/getkin/kin-openapi/openapi3"
	"github.com/stretchr/testify/require"
)

// enumOf is a parameter of one enum of n values that two `if`s read alone.
func enumOf(n int) string {
	values := make([]string, n)
	for i := range values {
		values[i] = fmt.Sprintf("%q", fmt.Sprintf("v%d", i))
	}
	return fmt.Sprintf("parameter: {\n\ttype: %s\n\tif type == \"v0\" {a: string}\n\tif type == \"v1\" {b: int}\n}\n",
		strings.Join(values, " | "))
}

// The combinations cap is for discriminators an `if` reads together; a single
// enum costs one evaluation per value, which only the fills budget bounds.
func TestSingleLargeEnumKeepsItsBranches(t *testing.T) {
	for _, n := range []int{maxDiscriminatorCombinations, maxDiscriminatorCombinations + 1, 300} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			val, src, err := compilePruned(context.Background(), enumOf(n), "parameter")
			require.NoError(t, err)
			_, err = BuildFieldContext(context.Background(), val.LookupPath(cue.ParsePath("parameter")), src)
			require.NoError(t, err, "a single enum is not refused for its size")

			ps, err := GenerateParameterSchemas(context.Background(), enumOf(n))
			require.NoError(t, err)
			require.Len(t, ps.OpenAPI.OneOf, n, "the enum keeps a oneOf branch per value")
			require.Equal(t, "type", ps.OpenAPI.Discriminator.PropertyName)
			require.Equal(t, []string{"a"}, ps.OpenAPI.OneOf[0].Value.Required)
			require.Equal(t, []string{"b"}, ps.OpenAPI.OneOf[1].Value.Required)
		})
	}
}

func TestDiscriminatorCombinationsBoundary(t *testing.T) {
	enum := func(n int) *discriminator {
		d := &discriminator{ref: "e", path: cue.ParsePath("e")}
		for i := 0; i < n; i++ {
			d.values = append(d.values, i)
		}
		return d
	}
	t.Run("exactly the cap is evaluated", func(t *testing.T) {
		w := &walker{}
		require.True(t, w.budget([]*discriminator{enum(16), enum(16)}))
		require.NoError(t, w.err)
	})
	t.Run("one over is refused", func(t *testing.T) {
		w := &walker{}
		require.False(t, w.budget([]*discriminator{enum(16), enum(16), enum(2)}))
		require.ErrorIs(t, w.err, ErrSchemaBudget)
		require.Contains(t, w.err.Error(), "an if reads 3 fields together")
	})
	t.Run("a single discriminator is charged only against the fills", func(t *testing.T) {
		w := &walker{}
		require.True(t, w.budget([]*discriminator{enum(maxDiscriminatorCombinations * 4)}))
		require.Equal(t, maxDiscriminatorCombinations*4, w.fills)
	})
}

func TestSchemaFillsBoundary(t *testing.T) {
	bools := &discriminator{ref: "b", path: cue.ParsePath("b"), values: []any{true, false}}
	t.Run("exactly the budget is evaluated", func(t *testing.T) {
		w := &walker{fills: maxSchemaFills - 2}
		require.True(t, w.budget([]*discriminator{bools}))
		require.Equal(t, maxSchemaFills, w.fills)
		require.NoError(t, w.err)
	})
	t.Run("one over is refused", func(t *testing.T) {
		w := &walker{fills: maxSchemaFills - 1}
		require.False(t, w.budget([]*discriminator{bools}))
		require.ErrorIs(t, w.err, ErrSchemaBudget)
		require.Contains(t, w.err.Error(), fmt.Sprint(maxSchemaFills))
	})
	t.Run("a whole walk stops one fill past the budget", func(t *testing.T) {
		// An enum read alone costs one fill per value, each weighed by the
		// template's size: a walk left exactly its charge completes, one left
		// a unit less stops.
		val, src, err := compilePruned(context.Background(), enumOf(64), "parameter")
		require.NoError(t, err)
		param := val.LookupPath(cue.ParsePath("parameter"))
		w := newWalker(context.Background(), param, src)
		w.field("", param, cue.Path{}, nil, 0)
		require.NoError(t, w.err)
		charge := w.fills
		require.Equal(t, 64*(1+len(src)/fillCostBytes), charge)

		w = newWalker(context.Background(), param, src)
		w.fills = maxSchemaFills - charge
		w.field("", param, cue.Path{}, nil, 0)
		require.NoError(t, w.err)
		require.Equal(t, maxSchemaFills, w.fills)

		w = newWalker(context.Background(), param, src)
		w.fills = maxSchemaFills - charge + 1
		w.field("", param, cue.Path{}, nil, 0)
		require.ErrorIs(t, w.err, ErrSchemaBudget)
	})
}

// A fill re-evaluates the whole template, so its cost grows with the
// template: an enum of 3000 values read alone, one fill each, took 26s when
// every fill counted one.
func TestLargeTemplatesAreChargedByTheirSize(t *testing.T) {
	start := time.Now()
	ps, err := GenerateParameterSchemas(context.Background(), enumOf(3000))
	elapsed := time.Since(start)
	require.NoError(t, err, "past the budget the template falls back to its flattened form")
	require.Empty(t, ps.OpenAPI.OneOf, "the flattened form has no branches")
	require.NotNil(t, ps.OpenAPI.Properties["a"], "the conditional fields are still listed")
	require.Less(t, elapsed, 20*time.Second)
	// The schema itself says its conditions were flattened, and why, so whoever reads it (VelaUX,
	// vela show, the schema ConfigMap) can tell missing branches from a template without any.
	marker, ok := ps.OpenAPI.Extensions[ExtensionConditionsFlattened].(string)
	require.True(t, ok, "no %s marker on a flattened schema", ExtensionConditionsFlattened)
	require.Contains(t, marker, "parameter schema generation exceeded its budget")
	raw, err := ps.OpenAPI.MarshalJSON()
	require.NoError(t, err)
	require.Contains(t, string(raw), ExtensionConditionsFlattened)

	// A schema read in full carries no marker.
	full, err := GenerateParameterSchemas(context.Background(), enumOf(3))
	require.NoError(t, err)
	require.NotContains(t, full.OpenAPI.Extensions, ExtensionConditionsFlattened)
}

// A SourceDefinition is flattened as a whole, its `schema` with its parameter, so the output
// schema stored beside the parameter schema carries the marker too: whoever reads it alone can
// tell that its conditional branches were dropped.
func TestFlattenedSourceSchemasMarkTheOutput(t *testing.T) {
	template := enumOf(3000) + "schema: {\n\tkind: \"a\" | \"b\"\n\tif kind == \"a\" {extra: int}\n}\n"
	ss, err := GenerateSourceSchemas(context.Background(), template)
	require.NoError(t, err, "past the budget the template falls back to its flattened form")
	require.NotNil(t, ss.Output)
	require.NotNil(t, ss.Output.Properties["extra"], "the output's conditional field is still listed")
	for name, s := range map[string]*openapi3.Schema{"parameter": ss.Parameter.OpenAPI, "output": ss.Output} {
		marker, ok := s.Extensions[ExtensionConditionsFlattened].(string)
		require.True(t, ok, "no %s marker on the flattened %s schema", ExtensionConditionsFlattened, name)
		require.Contains(t, marker, "parameter schema generation exceeded its budget")
	}

	full, err := GenerateSourceSchemas(context.Background(), enumOf(3)+"schema: {kind: string}\n")
	require.NoError(t, err)
	require.NotContains(t, full.Output.Extensions, ExtensionConditionsFlattened, "a schema read in full carries no marker")
}

// manyObjects is a parameter whose discriminators an `if` of its own reads,
// beside n objects, nested depth deep, that hold no `if` at all.
func manyObjects(discs string, cond string, n, depth int) string {
	var b strings.Builder
	b.WriteString("parameter: {\n" + discs + "\n\tif " + cond + " {x: string}\n")
	for i := 0; i < n; i++ {
		fmt.Fprintf(&b, "\to%d: ", i)
		for d := 1; d < depth; d++ {
			fmt.Fprintf(&b, "{n%d: string, c: ", d)
		}
		b.WriteString("{f: string}")
		b.WriteString(strings.Repeat("}", depth-1))
		b.WriteString("\n")
	}
	b.WriteString("}\n")
	return b.String()
}

// Every nested object re-evaluated each discriminator of its enclosing objects,
// each a fill of the whole template, though nothing in it could read one: 2000
// plain objects beside a four-value enum and two bools took two minutes.
func TestObjectsWithoutConditionsDoNotReevaluateTheirAncestors(t *testing.T) {
	cases := map[string]string{
		"2000 objects beside an enum and two bools": manyObjects(
			"\tmode: \"a\" | \"b\" | \"c\" | \"d\"\n\tb1: bool\n\tb2: bool", `mode == "a" && b1 && b2`, 2000, 1),
		"400 objects three deep beside an enum of 8 and a bool": manyObjects(
			"\tmode: \"a\" | \"b\" | \"c\" | \"d\" | \"e\" | \"f\" | \"g\" | \"h\"\n\tb1: bool", `mode == "a" && b1`, 400, 3),
	}
	for name, tmpl := range cases {
		t.Run(name, func(t *testing.T) {
			start := time.Now()
			val, src, err := compilePruned(context.Background(), tmpl, "parameter")
			require.NoError(t, err)
			w := newWalker(context.Background(), val.LookupPath(cue.ParsePath("parameter")), src)
			f := w.field("", w.root, cue.Path{}, nil, 0)
			elapsed := time.Since(start)
			require.NoError(t, w.err)
			x := fieldNamed(f.Fields, "x")
			require.NotNil(t, x)
			require.NotEmpty(t, x.Conditions, "the parameter's own condition is still read")
			require.Less(t, w.fills/w.fillCost, 100, "the plain objects cost no fills")
			// Generous for a loaded machine: under a second here, and 35s and
			// 114s before.
			require.Less(t, elapsed, 5*time.Second)
		})
	}
}

// The objects an ancestor's discriminator can change are still re-evaluated:
// those with an `if` of their own, those an `if` of an ancestor writes into,
// and those an `if` in a definition reaches.
func TestAncestorDiscriminatorsStillReachConditionalObjects(t *testing.T) {
	cases := map[string]struct {
		src  string
		path []string
		want []string
	}{
		"an if in the object": {
			src:  `parameter: {mode: "s" | "a", storage: {size: string, if mode == "a" {iops: int}}}`,
			path: []string{"storage", "iops"}, want: []string{"../mode"},
		},
		"an if of the enclosing object writing into it": {
			src:  `parameter: {mode: "s" | "a", storage: {size: string}, if mode == "a" {storage: iops: int}}`,
			path: []string{"storage", "iops"}, want: []string{"../mode"},
		},
		"an if writing two levels down": {
			src:  `parameter: {mode: "s" | "a", s: {t: {size: string}}, if mode == "a" {s: t: iops: int}}`,
			path: []string{"s", "t", "iops"}, want: []string{"../../mode"},
		},
		"an if nested in another writing into it": {
			src:  `parameter: {mode: "s" | "a", on: bool, storage: {size: string}, if on {if mode == "a" {storage: iops: int}}}`,
			path: []string{"storage", "iops"}, want: []string{"../mode", "../on"},
		},
		"an if in a definition the object is": {
			src:  `parameter: {mode: "s" | "a", #S: {size: string, if mode == "a" {iops: int}}, storage: #S}`,
			path: []string{"storage", "iops"}, want: []string{"../mode"},
		},
		"a for in the object": {
			src:  `parameter: {mode: "s" | "a", storage: {size: string, for k in ["q"] if mode == "a" {(k): int}}}`,
			path: []string{"storage", "q"}, want: []string{"../mode"},
		},
		"inside a list item": {
			src:  `parameter: {mode: "s" | "a", ports: [...{port: int, if mode == "a" {name: string}}]}`,
			path: []string{"ports", "name"}, want: []string{"../mode"},
		},
		"inside a map value": {
			src:  `parameter: {mode: "s" | "a", m: [string]: {port: int, if mode == "a" {name: string}}}`,
			path: []string{"m", "name"}, want: []string{"../mode"},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			var keys []string
			for _, c := range conditionsOf(t, generate(t, tc.src).UI, tc.path...) {
				keys = append(keys, c.JSONKey)
			}
			require.Equal(t, tc.want, keys)
		})
	}
}

func fieldNamed(fields []*Field, name string) *Field {
	for _, f := range fields {
		if f.Name == name {
			return f
		}
	}
	return nil
}

// A schema generated from the flattened template says so, with the budget
// error, so a caller can log that the definition lost its conditions.
func TestFlattenedSchemasCarryTheirReason(t *testing.T) {
	ps, err := GenerateParameterSchemas(context.Background(), conjunctionOf(32))
	require.NoError(t, err)
	require.ErrorIs(t, ps.Flattened, ErrSchemaBudget)

	ps, err = GenerateParameterSchemas(context.Background(), conjunctionOf(4))
	require.NoError(t, err)
	require.NoError(t, ps.Flattened, "a schema read in full is not flattened")

	ss, err := GenerateSourceSchemas(context.Background(), conjunctionOf(32)+"schema: {}\n")
	require.NoError(t, err)
	require.ErrorIs(t, ss.Parameter.Flattened, ErrSchemaBudget)

	ps, err = GenerateParameterSchemasAt(context.Background(), "template: "+conjunctionOf(32), "template")
	require.NoError(t, err)
	require.ErrorIs(t, ps.Flattened, ErrSchemaBudget)
}
