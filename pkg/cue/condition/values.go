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
	"fmt"
	"strings"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/ast/astutil"
	"cuelang.org/go/cue/cuecontext"
	cueerrors "cuelang.org/go/cue/errors"
	"cuelang.org/go/cue/format"
	"cuelang.org/go/cue/parser"
	"cuelang.org/go/cue/token"
)

// valuesField is the field Values are written in.
const valuesField = "parameters"

// Values is a struct of values computed from the inputs, such as the
// parameters an addon passes one of its crates.
type Values struct {
	// Where names the struct in errors, e.g. "metadata.cue: crates.kit".
	Where string
	// Source is the struct as written.
	Source string
	// Reads is what the struct reads.
	Reads Reads
	// params is the parameter schema, nil when the scope has none.
	params *cue.Value
}

// ParseValues parses src, a struct literal, and checks what it reads
// against scope. Every field is written out: a comprehension would hide
// the fields it adds until it is evaluated.
func ParseValues(where, src string, scope Scope) (*Values, error) {
	fail := func(err error) (*Values, error) {
		return nil, fmt.Errorf("%s: %s: %w", where, valuesField, err)
	}
	expr, err := parser.ParseExpr(where, src)
	if err != nil {
		return fail(err)
	}
	lit, ok := expr.(*ast.StructLit)
	if !ok {
		return fail(errors.New("must be a struct"))
	}
	if err := onlyFields(lit.Elts); err != nil {
		return fail(err)
	}
	out, err := format.Node(lit)
	if err != nil {
		return fail(err)
	}
	astutil.ResolveExpr(lit, func(token.Pos, string, ...interface{}) {})
	if err := checkReads(lit, scope, nil); err != nil {
		return fail(err)
	}
	return &Values{Where: where, Source: string(out), Reads: readsOf(lit), params: scope.Parameters}, nil
}

func onlyFields(decls []ast.Decl) error {
	for _, d := range decls {
		f, ok := d.(*ast.Field)
		if !ok {
			return errors.New("write each value as a field, not as a comprehension or an embedded value")
		}
		if lit, ok := f.Value.(*ast.StructLit); ok {
			if err := onlyFields(lit.Elts); err != nil {
				return err
			}
		}
	}
	return nil
}

// Eval computes the values over the parameters and their schema defaults.
// A field that reads a parameter still unset is left out.
func (v *Values) Eval(_ context.Context, in Inputs) (map[string]any, error) {
	fail := func(err error) (map[string]any, error) {
		return nil, &Error{Where: v.Where, Field: valuesField, Err: err}
	}
	params, err := withDefaults(v.params, in.Parameter)
	if err != nil {
		return fail(err)
	}
	in.Parameter = params
	inputs, err := inputsCUE(in)
	if err != nil {
		return fail(err)
	}
	expr, err := parser.ParseExpr(v.Where, v.Source)
	if err != nil {
		return fail(err)
	}
	lit, ok := expr.(*ast.StructLit)
	if !ok {
		return fail(errors.New("must be a struct"))
	}
	lit.Elts = withoutUnset(lit.Elts, params)
	src, err := format.Node(lit)
	if err != nil {
		return fail(err)
	}
	val := cuecontext.New().CompileString(inputs + valuesField + ": " + string(src) + "\n").LookupPath(cue.ParsePath(valuesField))
	if err := val.Validate(cue.Concrete(true)); err != nil {
		return fail(describeValuesError(err))
	}
	out := map[string]any{}
	if err := val.Decode(&out); err != nil {
		return fail(err)
	}
	return out, nil
}

// withoutUnset drops every field of decls whose value reads a parameter
// unset in params, descending into structs.
func withoutUnset(decls []ast.Decl, params map[string]any) []ast.Decl {
	var kept []ast.Decl
	for _, d := range decls {
		f, ok := d.(*ast.Field)
		if !ok {
			kept = append(kept, d)
			continue
		}
		if lit, ok := f.Value.(*ast.StructLit); ok {
			lit.Elts = withoutUnset(lit.Elts, params)
			kept = append(kept, f)
			continue
		}
		var paths [][]string
		walkRefs(f.Value, func(*ast.Ident) {}, func(root string, path []string) {
			if root == RootParameter {
				paths = append(paths, path)
			}
		})
		if !unset(paths, params) {
			kept = append(kept, f)
		}
	}
	return kept
}

// describeValuesError names each field at fault by its path in the struct.
func describeValuesError(err error) error {
	var msgs []string
	for _, e := range cueerrors.Errors(err) {
		path := e.Path()
		if len(path) > 0 && path[0] == valuesField {
			path = path[1:]
		}
		format, args := e.Msg()
		msg := fmt.Sprintf(format, args...)
		if len(path) > 0 {
			msg = strings.Join(path, ".") + ": " + msg
		}
		msgs = append(msgs, msg)
	}
	if len(msgs) == 0 {
		return err
	}
	return errors.New(strings.Join(msgs, "; "))
}
