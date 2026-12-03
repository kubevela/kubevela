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
	"errors"
	"testing"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/cuecontext"
	cueerrors "cuelang.org/go/cue/errors"
	"cuelang.org/go/cue/token"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestErrorUnwrapsToItsCause(t *testing.T) {
	cause := errors.New("boom")
	var err error = &Error{Where: "w", Field: "when", Source: "s", Err: cause}
	assert.ErrorIs(t, err, cause)
	assert.Equal(t, "w: when s: boom", err.Error())
}

func TestExpressionEvalRefusesInputsThatCannotBeEncoded(t *testing.T) {
	c, err := ParseExpression("x", `parameter.a == 1`, Scope{Roots: []string{RootParameter}})
	require.NoError(t, err)
	_, err = c.Eval(context.Background(), Inputs{Parameter: map[string]any{"a": make(chan int)}})
	var ce *Error
	require.ErrorAs(t, err, &ce)
	assert.Contains(t, ce.Err.Error(), "encode parameter")
}

func TestExpressionEvalRefusesASourceThatDoesNotParse(t *testing.T) {
	e := &Expression{Where: "hand-built", Source: "(("}
	_, err := e.Eval(context.Background(), Inputs{})
	var ce *Error
	require.ErrorAs(t, err, &ce)
	assert.Equal(t, "hand-built", ce.Where)
}

func TestExpressionEvalReportsAValueTheSchemaRefuses(t *testing.T) {
	c, err := ParseExpression("x", `parameter.installWith == "flux"`, addonScope(t))
	require.NoError(t, err)
	_, err = c.Eval(context.Background(), Inputs{Parameter: map[string]any{"installWith": "helm"}})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "parameter installWith:")
}

func TestExpressionEvalRefusesAnIncompleteBool(t *testing.T) {
	c, err := ParseExpression("x", `bool`, Scope{})
	require.NoError(t, err)
	_, err = c.Eval(context.Background(), Inputs{})
	var ce *Error
	require.ErrorAs(t, err, &ce)
	assert.Equal(t, "bool", ce.Source)
}

func TestExpressionEvalReportsAnEvaluationError(t *testing.T) {
	c, err := ParseExpression("x", `1 + "a" == 2`, Scope{})
	require.NoError(t, err)
	_, err = c.Eval(context.Background(), Inputs{})
	var ce *Error
	require.ErrorAs(t, err, &ce)
	assert.Equal(t, "x", ce.Where)
}

func TestReadingThroughAScalarParameterIsUnset(t *testing.T) {
	c, err := ParseExpression("x", `parameter.a.b == 1 || parameter.a == "s"`, Scope{Roots: []string{RootParameter}})
	require.NoError(t, err)
	got, err := c.Eval(context.Background(), Inputs{Parameter: map[string]any{"a": "s"}})
	require.NoError(t, err)
	assert.True(t, got, "the term reading a.b is false, the other still counts")
}

func TestExpressionReadsThroughStringIndexes(t *testing.T) {
	scope := addonScope(t)
	c, err := ParseExpression("x", `parameter["installWith"] == "flux"`, scope)
	require.NoError(t, err)
	assert.Equal(t, Reads{Parameters: [][]string{{"installWith"}}}, c.Reads)
	got, err := c.Eval(context.Background(), Inputs{Parameter: map[string]any{"installWith": "flux"}})
	require.NoError(t, err)
	assert.True(t, got)

	_, err = ParseExpression("x", `parameter["verison"] == "1"`, scope)
	require.Error(t, err, "an indexed path is checked against the schema like a selector")
	assert.Contains(t, err.Error(), "reads parameter.verison")
}

func TestExpressionWithADynamicIndexStillChecksItsRoots(t *testing.T) {
	scope := Scope{Roots: []string{RootParameter}}
	c, err := ParseExpression("x", `parameter[parameter.key] == 1`, scope)
	require.NoError(t, err)
	assert.Equal(t, Reads{Parameters: [][]string{{"key"}}}, c.Reads)

	_, err = ParseExpression("x", `parameter[other] == 1`, scope)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "found other")

	c, err = ParseExpression("x", `parameter.list[0] == 1`, scope)
	require.NoError(t, err)
	assert.Equal(t, Reads{Parameters: [][]string{{"list"}}}, c.Reads, "a numeric index is not part of the static path")
}

func TestSelectorOnAParenthesisedRootIsChecked(t *testing.T) {
	_, err := ParseExpression("x", `(nope).field == 1`, Scope{Roots: []string{RootParameter}})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "may read only parameter; found nope")

	c, err := ParseExpression("x", `(parameter).a == 1`, Scope{Roots: []string{RootParameter}})
	require.NoError(t, err)
	assert.Empty(t, c.Reads.Parameters, "a path through parentheses is not static")
}

func TestParseFileRefusals(t *testing.T) {
	_, err := ParseFile("v.cue", "enabled: (", "enabled", crateScope())
	require.Error(t, err, "a file that does not parse")

	_, err = ParseFile("v.cue", "import 'ab'\nenabled: true\n", "enabled", Scope{Imports: []string{"ab"}})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "v.cue:")
}

func TestFileImportsMayBeNamed(t *testing.T) {
	src := `import str "strings"
enabled: str.HasPrefix(parameter.name, "x")
`
	schema := cuecontext.New().CompileString(`name: *"xy" | string`)
	scope := Scope{Roots: []string{RootParameter}, Imports: []string{"strings"}, Parameters: &schema}
	f, err := ParseFile("v.cue", src, "enabled", scope)
	require.NoError(t, err)

	got, present, err := f.Eval(context.Background(), Inputs{}, compilerFunc(func(_ context.Context, s string) (cue.Value, error) {
		return cuecontext.New().CompileString(s), nil
	}))
	require.NoError(t, err)
	assert.True(t, present)
	assert.True(t, got)

	_, _, err = f.Eval(context.Background(), Inputs{}, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "v.cue imports strings but no compiler was given")

	_, _, err = f.Eval(context.Background(), Inputs{}, compilerFunc(func(context.Context, string) (cue.Value, error) {
		return cue.Value{}, errors.New("no compiler today")
	}))
	require.Error(t, err)
	assert.Equal(t, "v.cue: no compiler today", err.Error())
}

func TestFileEvalErrors(t *testing.T) {
	ctx := context.Background()
	schema := cuecontext.New().CompileString(`major: *2 | 1 | 2`)
	f, err := ParseFile("v.cue", `enabled: parameter.major == 2`, "enabled", Scope{Roots: []string{RootParameter}, Parameters: &schema})
	require.NoError(t, err)
	_, _, err = f.Eval(ctx, Inputs{Parameter: map[string]any{"major": 3}}, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "v.cue: parameter major:")

	f, err = ParseFile("v.cue", `enabled: parameter.a == 1`, "enabled", Scope{Roots: []string{RootParameter}})
	require.NoError(t, err)
	_, _, err = f.Eval(ctx, Inputs{Parameter: map[string]any{"a": make(chan int)}}, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "encode parameter")

	_, _, err = (&File{Name: "hand-built.cue", Field: "enabled", src: "enabled: ("}).Eval(ctx, Inputs{}, nil)
	require.Error(t, err)

	f, err = ParseFile("v.cue", `enabled: 1 + "a"`, "enabled", Scope{})
	require.NoError(t, err)
	_, present, err := f.Eval(ctx, Inputs{}, nil)
	require.Error(t, err)
	assert.True(t, present)
}

func TestDescribeParameterErrorFallsBackToTheWholeError(t *testing.T) {
	err := cueerrors.Newf(token.NoPos, "2 errors in empty disjunction:")
	assert.Equal(t, "parameter: 2 errors in empty disjunction:", DescribeParameterError(err))
}

func TestWithDefaultsKeepsOnlyConcreteValues(t *testing.T) {
	schema := cuecontext.New().CompileString(`
name:    string
replicas: *1 | int
nested: {flag: *true | bool, free: string}
`)
	got, err := withDefaults(&schema, nil)
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"replicas": int64(1), "nested": map[string]any{"flag": true}}, got)
}
