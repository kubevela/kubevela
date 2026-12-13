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

package cachekey

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// Every use of context must be a read Infer can attribute to a keyed dimension. A form it cannot
// see through (the whole context bound to another name, indexed directly, parenthesised, or
// iterated) is refused, not treated as no read: a missed dimension lets two Applications share
// one cached value.
func TestInferRefusesContextItCannotAttribute(t *testing.T) {
	rules, err := LoadRules()
	require.NoError(t, err)
	for name, template := range map[string]string{
		"aliased":              "schema: {v: string}\n_c: context\noutput: {v: _c.namespace}\n",
		"let":                  "schema: {v: string}\nlet c = context\noutput: {v: c.namespace}\n",
		"embedded":             "schema: {v: string}\n_s: {context}\noutput: {v: _s.namespace}\n",
		"indexed":              "schema: {v: string}\noutput: {v: context[\"namespace\"]}\n",
		"parenthesised":        "schema: {v: string}\noutput: {v: (context).namespace}\n",
		"iterated":             "schema: {v: string}\noutput: {v: \"x\", for k, x in context {(k): x}}\n",
		"interpolated":         "schema: {v: string}\noutput: {v: \"\\(context)\"}\n",
		"in a list":            "schema: {v: string}\n_l: [context]\noutput: {v: _l[0].namespace}\n",
		"label alias":          "schema: {v: string}\nC=\"context\": _\noutput: {v: C.namespace}\n",
		"ident alias":          "schema: {v: string}\nC=context: _\noutput: {v: C.namespace}\n",
		"dynamic alias":        "schema: {v: string}\nC=(\"context\"): _\noutput: {v: C.namespace}\n",
		"interpolated label":   "schema: {v: string}\n_n: \"con\"\n\"\\(_n)text\": _\noutput: {v: \"x\"}\n",
		"embedded alias":       "schema: {v: string}\n{C=\"context\": _, output: {v: C.namespace}}\n",
		"alias under if":       "schema: {v: string}\nif true {C=\"context\": _}\noutput: {v: \"x\"}\n",
		"alias under for":      "schema: {v: string}\nfor _ in [1] {C=(\"context\"): _}\noutput: {v: \"x\"}\n",
		"nested embedding":     "schema: {v: string}\nif true {{C=\"context\": _}}\noutput: {v: \"x\"}\n",
		"embedded computed":    "schema: {v: string}\n_n: \"con\"\n{\"\\(_n)text\": _}\noutput: {v: \"x\"}\n",
		"embedded definition":  "schema: {v: string}\n#D: {C=\"context\": _, output: {v: C.namespace}}\n#D\n",
		"embedded hidden":      "schema: {v: string}\n_h: {C=\"context\": _}\n_h\noutput: {v: \"x\"}\n",
		"embedded let":         "schema: {v: string}\nlet D = {C=\"context\": _}\nD\noutput: {v: \"x\"}\n",
		"embedded unification": "schema: {v: string}\n{a: 1} & {C=\"context\": _}\noutput: {v: \"x\"}\n",
		"embedded disjunction": "schema: {v: string}\n{a: 1} | {C=\"context\": _}\noutput: {v: \"x\"}\n",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Infer(template, rules)
			require.ErrorContains(t, err, "context must be read as context.<field>")
		})
	}

	// An embedding whose fields cannot be read from the template is refused as such.
	for name, template := range map[string]string{
		"call":     "schema: {v: string}\nclose({C=\"context\": _})\noutput: {v: \"x\"}\n",
		"literal":  "schema: {v: string}\n\"x\"\noutput: {v: \"x\"}\n",
		"imported": "import \"strings\"\nschema: {v: string}\nstrings\noutput: {v: \"x\"}\n",
	} {
		t.Run("embedded "+name, func(t *testing.T) {
			_, err := Infer(template, rules)
			require.ErrorContains(t, err, "a top-level embedding must be a struct literal, a comprehension, or a name the template declares")
		})
	}

	// A template may still name its own fields, aliased or computed, anywhere but at the top
	// level, where a field unifies with the context.
	_, err = Infer("schema: {v: string}\nout: {C=\"context\": \"x\", (\"k\"): C}\noutput: {v: context.namespace}\n", rules)
	require.NoError(t, err)
	_, err = Infer("schema: {v: string}\nO=out: {a: \"x\"}\noutput: {v: O.a + context.namespace}\n", rules)
	require.NoError(t, err, "an alias of another top-level field")
	_, err = Infer("schema: {v: string}\nif true {O=out: {a: \"x\"}}\noutput: {v: context.namespace}\n", rules)
	require.NoError(t, err, "an alias of another field under a comprehension")

	_, err = Infer("schema: {v: string}\n#D: {out: {a: \"x\"}}\n#D & {output: {v: context.namespace}}\n", rules)
	require.NoError(t, err, "an embedded definition that declares no context alias")

	// A field of a struct literal called context is the template's own, not the context.
	dims, err := Infer("schema: {v: string}\nout: {context: \"x\"}\noutput: {v: context.namespace}\n", rules)
	require.NoError(t, err)
	require.Len(t, dims, 1)
	require.Equal(t, "namespace", dims[0].String())
}

// $internal holds only the generated key and keyInputs. Anything else in it would be authored
// content that inference never scans, so it is refused.
func TestInferRefusesAnythingElseInInternal(t *testing.T) {
	rules, err := LoadRules()
	require.NoError(t, err)
	_, err = Infer("schema: {v: string}\n$internal: {key: \"k\", keyInputs: [], leak: context.namespace}\noutput: {v: $internal.leak}\n", rules)
	require.ErrorContains(t, err, "$internal may hold only key and keyInputs")

	dims, err := Infer("schema: {v: string}\n$internal: {key: \"k-\\(context.cluster)\", keyInputs: [\"cluster\"]}\noutput: {v: context.cluster}\n", rules)
	require.NoError(t, err, "the generated block itself is fine")
	require.Len(t, dims, 1)
}
