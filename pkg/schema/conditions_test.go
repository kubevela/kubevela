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

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	uischema "github.com/oam-dev/kubevela/pkg/utils/schema"
)

func TestGenerateConjunctiveConditions(t *testing.T) {
	cases := map[string]struct {
		src  string
		path []string
		want []uischema.Condition
	}{
		"joined by &&": {
			src:  `parameter: {kind: "a" | "b", enabled: bool, if kind == "a" && enabled {x: string}}`,
			path: []string{"x"},
			want: []uischema.Condition{{JSONKey: "kind", Value: "a"}, {JSONKey: "enabled", Value: true}},
		},
		"with a presence condition": {
			src:  `parameter: {kind: "a" | "b", tls?: {secret: string}, if kind == "a" if tls != _|_ {x: string}}`,
			path: []string{"x"},
			want: []uischema.Condition{{JSONKey: "kind", Value: "a"}, {JSONKey: "tls", Op: "!=", Value: nil}},
		},
		"in nested ifs": {
			src:  `parameter: {kind: "a" | "b", enabled: bool, if kind == "a" {if enabled {x: string}}}`,
			path: []string{"x"},
			want: []uischema.Condition{{JSONKey: "kind", Value: "a"}, {JSONKey: "enabled", Value: true}},
		},
		"over several values": {
			src:  `parameter: {kind: "a" | "b" | "c", enabled: bool, if kind != "c" && enabled {x: string}}`,
			path: []string{"x"},
			want: []uischema.Condition{{JSONKey: "kind", Op: "in", Value: []any{"a", "b"}}, {JSONKey: "enabled", Value: true}},
		},
		"with a field one side brings alone": {
			src:  `parameter: {kind: "a" | "b", enabled: bool, if enabled {y: string}, if kind == "a" && enabled {x: string}}`,
			path: []string{"y"},
			want: []uischema.Condition{{JSONKey: "enabled", Value: true}},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			ps := generate(t, tc.src)
			assert.Equal(t, tc.want, conditionsOf(t, ps.UI, tc.path...))
			for _, b := range ps.OpenAPI.OneOf {
				assert.NotContains(t, b.Value.Required, "x", "no single value brings x")
			}
		})
	}
}

func TestGenerateDisjunctiveConditionsStayApart(t *testing.T) {
	for name, src := range map[string]string{
		"joined by ||":       `parameter: {kind: "a" | "b", enabled: bool, if kind == "a" || enabled {x: string}}`,
		"a negated &&":       `parameter: {kind: "a" | "b", enabled: bool, if !(kind == "a" && enabled) {x: string}}`,
		"|| inside a nested": `parameter: {kind: "a" | "b", enabled: bool, mode: "p" | "q", if kind == "a" {if enabled || mode == "p" {x: string}}}`,
	} {
		t.Run(name, func(t *testing.T) {
			ps := generate(t, src)
			assert.NotContains(t, ps.OpenAPI.Required, "x", "x exists only for some values")
			for _, p := range ps.UI {
				assert.NotEqual(t, "x", p.JSONKey, "an if that is not a conjunction is not read as one")
			}
		})
	}
}

func TestGenerateManyDiscriminators(t *testing.T) {
	var b strings.Builder
	b.WriteString("parameter: {\n")
	for i := 0; i < 20; i++ {
		fmt.Fprintf(&b, "\tflag%d: *false | bool\n\tif flag%d {extra%d: string}\n", i, i, i)
	}
	b.WriteString("}")
	ps := generate(t, b.String())
	assert.Equal(t, []uischema.Condition{{JSONKey: "flag19", Value: true}}, uiParam(t, ps.UI, "extra19").Conditions)
	assert.Len(t, ps.OpenAPI.AllOf, 20)
}

func TestGenerateListInsideADisjunctionBesideAnIf(t *testing.T) {
	ps := generate(t, `parameter: {mode: "a" | "b", cfg: *{x: string} | {items: [...{n: string}]}, if mode == "a" {y: string}}`)
	assert.Equal(t, []uischema.Condition{{JSONKey: "mode", Value: "a"}}, uiParam(t, ps.UI, "y").Conditions)
	assert.Empty(t, uiParam(t, ps.UI, "cfg").Conditions, "the disjunction is there for every mode")
}

func TestGenerateFieldsInsideAConditionalStructCarryNoConditionOfTheirOwn(t *testing.T) {
	ps := generate(t, `parameter: {provider: *"aws" | "gcp" | "other", if provider == "aws" {aws: {region?: string}}}`)
	aws := uiParam(t, ps.UI, "aws")
	assert.Equal(t, []uischema.Condition{{JSONKey: "provider", Value: "aws"}}, aws.Conditions)
	assert.Empty(t, uiParam(t, aws.SubParameters, "region").Conditions, "region shows wherever aws does")
}

func TestGenerateAtAClosedBranchCarriesNoConditionOfItsOwn(t *testing.T) {
	src := `template: {
	output: {if parameter.promotion.vars != _|_ {vars: parameter.promotion.vars}}
	parameter: {
		promotion?: close({gitops: {repoURL: string}, vars?: [...string]}) | close({task: {name: string}})
	}
}`
	ps, err := GenerateParameterSchemasAt(context.Background(), src, "template")
	require.NoError(t, err)
	promotion := uiParam(t, ps.UI, "promotion")
	gitops := uiParam(t, promotion.SubParameters, "gitops")
	assert.Empty(t, gitops.Conditions, "an unpruned template reads output's if as well")
	assert.Empty(t, uiParam(t, gitops.SubParameters, "repoURL").Conditions)
}

func TestGenerateChoicesSeveralBranchesDeclare(t *testing.T) {
	const owner = `
	// +ui:optionLabel=pod:The workload's own identity
	// +ui:optionLabel=operator:The KEDA operator's identity
	owner?: "pod" | "operator"`
	cases := map[string]struct {
		src   string
		conds []uischema.Condition
	}{
		"in one branch": {
			src:   `parameter: {kind: "a" | "b" | "c", if kind == "a" {` + owner + `}}`,
			conds: []uischema.Condition{{JSONKey: "kind", Value: "a"}},
		},
		"in some branches": {
			src:   `parameter: {kind: "a" | "b" | "c", if kind == "a" {` + owner + `}, if kind == "b" {` + owner + `}}`,
			conds: []uischema.Condition{{JSONKey: "kind", Op: "in", Value: []any{"a", "b"}}},
		},
		"in every branch": {
			src: `parameter: {kind: "a" | "b", if kind == "a" {` + owner + `}, if kind == "b" {` + owner + `}}`,
		},
		"in every branch, with a default": {
			src: `parameter: {kind: *"a" | "b", if kind == "a" {` + owner + `}, if kind == "b" {` + owner + `}}`,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			ps := generate(t, tc.src)
			require.Contains(t, ps.OpenAPI.Properties, "owner")
			assert.Equal(t, []any{"pod", "operator"}, ps.OpenAPI.Properties["owner"].Value.Enum)
			p := uiParam(t, ps.UI, "owner")
			assert.Equal(t, "Select", p.UIType)
			assert.Equal(t, []uischema.Option{{Label: "Pod", Value: "pod"}, {Label: "Operator", Value: "operator"}}, p.Validate.Options)
			assert.Equal(t, tc.conds, p.Conditions)
			require.NotNil(t, p.Style)
			assert.Equal(t, map[string]string{"pod": "The workload's own identity", "operator": "The KEDA operator's identity"}, p.Style.OptionLabels)
		})
	}
}

func TestGenerateDifferentChoicesInEachBranch(t *testing.T) {
	ps := generate(t, `parameter: {
	kind: "a" | "b" | "c"
	if kind == "a" {
		// +ui:optionLabel=pod:Pod
		owner?: "pod" | "operator"
	}
	if kind == "b" {
		// +ui:optionLabel=x:X
		owner?: "x" | "y"
	}
}`)
	var got []*uischema.UIParameter
	for _, p := range ps.UI {
		if p.JSONKey == "owner" {
			got = append(got, p)
		}
	}
	require.Len(t, got, 2, "one field per set of choices, each shown where it applies")
	assert.Equal(t, []uischema.Condition{{JSONKey: "kind", Value: "a"}}, got[0].Conditions)
	assert.Equal(t, []uischema.Option{{Label: "Pod", Value: "pod"}, {Label: "Operator", Value: "operator"}}, got[0].Validate.Options)
	assert.Equal(t, map[string]string{"pod": "Pod"}, got[0].Style.OptionLabels)
	assert.Equal(t, []uischema.Condition{{JSONKey: "kind", Value: "b"}}, got[1].Conditions)
	assert.Equal(t, []uischema.Option{{Label: "X", Value: "x"}, {Label: "Y", Value: "y"}}, got[1].Validate.Options)
	assert.Equal(t, map[string]string{"x": "X"}, got[1].Style.OptionLabels)

	prop := ps.OpenAPI.Properties["owner"].Value
	require.Len(t, prop.AnyOf, 2)
	assert.Equal(t, []any{"pod", "operator"}, prop.AnyOf[0].Value.Enum)
	assert.Equal(t, []any{"x", "y"}, prop.AnyOf[1].Value.Enum)
}

// fieldsNamed are the UI parameters with the given key, one per field the
// branches split a name into.
func fieldsNamed(ps uischema.UISchema, key string) []*uischema.UIParameter {
	var out []*uischema.UIParameter
	for _, p := range ps {
		if p.JSONKey == key {
			out = append(out, p)
		}
	}
	return out
}

func TestGenerateTextAndChoicesInDifferentBranches(t *testing.T) {
	ps := generate(t, `parameter: {
	kind: *"c" | "a" | "b"
	metadata: close({
		if kind == "a" {c?: string}
		if kind == "b" {c?: "parallel" | "single"}
		if kind == "c" {c?: number}
	})
}`)
	got := fieldsNamed(uiParam(t, ps.UI, "metadata").SubParameters, "c")
	require.Len(t, got, 3)
	assert.Equal(t, "Input", got[0].UIType)
	assert.Equal(t, []uischema.Condition{{JSONKey: "../kind", Value: "a"}}, got[0].Conditions)
	assert.Equal(t, "Select", got[1].UIType)
	assert.Equal(t, []uischema.Option{{Label: "Parallel", Value: "parallel"}, {Label: "Single", Value: "single"}}, got[1].Validate.Options)
	assert.Equal(t, []uischema.Condition{{JSONKey: "../kind", Value: "b"}}, got[1].Conditions)
	assert.Equal(t, "Number", got[2].UIType)
	assert.Equal(t, []uischema.Condition{{JSONKey: "../kind", Value: "c"}}, got[2].Conditions)
}

func TestGenerateRequiredInSomeBranchesOnly(t *testing.T) {
	ps := generate(t, `parameter: {
	kind: "a" | "b" | "c"
	agent?: string
	if kind == "a" {
		// +ui:showWhen=agent == null
		query?: string
	}
	if kind == "b" {query: string}
	if kind == "c" {query: string}
}`)
	got := fieldsNamed(ps.UI, "query")
	require.Len(t, got, 2, "one field per branch's requiredness")
	assert.False(t, got[0].Validate.Required)
	assert.Equal(t, []uischema.Condition{{JSONKey: "kind", Value: "a"}, {JSONKey: "agent", Value: nil}}, got[0].Conditions,
		"the optional branch keeps its showWhen")
	assert.Equal(t, []uischema.Condition{{JSONKey: "kind", Op: "in", Value: []any{"b", "c"}}}, got[1].Conditions)
	assert.True(t, got[1].Validate.Required)

	require.Len(t, ps.OpenAPI.OneOf, 3, "one schema per value of kind")
	assert.Empty(t, ps.OpenAPI.OneOf[0].Value.Required)
	assert.Equal(t, []string{"query"}, ps.OpenAPI.OneOf[1].Value.Required)
	assert.Equal(t, []string{"query"}, ps.OpenAPI.OneOf[2].Value.Required)
}

func TestGenerateConstraintsStayWithTheirBranch(t *testing.T) {
	ps := generate(t, `parameter: {
	kind: "a" | "b" | "c"
	if kind == "a" {name: =~"^a"}
	if kind == "b" {name: =~"^b"}
	if kind == "c" {name: =~"^a"}
}`)
	got := fieldsNamed(ps.UI, "name")
	require.Len(t, got, 2)
	assert.Equal(t, "^a", got[0].Validate.Pattern)
	assert.Equal(t, []uischema.Condition{{JSONKey: "kind", Op: "in", Value: []any{"a", "c"}}}, got[0].Conditions)
	assert.Equal(t, "^b", got[1].Validate.Pattern)
	assert.Equal(t, []uischema.Condition{{JSONKey: "kind", Value: "b"}}, got[1].Conditions)

	name := ps.OpenAPI.Properties["name"].Value
	require.Len(t, name.AnyOf, 2, "one schema per branch's pattern, not every pattern at once")
	assert.Equal(t, "^a", name.AnyOf[0].Value.Pattern)
	assert.Equal(t, "^b", name.AnyOf[1].Value.Pattern)
}

func TestGenerateChoicesKeyedByValueNotText(t *testing.T) {
	ps := generate(t, `parameter: {
	kind: "a" | "b"
	if kind == "a" {mode?: "x y" | "z"}
	if kind == "b" {mode?: "x" | "y z"}
}`)
	got := fieldsNamed(ps.UI, "mode")
	require.Len(t, got, 2, "choices that print alike are still different choices")
	assert.Equal(t, []uischema.Option{{Label: "X y", Value: "x y"}, {Label: "Z", Value: "z"}}, got[0].Validate.Options)
	assert.Equal(t, []uischema.Option{{Label: "X", Value: "x"}, {Label: "Y z", Value: "y z"}}, got[1].Validate.Options)
}

func TestGenerateDefaultsStayWithTheirBranch(t *testing.T) {
	ps := generate(t, `parameter: {
	kind: "a" | "b" | "c"
	if kind == "a" {size: *1 | int}
	if kind == "b" {size: *2 | int}
	if kind == "c" {size: *null | int}
}`)
	got := fieldsNamed(ps.UI, "size")
	require.Len(t, got, 3)
	assert.EqualValues(t, 1, got[0].Validate.DefaultValue)
	assert.EqualValues(t, 2, got[1].Validate.DefaultValue)
	assert.Nil(t, got[2].Validate.DefaultValue)
	assert.Equal(t, []uischema.Condition{{JSONKey: "kind", Value: "c"}}, got[2].Conditions)
}

func TestGenerateHintsStayWithTheirBranch(t *testing.T) {
	ps := generate(t, `parameter: {
	kind: "a" | "b" | "c"
	if kind == "a" {
		// +usage=The Alpha host
		// +ui:label=Alpha Host
		host?: string
	}
	if kind == "b" {
		// +usage=The Beta host
		// +ui:label=Beta Host
		host?: string
	}
	if kind == "c" {
		// +usage=The Alpha host
		// +ui:label=Alpha Host
		host?: string
	}
}`)
	got := fieldsNamed(ps.UI, "host")
	require.Len(t, got, 2, "one field per branch's label and help")
	assert.Equal(t, "Alpha Host", got[0].Label)
	assert.Equal(t, "The Alpha host", got[0].Description)
	assert.Equal(t, []uischema.Condition{{JSONKey: "kind", Op: "in", Value: []any{"a", "c"}}}, got[0].Conditions)
	assert.Equal(t, "Beta Host", got[1].Label)
	assert.Equal(t, []uischema.Condition{{JSONKey: "kind", Value: "b"}}, got[1].Conditions)
}

func TestGenerateFieldRefinedInEveryBranch(t *testing.T) {
	ps := generate(t, `parameter: {
	kind: "a" | "b"
	// Port to use
	port?: int
	if kind == "a" {port?: >=1}
	if kind == "b" {port?: <=100}
}`)
	got := fieldsNamed(ps.UI, "port")
	require.Len(t, got, 2, "one field per branch, and no unconditional copy with both branches' constraints")
	assert.Equal(t, []uischema.Condition{{JSONKey: "kind", Value: "a"}}, got[0].Conditions)
	assert.Equal(t, "Port to use", got[0].Description, "a field declared outside keeps its outside help")
	assert.Equal(t, []uischema.Condition{{JSONKey: "kind", Value: "b"}}, got[1].Conditions)
	assert.Len(t, ps.OpenAPI.Properties["port"].Value.AnyOf, 2)
}

func TestGenerateFieldRefinedInSomeBranches(t *testing.T) {
	ps := generate(t, `parameter: {
	kind: "a" | "b" | "c"
	host?: string
	if kind == "a" {host?: =~"^a"}
	if kind == "b" {host?: =~"^b"}
}`)
	got := fieldsNamed(ps.UI, "host")
	require.Len(t, got, 3)
	for _, f := range got {
		assert.NotEmpty(t, f.Conditions, "every copy is shown only where it applies")
	}
}

func TestGenerateUncommentedBranchTakesNoOtherBranchHints(t *testing.T) {
	ps := generate(t, `parameter: {
	kind: "a" | "b"
	agent?: string
	if kind == "a" {
		// +usage=The Alpha query
		// +ui:label=Alpha Query
		// +ui:showWhen=agent == null
		query?: string
	}
	if kind == "b" {query?: =~"^x"}
}`)
	got := fieldsNamed(ps.UI, "query")
	require.Len(t, got, 2)
	assert.Equal(t, []uischema.Condition{{JSONKey: "kind", Value: "a"}, {JSONKey: "agent", Value: nil}}, got[0].Conditions)
	assert.Equal(t, "Alpha Query", got[0].Label)
	assert.Equal(t, []uischema.Condition{{JSONKey: "kind", Value: "b"}}, got[1].Conditions, "b's copy is not hidden by a's showWhen")
	assert.Empty(t, got[1].Description)
	assert.NotEqual(t, "Alpha Query", got[1].Label)
}

func TestGenerateSplitFieldAcceptsEachBranchValue(t *testing.T) {
	ps := generate(t, `parameter: {
	kind: "a" | "b"
	if kind == "a" {name: string}
	if kind == "b" {name?: string}
}`)
	name := ps.OpenAPI.Properties["name"].Value
	require.Len(t, name.AnyOf, 2, "copies that differ only in requiredness overlap, so any of them may match")
	assert.Empty(t, name.OneOf)
	require.NoError(t, name.VisitJSON("x"))
}

func TestGenerateUncommentedBranchKeepsOutsideHelp(t *testing.T) {
	ps := generate(t, `parameter: {
	kind: "a" | "b"
	agent?: string
	// +usage=The query
	// +ui:label=Query
	query?: string
	if kind == "a" {
		// +usage=The Alpha query
		// +ui:label=Alpha Query
		// +ui:showWhen=agent == null
		query?: =~"^a"
	}
	if kind == "b" {query?: =~"^b"}
}`)
	got := fieldsNamed(ps.UI, "query")
	require.Len(t, got, 2)
	assert.Equal(t, "Alpha Query", got[0].Label)
	assert.Equal(t, []uischema.Condition{{JSONKey: "kind", Value: "b"}}, got[1].Conditions, "b's copy is not hidden by a's showWhen")
	assert.Equal(t, "The query", got[1].Description, "b's copy takes the outside help, not a's")
	assert.Equal(t, "Query", got[1].Label)
}

func TestGenerateNestedBranchKeepsOutsideHelp(t *testing.T) {
	ps := generate(t, `parameter: {
	kind: "a" | "b"
	mode: "x" | "y"
	// +usage=The query
	// +ui:label=Query
	query?: string
	if kind == "a" {
		if mode == "x" {
			// +usage=The Alpha query
			// +ui:label=Alpha Query
			query?: =~"^a"
		}
		if mode == "y" {query?: =~"^b"}
	}
}`)
	var labels []string
	for _, f := range fieldsNamed(ps.UI, "query") {
		labels = append(labels, f.Label)
		if f.Label != "Alpha Query" {
			assert.Equal(t, "The query", f.Description, "a nested body with no comment takes the help from two levels up")
		}
	}
	assert.Contains(t, labels, "Alpha Query")
	assert.Contains(t, labels, "Query")
}

func TestGenerateEnumNarrowedInAnIfBody(t *testing.T) {
	src := `parameter: {kind: "a" | "b", mode?: "x" | "y" | "z", if kind == "a" {mode?: "x" | "y"}}`
	ps := generate(t, src)

	mode := ps.OpenAPI.Properties["mode"].Value
	require.NotNil(t, mode)
	require.Len(t, mode.AnyOf, 2, "the two branches offer different choices")

	byCondition := map[any][]any{}
	for _, s := range mode.AnyOf {
		conds, ok := s.Value.Extensions[ExtensionConditions].([]map[string]any)
		require.True(t, ok, "each copy carries its condition")
		require.Len(t, conds, 1)
		byCondition[conds[0]["value"]] = s.Value.Enum
	}
	assert.Equal(t, []any{"x", "y", "z"}, byCondition["b"], "the branch that does not narrow keeps every value")
	assert.Equal(t, []any{"x", "y"}, byCondition["a"], "the narrowed branch offers only its values")

	var modeUI []*uischema.UIParameter
	for _, p := range ps.UI {
		if p.JSONKey == "mode" {
			modeUI = append(modeUI, p)
		}
	}
	require.Len(t, modeUI, 2, "one parameter per branch")
	for _, p := range modeUI {
		assert.Equal(t, "Select", p.UIType, "a narrowed enum is still a select, not a text box")
	}
}

func TestGenerateEnumNarrowedInAnIfBodySkipsNull(t *testing.T) {
	src := `parameter: {kind: "a" | "b", mode?: "x" | "y" | null, if kind == "a" {mode?: "x" | "y"}}`
	ps := generate(t, src)

	mode := ps.OpenAPI.Properties["mode"].Value
	require.NotNil(t, mode)
	require.Len(t, mode.AnyOf, 2)
	for _, s := range mode.AnyOf {
		assert.NotContains(t, s.Value.Enum, nil, "null makes the field optional, it is not a choice")
	}
	for _, p := range ps.UI {
		if p.JSONKey == "mode" {
			assert.Equal(t, "Select", p.UIType)
		}
	}
}

func TestGenerateEnumNarrowedInAnIfBodyByAPattern(t *testing.T) {
	src := `parameter: {kind: "a" | "b", mode?: "px" | "qx", if kind == "a" {mode?: =~"^p"}}`
	ps := generate(t, src)

	mode := ps.OpenAPI.Properties["mode"].Value
	require.NotNil(t, mode)
	var narrowed []any
	for _, s := range mode.AnyOf {
		conds, ok := s.Value.Extensions[ExtensionConditions].([]map[string]any)
		if ok && len(conds) == 1 && conds[0]["value"] == "a" {
			narrowed = s.Value.Enum
		}
	}
	assert.Equal(t, []any{"px"}, narrowed, "the pattern rules out the other choice")
}

func TestGenerateFieldInSomeCombinationsOfTwoDiscriminators(t *testing.T) {
	src := `parameter: {
	k: "a" | "b"
	m: "x" | "y"
	if k == "a" && m == "x" {v?: =~"^p"}
	if k == "b" && m == "y" {v?: =~"^p"}
	if k == "a" && m == "y" {v?: =~"^q"}
	if k == "b" && m == "x" {v?: =~"^q"}
}`
	ps := generate(t, src)

	v := ps.OpenAPI.Properties["v"].Value
	require.NotNil(t, v)
	require.Len(t, v.AnyOf, 4, "one copy per combination")

	// Each copy carries the combination it applies to, as k and m together
	// cannot be said one condition at a time.
	got := map[string][]string{}
	for _, s := range v.AnyOf {
		conds, ok := s.Value.Extensions[ExtensionConditions].([]map[string]any)
		require.True(t, ok, "a copy with no condition shows for every value of k and m")
		require.Len(t, conds, 2)
		key := conds[0]["field"].(string) + "=" + conds[0]["value"].(string) +
			"," + conds[1]["field"].(string) + "=" + conds[1]["value"].(string)
		got[key] = append(got[key], s.Value.Pattern)
	}
	assert.Equal(t, []string{"^p"}, got["k=a,m=x"])
	assert.Equal(t, []string{"^p"}, got["k=b,m=y"])
	assert.Equal(t, []string{"^q"}, got["k=a,m=y"])
	assert.Equal(t, []string{"^q"}, got["k=b,m=x"])
}

func TestGenerateFieldInSomeCombinationsOfThreeDiscriminators(t *testing.T) {
	src := `parameter: {
	k: "a" | "b"
	m: "x" | "y"
	n: "p" | "q"
	if k == "a" && m == "x" && n == "p" {v?: string}
	if k == "b" && m == "y" && n == "q" {v?: string}
}`
	ps := generate(t, src)

	v := ps.OpenAPI.Properties["v"].Value
	require.NotNil(t, v)
	require.Len(t, v.AnyOf, 2, "one copy per combination")
	for _, s := range v.AnyOf {
		conds, ok := s.Value.Extensions[ExtensionConditions].([]map[string]any)
		require.True(t, ok)
		assert.Len(t, conds, 3, "every discriminator of the combination is checked")
	}
}
