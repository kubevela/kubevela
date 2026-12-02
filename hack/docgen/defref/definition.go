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

package main

import (
	"strings"

	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/parser"
	"cuelang.org/go/cue/token"
)

// Definition is what a definition's page shows of one range, read from its CUE syntax.
type Definition struct {
	Kind        string  `json:"kind"`
	Description string  `json:"description,omitempty"`
	Params      []Field `json:"params,omitempty"`
	// Alternatives are the shapes a parameter written as a disjunction of structs may take, each its own field list.
	Alternatives [][]Field `json:"alternatives,omitempty"`
	// ParamType is the parameter's type when it isn't a struct (a list of patches, say).
	ParamType string `json:"paramType,omitempty"`
	// Deprecated is the definition's deprecated label: definition.oam.dev/deprecated, or the deprecated and
	// custom.definition.oam.dev/deprecated labels written before it.
	Deprecated bool `json:"deprecated,omitempty"`
}

// readDefinition reads a definition file: its header ("name": {type, description, ...}) and template.parameter.
// Definitions the file declares (#HealthProbe) are expanded where a parameter refers to them.
func readDefinition(src []byte) (Definition, error) {
	f, err := parser.ParseFile("definition.cue", src, parser.ParseComments)
	if err != nil {
		return Definition{}, err
	}
	var d Definition
	defs := map[string]ast.Expr{}
	var param ast.Expr
	for _, decl := range f.Decls {
		field, ok := decl.(*ast.Field)
		if !ok {
			continue
		}
		name, _, _ := ast.LabelName(field.Label)
		st, isStruct := field.Value.(*ast.StructLit)
		switch {
		case strings.HasPrefix(name, "#"):
			defs[name] = field.Value
		case name == "template" && isStruct:
			for _, el := range st.Elts {
				tf, ok := el.(*ast.Field)
				if !ok {
					continue
				}
				tn, _, _ := ast.LabelName(tf.Label)
				switch {
				case tn == "parameter":
					param = tf.Value
				case strings.HasPrefix(tn, "#"):
					defs[tn] = tf.Value
				}
			}
		case isStruct && stringField(st, "type") != "":
			d.Kind = stringField(st, "type")
			d.Description = stringField(st, "description")
			d.Deprecated = deprecated(st)
		}
	}
	if param == nil {
		return d, nil
	}
	r := resolver{defs: defs}
	v := r.resolve(param)
	if alts := disjuncts(v); len(alts) > 1 {
		for _, a := range alts {
			if st, ok := r.resolve(a).(*ast.StructLit); ok {
				d.Alternatives = append(d.Alternatives, r.fields(st, 0))
			}
		}
		if len(d.Alternatives) == len(alts) {
			return d, nil
		}
		d.Alternatives = nil
	}
	switch v := v.(type) {
	case *ast.StructLit:
		d.Params = r.fields(v, 0)
	default:
		d.ParamType = oneLine(v)
		if el := listElem(v); el != nil {
			if st, ok := r.resolve(el).(*ast.StructLit); ok {
				d.Params = r.fields(st, 0)
			}
		}
	}
	return d, nil
}

// resolver expands references to a definition file's own definitions.
type resolver struct {
	defs map[string]ast.Expr
}

// resolve follows a reference to one of the file's definitions, unwraps close({...}) and drops a default.
func (r resolver) resolve(v ast.Expr) ast.Expr {
	for range 8 {
		switch x := v.(type) {
		case *ast.Ident:
			d, ok := r.defs[x.Name]
			if !ok {
				return v
			}
			v = d
		case *ast.CallExpr:
			if id, ok := x.Fun.(*ast.Ident); ok && id.Name == "close" && len(x.Args) == 1 {
				v = x.Args[0]
				continue
			}
			return v
		case *ast.ParenExpr:
			v = x.X
		case *ast.UnaryExpr:
			if x.Op != token.MUL {
				return v
			}
			v = x.X
		default:
			return v
		}
	}
	return v
}

// fields reads a parameter struct's fields, expanding structs, lists of structs and the file's definitions.
func (r resolver) fields(s *ast.StructLit, depth int) []Field {
	var out []Field
	for _, el := range s.Elts {
		field, ok := el.(*ast.Field)
		if !ok {
			continue
		}
		name, _, err := ast.LabelName(field.Label)
		if err != nil || strings.HasPrefix(name, "#") || strings.HasPrefix(name, "_") {
			continue
		}
		hidden, immutable := markers(field)
		if hidden {
			continue
		}
		f := Field{Name: name, Optional: field.Constraint == token.OPTION, Usage: usage(field), Immutable: immutable}
		v := field.Value
		if dv, rest, ok := splitDefault(v); ok {
			f.Default, v = oneLine(dv), rest
		}
		rv := r.resolve(v)
		if alts := r.structAlternatives(rv, depth); alts != nil {
			f.Type, f.Alternatives = "one of", alts
			out = append(out, f)
			continue
		}
		switch {
		case depth < 6 && isStruct(rv):
			if sub := r.fields(rv.(*ast.StructLit), depth+1); len(sub) > 0 {
				f.Type, f.Fields = "struct", sub
			}
		case depth < 6 && listElem(rv) != nil:
			if st, ok := r.resolve(listElem(rv)).(*ast.StructLit); ok {
				if sub := r.fields(st, depth+1); len(sub) > 0 {
					f.Type, f.Fields = "list", sub
				}
			}
		}
		if f.Type == "" {
			f.Type = oneLine(v)
		}
		out = append(out, f)
	}
	return out
}

// structAlternatives reads a | b where every disjunct is a struct: each one's fields, or nil.
func (r resolver) structAlternatives(v ast.Expr, depth int) [][]Field {
	alts := disjuncts(v)
	if len(alts) < 2 || depth >= 6 {
		return nil
	}
	var out [][]Field
	for _, a := range alts {
		st, ok := r.resolve(a).(*ast.StructLit)
		if !ok {
			return nil
		}
		out = append(out, r.fields(st, depth+1))
	}
	return out
}

func isStruct(v ast.Expr) bool { _, ok := v.(*ast.StructLit); return ok }

// splitDefault splits *d | rest into d and rest, wherever the default sits among the disjuncts.
func splitDefault(v ast.Expr) (ast.Expr, ast.Expr, bool) {
	alts := disjuncts(v)
	var def ast.Expr
	var rest []ast.Expr
	for _, a := range alts {
		if u, ok := a.(*ast.UnaryExpr); ok && u.Op == token.MUL && def == nil {
			def = u.X
			continue
		}
		rest = append(rest, a)
	}
	if def == nil {
		return nil, v, false
	}
	if len(rest) == 0 {
		return def, def, true
	}
	out := rest[0]
	for _, x := range rest[1:] {
		out = &ast.BinaryExpr{X: out, Op: token.OR, Y: x}
	}
	return def, out, true
}

// disjuncts flattens a | b | c.
func disjuncts(v ast.Expr) []ast.Expr {
	if b, ok := v.(*ast.BinaryExpr); ok && b.Op == token.OR {
		return append(disjuncts(b.X), disjuncts(b.Y)...)
	}
	if p, ok := v.(*ast.ParenExpr); ok {
		return disjuncts(p.X)
	}
	return []ast.Expr{v}
}

// listElem is the element type of [...T], or nil.
func listElem(v ast.Expr) ast.Expr {
	l, ok := v.(*ast.ListLit)
	if !ok || len(l.Elts) != 1 {
		return nil
	}
	if e, ok := l.Elts[0].(*ast.Ellipsis); ok {
		return e.Type
	}
	return nil
}

// displayType is how a page shows a field's type, from its CUE source.
var basicKinds = map[string]bool{"string": true, "int": true, "number": true, "float": true, "bool": true, "bytes": true,
	"null": true, "uint": true, "int32": true, "int64": true, "uint32": true, "uint64": true, "float64": true}

func displayType(t string) string {
	switch t {
	case "struct", "list", "one of", "":
		return t
	}
	e, err := parser.ParseExpr("type", t)
	if err != nil {
		return t
	}
	return typeText(e)
}

// typeText is a field's type as the addon catalog prints it: "a or b" for literal choices, []string, map[string]int,
// object for a struct, any for top, the kind for a constrained one (int & >=0), else its CUE source.
func typeText(v ast.Expr) string {
	alts := disjuncts(v)
	if len(alts) > 1 {
		var parts []string
		for _, a := range alts {
			parts = append(parts, typeText(a))
		}
		return strings.Join(parts, " or ")
	}
	switch x := v.(type) {
	case *ast.BasicLit:
		if x.Kind == token.STRING {
			return strings.Trim(x.Value, `"`)
		}
	case *ast.StructLit:
		// [string]: T is a map.
		if len(x.Elts) == 1 {
			if f, ok := x.Elts[0].(*ast.Field); ok {
				if l, ok := f.Label.(*ast.ListLit); ok && len(l.Elts) == 1 {
					return "map[" + typeText(l.Elts[0]) + "]" + typeText(f.Value)
				}
			}
		}
		return "object"
	case *ast.ListLit:
		if el := listElem(x); el != nil {
			if t := typeText(el); t != "" {
				return "[]" + t
			}
		}
		return "list"
	case *ast.Ident:
		if x.Name == "_" {
			return "any"
		}
	case *ast.CallExpr:
		if fn, ok := x.Fun.(*ast.Ident); ok && fn.Name == "close" {
			return "object"
		}
	case *ast.ParenExpr:
		return typeText(x.X)
	case *ast.BinaryExpr:
		if x.Op == token.AND {
			for _, side := range []ast.Expr{x.X, x.Y} {
				if id, ok := side.(*ast.Ident); ok && basicKinds[id.Name] {
					return id.Name
				}
			}
		}
	}
	return oneLine(v)
}

// deprecated says whether a definition header's labels mark it deprecated.
func deprecated(header *ast.StructLit) bool {
	for _, el := range header.Elts {
		f, ok := el.(*ast.Field)
		if !ok {
			continue
		}
		if n, _, _ := ast.LabelName(f.Label); n != "labels" {
			continue
		}
		if labels, ok := f.Value.(*ast.StructLit); ok {
			for _, key := range []string{"definition.oam.dev/deprecated", "deprecated", "custom.definition.oam.dev/deprecated"} {
				if stringField(labels, key) == "true" {
					return true
				}
			}
		}
	}
	return false
}
