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

func TestGenerateEnumDeclaredInSeveralIfBranches(t *testing.T) {
	src := `parameter: {type: "a" | "b" | "c", if type == "a" {identityOwner?: "pod" | "operator"}, if type == "b" {identityOwner?: "pod" | "operator", other?: string}}`
	ps := generate(t, src)
	owner := ps.OpenAPI.Properties["identityOwner"].Value
	require.NotNil(t, owner)
	assert.Equal(t, []any{"pod", "operator"}, owner.Enum, "the enum survives being declared in several branches")
	ui := uiParam(t, ps.UI, "identityOwner")
	assert.Equal(t, "Select", ui.UIType)
	assert.Equal(t, []uischema.Condition{{JSONKey: "type", Op: "in", Value: []any{"a", "b"}}}, ui.Conditions)
}

func TestGenerateEnumDeclaredInEveryIfBranch(t *testing.T) {
	src := `parameter: {type: "a" | "b", if type == "a" {identityOwner?: "pod" | "operator"}, if type == "b" {identityOwner?: "pod" | "operator"}}`
	ps := generate(t, src)
	owner := ps.OpenAPI.Properties["identityOwner"].Value
	require.NotNil(t, owner, "a field every branch declares is in the schema")
	assert.Equal(t, []any{"pod", "operator"}, owner.Enum)
	assert.Empty(t, uiParam(t, ps.UI, "identityOwner").Conditions, "declared for every value, so unconditional")
}

func TestGenerateFieldEveryBranchDeclaresCanBeReadByAnIf(t *testing.T) {
	src := `parameter: {
	type: "a" | "b"
	if type == "a" {
		x: "p" | "q"
		if x == "p" {
			y: string
		}
	}
	if type == "b" {
		x: "p" | "q"
	}
}`
	ps := generate(t, src)
	x := ps.OpenAPI.Properties["x"].Value
	require.NotNil(t, x)
	assert.Equal(t, []any{"p", "q"}, x.Enum)
	y := ps.OpenAPI.Properties["y"].Value
	require.NotNil(t, y, "an if reading a field only branches declare is still evaluated")
	assert.Contains(t, uiParam(t, ps.UI, "y").Conditions, uischema.Condition{JSONKey: "x", Value: "p"})
}

func TestGenerateFieldOptionalInOneBranchIsOptional(t *testing.T) {
	src := `parameter: {type: "a" | "b", if type == "a" {x: "p" | "q"}, if type == "b" {x?: "p" | "q"}}`
	ps := generate(t, src)
	x := ps.OpenAPI.Properties["x"].Value
	require.NotNil(t, x)
	assert.Equal(t, []any{"p", "q"}, x.Enum)
	assert.NotContains(t, ps.OpenAPI.Required, "x", "optional in one branch, so optional")
}

func TestGenerateFieldReadingAnotherFieldFallsBackToTheEvaluatedValue(t *testing.T) {
	src := `parameter: {type: "a" | "b", def: "p", if type == "a" {x: def}, if type == "b" {x: def}}`
	ps := generate(t, src)
	x := ps.OpenAPI.Properties["x"].Value
	require.NotNil(t, x, "a declaration that reads another field still produces the field")
	assert.Equal(t, []any{"p"}, x.Enum, "the evaluated value constrains the field")
}

func TestGenerateFieldEveryBranchDeclaresUnderAConditionalDiscriminator(t *testing.T) {
	src := `parameter: {
	provider: "aws" | "gcp"
	if provider == "aws" {
		size: "s" | "l"
		if size == "s" {
			x: "p" | "q"
		}
		if size == "l" {
			x: "p" | "q"
		}
	}
}`
	ps := generate(t, src)
	x := ps.OpenAPI.Properties["x"].Value
	require.NotNil(t, x)
	assert.Equal(t, []any{"p", "q"}, x.Enum)
	assert.Equal(t, []uischema.Condition{{JSONKey: "provider", Value: "aws"}}, uiParam(t, ps.UI, "x").Conditions,
		"a field every branch declares still carries the enclosing if's condition")
}
