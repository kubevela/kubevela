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

package appfile

import (
	"fmt"
	"strings"
	"testing"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/cuecontext"
	wfv1alpha1 "github.com/kubevela/pkg/apis/oam/v1alpha1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	featuregatetesting "k8s.io/component-base/featuregate/testing"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/pkg/features"
)

const undeclaredTemplate = `
parameter: {
	image: string
	mode:  *"a" | "a" | "x"
	if mode == "x" {
		xonly?: string
	}
	nested?: {
		inner?: string
		kind:   *"p" | "p" | "q"
		if kind == "q" {
			qonly?: string
		}
	}
	items?: [...{
		name:   string
		value?: string
	}]
	labels?: [string]: string
	objects?: [string]: {name: string}
	matrix?: [...[...{x: int}]]
	maybe?: {name?: string} | null
	maybeList?: [...{x?: int}] | null
	either?: {name?: string} | string | null
	oneOf?: {name?: string} | {port?: int} | [...{x?: int}] | [...string] | null
	open?: {...}
}
output: {
	apiVersion: "v1"
	kind:       "ConfigMap"
}
`

func undeclaredSchemaOf(t *testing.T, tpl string) func(string) (cue.Value, error) {
	return func(extra string) (cue.Value, error) {
		v := cuecontext.New().CompileString(tpl + "\n" + extra)
		require.NoError(t, v.Err())
		return v.LookupPath(cue.ParsePath("parameter")), nil
	}
}

func TestUndeclaredParamsKeepsNestedAndListTypos(t *testing.T) {
	got, err := undeclaredParams(undeclaredSchemaOf(t, undeclaredTemplate), map[string]any{
		"image":  "nginx",
		"nested": map[string]any{"innr": "x"},
		"items":  []any{map[string]any{"name": "a", "valu": "b"}, map[string]any{"name": "b", "value": "c"}},
		"typo":   1,
	})
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"items[0].valu", "nested.innr", "typo"}, got)
}

func TestUndeclaredParamsWalkPatternValuesAndNestedLists(t *testing.T) {
	got, err := undeclaredParams(undeclaredSchemaOf(t, undeclaredTemplate), map[string]any{
		"image":   "nginx",
		"objects": map[string]any{"a": map[string]any{"name": "x"}, "b": map[string]any{"nmae": "y"}},
		"matrix":  []any{[]any{map[string]any{"x": 1}}, []any{map[string]any{"x": 2}, map[string]any{"y": 3}}},
		"labels":  map[string]any{"any.key/x": "v"},
	})
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"objects.b.nmae", "matrix[1][1].y"}, got)
}

func TestUndeclaredParamsWalkNullableStructsAndLists(t *testing.T) {
	schemaOf := undeclaredSchemaOf(t, undeclaredTemplate)
	got, err := undeclaredParams(schemaOf, map[string]any{
		"image":     "nginx",
		"maybe":     map[string]any{"name": "a", "nmae": "b"},
		"maybeList": []any{map[string]any{"x": 1, "y": 2}},
		"either":    map[string]any{"nmae": "c"},
	})
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"maybe.nmae", "maybeList[0].y", "either.nmae"}, got)

	for _, tc := range []struct {
		val  any
		want []string
	}{
		{val: map[string]any{"name": "a"}},
		{val: map[string]any{"port": 80}},
		{val: map[string]any{"prot": 80}, want: []string{"oneOf.prot"}},
		{val: []any{map[string]any{"x": 1}}},
		{val: []any{map[string]any{"y": 1}}, want: []string{"oneOf[0].y"}},
		{val: []any{"s"}},
	} {
		got, err := undeclaredParams(schemaOf, map[string]any{"image": "nginx", "oneOf": tc.val})
		require.NoError(t, err)
		assert.ElementsMatch(t, tc.want, got, "%v", tc.val)
	}

	got, err = undeclaredParams(schemaOf, map[string]any{"image": "nginx", "maybe": nil, "maybeList": nil, "either": "s"})
	require.NoError(t, err)
	assert.Empty(t, got)
}

func TestSplitValueDistributesEveryDisjunction(t *testing.T) {
	schema := cuecontext.New().CompileString(`x: ({a?: string} | {b?: string}) & ({c?: string} | {d?: string})`).
		LookupPath(cue.ParsePath("x"))
	op, _ := schema.Expr()
	require.Equal(t, cue.AndOp, op)
	for _, tc := range []struct {
		val  map[string]any
		want []string
	}{
		{val: map[string]any{"a": "1", "c": "1"}},
		{val: map[string]any{"b": "1", "d": "1"}},
		{val: map[string]any{"b": "1", "c": "1", "e": "1"}, want: []string{"x.e"}},
	} {
		got, _ := splitValue(schema, tc.val, "x")
		assert.ElementsMatch(t, tc.want, got, "%v", tc.val)
	}

	// 9 x 9 combinations pass the limit, so the value is left unjudged.
	var one, other []string
	for i := 0; i < 9; i++ {
		one = append(one, fmt.Sprintf("{a%d?: int}", i))
		other = append(other, fmt.Sprintf("{b%d?: int}", i))
	}
	wide := cuecontext.New().CompileString("x: (" + strings.Join(one, " | ") + ") & (" + strings.Join(other, " | ") + ")").
		LookupPath(cue.ParsePath("x"))
	_, args := wide.Expr()
	_, ok := distribute(args, cue.StructKind)
	assert.False(t, ok)
}

func TestSplitDeclaredBrokenPatternDeclaresNothing(t *testing.T) {
	schema := cuecontext.New().CompileString(`objects: [string]: {name: string & 1}`)
	got, _ := splitDeclared(schema, map[string]any{"objects": map[string]any{"a": map[string]any{"nmae": 2}}}, "")
	assert.Equal(t, []string{"objects.a"}, got)
}

func TestUndeclaredParamsResolvesConditionals(t *testing.T) {
	schemaOf := undeclaredSchemaOf(t, undeclaredTemplate)
	cases := map[string]struct {
		params map[string]any
		want   []string
	}{
		"top-level branch taken": {
			params: map[string]any{"image": "nginx", "mode": "x", "xonly": "v"},
		},
		"top-level branch not taken": {
			params: map[string]any{"image": "nginx", "xonly": "v"},
			want:   []string{"xonly"},
		},
		"nested branch taken, nested typo beside it": {
			params: map[string]any{"image": "nginx", "nested": map[string]any{"kind": "q", "qonly": "v", "innr": "x"}},
			want:   []string{"nested.innr"},
		},
		"branch taken, typo beside it": {
			params: map[string]any{"image": "nginx", "mode": "x", "xonly": "v", "xonyl": "v"},
			want:   []string{"xonyl"},
		},
		"open structs and patterns": {
			params: map[string]any{"image": "nginx", "labels": map[string]any{"any": "v"}, "open": map[string]any{"deep": map[string]any{"x": 1}}},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got, err := undeclaredParams(schemaOf, tc.params)
			require.NoError(t, err)
			assert.ElementsMatch(t, tc.want, got)
		})
	}
}

func TestValidateComponentParamsReportsNestedTypos(t *testing.T) {
	featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultFeatureGate, features.EnableCueValidation, true)
	featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultFeatureGate, features.ValidateUndeclaredParameters, true)

	check := func(params map[string]any) error {
		wl := &Component{Name: "c", Type: "repro", Params: params,
			FullTemplate: &Template{TemplateStr: undeclaredTemplate}}
		app := &Appfile{Name: "app", Namespace: "default"}
		return (&Parser{}).ValidateComponentParams(GenerateContextDataFromAppFile(app, wl.Name), wl, app)
	}

	err := check(map[string]any{"image": "nginx", "aaa": 1, "nested": map[string]any{"mmm": 1},
		"items": []any{map[string]any{"name": "a", "valu": "b"}}})
	require.Error(t, err)
	assert.Contains(t, err.Error(), `component "c": undeclared parameters: aaa,items[0].valu,nested.mmm`)

	require.NoError(t, check(map[string]any{"image": "nginx", "mode": "x", "xonly": "v",
		"nested": map[string]any{"inner": "x"}, "items": []any{map[string]any{"name": "a", "value": "b"}}}))
}

func TestUndeclaredUnderAnyBranch(t *testing.T) {
	const tpl = `
parameter: #Params
#Params: {
	mode: *"a" | "x"
	if mode == "x" {
		xonly?: string
		sub?: {deep?: int}
	}
	items?: [...{
		k: *"a" | "b"
		if k == "b" {bonly?: string}
	}]
}
`
	schemaOf := func(src string) (cue.Value, error) {
		v := cuecontext.New().CompileString(src)
		return v.LookupPath(cue.ParsePath("parameter")), v.Err()
	}
	params := map[string]any{
		"xonly": "v",
		"sub":   map[string]any{"deep": 1, "dpe": 2},
		"items": []any{map[string]any{"bonly": "v", "bnoly": "v"}},
		"typo":  1,
	}
	resolved, err := schemaOf(tpl)
	require.NoError(t, err)
	undeclared, _ := splitDeclared(resolved, params, "")
	require.ElementsMatch(t, []string{"xonly", "sub", "items[0].bonly", "items[0].bnoly", "typo"}, undeclared)

	got := undeclaredUnderAnyBranch(undeclared, tpl, params, schemaOf)
	assert.ElementsMatch(t, []string{"sub.dpe", "items[0].bnoly", "typo"}, got)

	assert.Equal(t, []string{"xonly"}, undeclaredUnderAnyBranch([]string{"xonly"}, "not cue {", params, schemaOf))
	notStruct := func(string) (cue.Value, error) { return cuecontext.New().CompileString(`"s"`), nil }
	assert.Equal(t, []string{"xonly"}, undeclaredUnderAnyBranch([]string{"xonly"}, tpl, params, notStruct))
}

func TestValidateComponentParamsConditionalFedAtRuntime(t *testing.T) {
	featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultFeatureGate, features.EnableCueValidation, true)
	featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultFeatureGate, features.ValidateUndeclaredParameters, true)

	check := func(params map[string]any, inputs wfv1alpha1.StepInputs) error {
		wl := &Component{Name: "consumer", Type: "cond", Params: params,
			FullTemplate: &Template{TemplateStr: undeclaredTemplate}}
		app := &Appfile{Name: "app", Namespace: "default",
			Components: []common.ApplicationComponent{{Name: "consumer", Inputs: inputs}}}
		return (&Parser{}).ValidateComponentParams(GenerateContextDataFromAppFile(app, wl.Name), wl, app)
	}
	fromInput := wfv1alpha1.StepInputs{{From: "v", ParameterKey: "mode"}}

	require.NoError(t, check(map[string]any{"image": "nginx", "xonly": "v"}, fromInput))

	err := check(map[string]any{"image": "nginx", "xonly": "v", "xonyl": "v"}, fromInput)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "undeclared parameters: xonyl")

	err = check(map[string]any{"image": "nginx", "nested": map[string]any{"qonly": "v", "qnoly": "v"}}, fromInput)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "undeclared parameters: nested.qnoly")

	err = check(map[string]any{"image": "nginx", "xonly": "v"}, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "undeclared parameters: xonly")
}
