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
	"errors"

	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/format"
	"cuelang.org/go/cue/parser"
	"cuelang.org/go/cue/token"
)

// withFlatFallback runs generate on template and, when its walk runs past the generator's
// budget (ErrSchemaBudget), on the template with every conditional field made unconditional
// (flattenConditionals), which has no conditions to evaluate. A template that cannot be
// flattened, or whose flattened form fails too, returns the first error, so the caller falls
// back to the CUE encoder's schema as before.
//
// The flattened schema lists each conditional field as an optional property of its declared
// type, which is how the generator renders a conditional field anyway: OpenAPI has no
// conditions, only the oneOf branches of a single discriminator, which are left out. Without
// it, the encoder's schema of such a template is a bare object, and a definition loses its
// whole parameter schema. A flattened result records the budget error (markFlattened), so the
// caller can say the definition lost its conditions.
func withFlatFallback[T any](template string, generate func(template string) (T, error)) (T, error) {
	out, err := generate(template)
	if err == nil || !errors.Is(err, ErrSchemaBudget) {
		return out, err
	}
	flat, ferr := flattenConditionals(template)
	if ferr != nil {
		return out, err
	}
	if fout, ferr := generate(flat); ferr == nil {
		if m, ok := any(fout).(interface{ markFlattened(error) }); ok {
			m.markFlattened(err)
		}
		return fout, nil
	}
	return out, err
}

// WithFlatFallback is withFlatFallback for parameter schemas generated outside this package
// from a compile of its own, such as an extending definition's against its chain.
func WithFlatFallback(template string, generate func(template string) (*ParameterSchemas, error)) (*ParameterSchemas, error) {
	return withFlatFallback(template, generate)
}

// flattenConditionals rewrites every comprehension made only of `if` clauses into its body,
// recursively, with each field of the body optional, the file's own declarations included. It
// stays permissive: a field the enclosing struct declares itself keeps only that declaration
// (a struct it declares takes the body's fields, flattened in turn), a field several bodies declare
// accepts any value, and what a body holds besides named fields and let clauses (embeddings,
// pattern constraints, `for` comprehensions) is dropped. Each of those would otherwise narrow,
// for every value, what the template narrows only under its condition.
func flattenConditionals(src string) (string, error) {
	f, err := parser.ParseFile("template", src, parser.ParseComments)
	if err != nil {
		return "", err
	}
	ast.Walk(f, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.File:
			// The file's own declarations are a struct's too; imports and the package clause
			// are kept in place.
			n.Decls = flattenElts(n.Decls)
		case *ast.StructLit:
			n.Elts = flattenElts(n.Elts)
		}
		return true
	}, nil)
	out, err := format.Node(f)
	if err != nil {
		return "", err
	}
	return string(out), nil
}

// flattenElts inlines the `if` bodies among a struct's declarations.
func flattenElts(elts []ast.Decl) []ast.Decl {
	own := map[string]bool{}
	ownStruct := map[string]*ast.StructLit{}
	for _, el := range elts {
		if name, ok := declName(el); ok {
			own[name] = true
			if st, ok := el.(*ast.Field).Value.(*ast.StructLit); ok && ownStruct[name] == nil {
				ownStruct[name] = st
			}
		}
	}
	var inlined []ast.Decl
	var expand func(c *ast.Comprehension)
	expand = func(c *ast.Comprehension) {
		for _, el := range c.Value.(*ast.StructLit).Elts {
			switch el := el.(type) {
			case *ast.Field:
				if _, ok := declName(el); ok {
					inlined = append(inlined, el)
				}
			case *ast.LetClause:
				inlined = append(inlined, el)
			case *ast.Comprehension:
				if ifOnly(el) {
					expand(el)
				}
			}
		}
	}
	var out []ast.Decl
	for _, el := range elts {
		if c, ok := el.(*ast.Comprehension); ok && ifOnly(c) {
			expand(c)
			continue
		}
		out = append(out, el)
	}

	declared := map[string]int{}
	for _, el := range inlined {
		if name, ok := declName(el); ok {
			declared[name]++
		}
	}
	added := map[string]bool{}
	for _, el := range inlined {
		fd, ok := el.(*ast.Field)
		if !ok {
			out = append(out, el)
			continue
		}
		name, _ := declName(fd)
		if st, ok := fd.Value.(*ast.StructLit); ok && ownStruct[name] != nil {
			// A struct the enclosing struct declares too, such as parameter from a top-level
			// if: its fields join the declared struct as if under a condition of their own,
			// which the walk flattens when it reaches that struct.
			target := ownStruct[name]
			target.Elts = append(target.Elts, &ast.Comprehension{
				Clauses: []ast.Clause{&ast.IfClause{Condition: ast.NewIdent("true")}},
				Value:   st,
			})
			continue
		}
		if own[name] || added[name] {
			continue
		}
		added[name] = true
		fd.Constraint = token.OPTION
		if declared[name] > 1 {
			fd.Value = ast.NewIdent("_")
		}
		out = append(out, fd)
	}
	return out
}

// ifOnly reports whether a comprehension is made only of `if` clauses, with a struct body.
func ifOnly(c *ast.Comprehension) bool {
	if _, ok := c.Value.(*ast.StructLit); !ok || len(c.Clauses) == 0 {
		return false
	}
	for _, cl := range c.Clauses {
		if _, ok := cl.(*ast.IfClause); !ok {
			return false
		}
	}
	return true
}

// declName is the name of a field with a plain label, a regular or definition field.
func declName(d ast.Decl) (string, bool) {
	fd, ok := d.(*ast.Field)
	if !ok {
		return "", false
	}
	switch fieldLabel(fd.Label).(type) {
	case *ast.Ident, *ast.BasicLit:
	default:
		return "", false
	}
	name, _, err := ast.LabelName(fieldLabel(fd.Label))
	if err != nil {
		return "", false
	}
	return name, true
}
