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

// Package condition evaluates the CUE conditions that decide what an addon or
// a crate installs: an addon's metadata.cue entries (dependencies, system
// requirements, crate line selections) and a crate's enabled fields.
//
// Every caller states a Scope: the identifiers its conditions may read, the
// packages they may import, and the parameter schema their parameter paths
// must exist in. What a condition reads is checked when it is parsed, so a
// misspelt or out-of-scope reference fails at load, not as a quiet false.
// A condition that reads a parameter left unset is false.
package condition

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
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

// The roots a condition may read, as a Scope lists them.
const (
	RootParameter = "parameter"
	RootContext   = "context"
	RootSystem    = "system"
)

// conditionField is the field an Expression is bound to when evaluated. It is
// regular, not hidden, so it can be looked up by path.
const conditionField = "vela_condition"

// predeclared are CUE's own identifiers, always in scope.
var predeclared = map[string]bool{
	"len": true, "close": true, "and": true, "or": true, "div": true, "mod": true, "quo": true, "rem": true,
	"bool": true, "string": true, "bytes": true, "number": true, "int": true, "float": true, "uint": true,
	"int8": true, "int16": true, "int32": true, "int64": true, "int128": true,
	"uint8": true, "uint16": true, "uint32": true, "uint64": true, "uint128": true,
	"float32": true, "float64": true, "rune": true, "byte": true,
}

// Scope is what a caller's conditions may read.
type Scope struct {
	// Roots are the identifiers a condition may read, e.g. RootParameter.
	Roots []string
	// Imports are the package paths a condition file may import. Expressions
	// never import.
	Imports []string
	// Parameters, when set, is the parameter schema: every parameter path a
	// condition reads must exist in it, and its defaults fill what the inputs
	// leave out.
	Parameters *cue.Value
	// APIs, when set, are the declared system.apis names: a condition may read
	// only system.apis.<name> for one of them.
	APIs []string
}

// Inputs are the values a condition is evaluated with.
type Inputs struct {
	Parameter map[string]any
	Context   map[string]any
	// APIs are the system.apis results: whether each named API is served.
	APIs map[string]bool
}

// Compiler compiles CUE that imports packages, such as a cuex compiler.
type Compiler interface {
	CompileString(ctx context.Context, src string) (cue.Value, error)
}

// Error is a condition that could not be evaluated, naming where it was
// written and what it said.
type Error struct {
	Where  string
	Source string
	Err    error
}

func (e *Error) Error() string {
	return fmt.Sprintf("%s: if %s: %v", e.Where, e.Source, e.Err)
}

func (e *Error) Unwrap() error { return e.Err }

// Expression is one condition expression, such as an entry's `if`.
type Expression struct {
	// Where names the condition in errors, e.g. "metadata.cue: dependencies[1] (fluxcd)".
	Where string
	// Source is the expression as written.
	Source string
	// Reads is what the expression reads, so a form can place it.
	Reads Reads
	// params is the parameter schema, nil when the scope has none.
	params *cue.Value
}

// Reads are the parameter paths and system.apis names an expression reads,
// each once, sorted.
type Reads struct {
	Parameters [][]string `json:"parameters,omitempty"`
	APIs       []string   `json:"apis,omitempty"`
}

func readsOf(n ast.Node) Reads {
	var r Reads
	seen := map[string]bool{}
	walkRefs(n, func(*ast.Ident) {}, func(root string, path []string) {
		key := root + "." + strings.Join(path, ".")
		if seen[key] {
			return
		}
		seen[key] = true
		switch {
		case root == RootParameter:
			r.Parameters = append(r.Parameters, path)
		case root == RootSystem && len(path) >= 2 && path[0] == "apis":
			r.APIs = append(r.APIs, path[1])
		}
	})
	sort.Slice(r.Parameters, func(i, j int) bool {
		return strings.Join(r.Parameters[i], ".") < strings.Join(r.Parameters[j], ".")
	})
	sort.Strings(r.APIs)
	return r
}

// ParseExpression parses src and checks what it reads against scope.
func ParseExpression(where, src string, scope Scope) (*Expression, error) {
	expr, err := parser.ParseExpr(where, src)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", where, err)
	}
	return newExpression(where, expr, scope)
}

func newExpression(where string, expr ast.Expr, scope Scope) (*Expression, error) {
	src, err := format.Node(expr)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", where, err)
	}
	astutil.ResolveExpr(expr, func(token.Pos, string, ...interface{}) {})
	if _, err := checkReads(expr, scope, nil); err != nil {
		return nil, fmt.Errorf("%s: %w", where, err)
	}
	return &Expression{Where: where, Source: string(src), Reads: readsOf(expr), params: scope.Parameters}, nil
}

// Eval evaluates the expression over the parameters and their schema
// defaults. A term that reads a parameter still unset is false; the rest of
// the expression still counts.
func (e *Expression) Eval(_ context.Context, in Inputs) (bool, error) {
	params, err := withDefaults(e.params, in.Parameter)
	if err != nil {
		return false, &Error{Where: e.Where, Source: e.Source, Err: err}
	}
	in.Parameter = params
	inputs, err := inputsCUE(in)
	if err != nil {
		return false, &Error{Where: e.Where, Source: e.Source, Err: err}
	}
	expr, err := parser.ParseExpr(e.Where, e.Source)
	if err != nil {
		return false, &Error{Where: e.Where, Source: e.Source, Err: err}
	}
	src, err := format.Node(falsifyUnset(expr, in.Parameter))
	if err != nil {
		return false, &Error{Where: e.Where, Source: e.Source, Err: err}
	}
	v := cuecontext.New().CompileString(inputs + conditionField + ": (" + string(src) + ")\n")
	return boolAt(v, conditionField, e.Where, e.Source)
}

// File is a CUE file whose field decides, such as a crate's _version.cue and
// its enabled. Other fields in the file may help compute it.
type File struct {
	Name    string
	Field   string
	src     string
	imports []string
	params  *cue.Value
}

// ParseFile parses a CUE file deciding by field, and checks its imports and
// what it reads against scope.
func ParseFile(name, src, field string, scope Scope) (*File, error) {
	f, err := parser.ParseFile(name, src)
	if err != nil {
		return nil, err
	}
	allowed := map[string]bool{}
	for _, p := range scope.Imports {
		allowed[p] = true
	}
	var imports []string
	for _, spec := range f.Imports {
		p, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		if !allowed[p] {
			return nil, fmt.Errorf("%s: imports %s; allowed: %s", name, p, listOrNone(scope.Imports))
		}
		imports = append(imports, p)
	}
	astutil.Resolve(f, func(token.Pos, string, ...interface{}) {})
	importNames := map[string]bool{}
	for _, spec := range f.Imports {
		importNames[importName(spec)] = true
	}
	if _, err := checkReads(f, scope, importNames); err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	return &File{Name: name, Field: field, src: src, imports: imports, params: scope.Parameters}, nil
}

// Eval evaluates the file and reports its field's value, and whether the file
// sets the field at all. A file that imports needs compiler. In every field,
// a term that reads a parameter still unset is false.
func (f *File) Eval(ctx context.Context, in Inputs, compiler Compiler) (value bool, present bool, err error) {
	if in.Parameter, err = withDefaults(f.params, in.Parameter); err != nil {
		return false, false, fmt.Errorf("%s: %w", f.Name, err)
	}
	inputs, err := inputsCUE(in)
	if err != nil {
		return false, false, err
	}
	parsed, err := parser.ParseFile(f.Name, f.src)
	if err != nil {
		return false, false, err
	}
	falsifyUnsetFields(parsed.Decls, in.Parameter)
	body, err := format.Node(parsed)
	if err != nil {
		return false, false, fmt.Errorf("%s: %w", f.Name, err)
	}
	src := string(body) + "\n" + inputs
	var v cue.Value
	if len(f.imports) > 0 {
		if compiler == nil {
			return false, false, fmt.Errorf("%s imports %s but no compiler was given", f.Name, strings.Join(f.imports, ", "))
		}
		if v, err = compiler.CompileString(ctx, src); err != nil {
			return false, false, fmt.Errorf("%s: %w", f.Name, err)
		}
	} else {
		v = cuecontext.New().CompileString(src)
	}
	if !v.LookupPath(cue.ParsePath(f.Field)).Exists() {
		return false, false, nil
	}
	b, err := boolAt(v, f.Field, f.Name, f.Field)
	return b, true, err
}

// Entry is one struct in a Document: a list element, or a struct carrying an
// `if`.
type Entry struct {
	// Path is where it sits, e.g. "crates.crossplane.lines[1]".
	Path string
	// Fields are its fields other than `if`.
	Fields map[string]any
	// Condition is its `if`, nil when it always applies.
	Condition *Expression
}

// Document is a CUE file of entries, such as an addon's metadata.cue.
type Document struct {
	Name    string
	Entries []Entry
	// Static is everything in the document outside its entries, such as
	// system.apis declarations.
	Static map[string]any
}

// ParseDocument reads every entry of a document, its fields and its
// condition, without evaluating any condition. Fields must be static.
func ParseDocument(name, src string, scope Scope) (*Document, error) {
	f, err := parser.ParseFile(name, src)
	if err != nil {
		return nil, err
	}
	if len(f.Imports) > 0 {
		return nil, fmt.Errorf("%s: imports are not allowed", name)
	}
	doc := &Document{Name: name}
	var walkErr error
	collectEntries(f.Decls, "", func(path string, st *ast.StructLit) {
		if walkErr != nil {
			return
		}
		e, err := newEntry(name, path, st, scope)
		if err != nil {
			walkErr = err
			return
		}
		doc.Entries = append(doc.Entries, *e)
	})
	if walkErr != nil {
		return nil, walkErr
	}
	src2, err := format.Node(&ast.File{Decls: staticDecls(f.Decls)})
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	doc.Static = map[string]any{}
	if err := cuecontext.New().CompileBytes(src2).Decode(&doc.Static); err != nil {
		return nil, fmt.Errorf("%s: fields outside entries must be static: %w", name, err)
	}
	return doc, nil
}

// staticDecls is decls without its entries: a struct carrying `if` and a list
// of structs are left out, and a struct left empty goes with them.
func staticDecls(decls []ast.Decl) []ast.Decl {
	var out []ast.Decl
	for _, d := range decls {
		fd, ok := d.(*ast.Field)
		if !ok {
			continue
		}
		switch v := fd.Value.(type) {
		case *ast.StructLit:
			if hasIf(v) {
				continue
			}
			inner := staticDecls(v.Elts)
			if len(inner) == 0 {
				continue
			}
			out = append(out, &ast.Field{Label: fd.Label, Value: &ast.StructLit{Elts: inner}})
		case *ast.ListLit:
			if listOfStructs(v) {
				continue
			}
			out = append(out, fd)
		default:
			out = append(out, fd)
		}
	}
	return out
}

func listOfStructs(l *ast.ListLit) bool {
	for _, el := range l.Elts {
		if _, ok := el.(*ast.StructLit); ok {
			return true
		}
	}
	return false
}

// Select returns the entries whose condition holds, in document order.
func (d *Document) Select(ctx context.Context, in Inputs) ([]Entry, error) {
	var out []Entry
	for _, e := range d.Entries {
		if e.Condition != nil {
			ok, err := e.Condition.Eval(ctx, in)
			if err != nil {
				return nil, err
			}
			if !ok {
				continue
			}
		}
		out = append(out, e)
	}
	return out, nil
}

func newEntry(doc, path string, st *ast.StructLit, scope Scope) (*Entry, error) {
	var cond ast.Expr
	rest := &ast.StructLit{}
	for _, el := range st.Elts {
		if fd, ok := el.(*ast.Field); ok && labelName(fd.Label) == "if" {
			cond = fd.Value
			continue
		}
		rest.Elts = append(rest.Elts, el)
	}
	src, err := format.Node(rest)
	if err != nil {
		return nil, fmt.Errorf("%s: %s: %w", doc, path, err)
	}
	v := cuecontext.New().CompileBytes(src)
	fields := map[string]any{}
	if err := v.Decode(&fields); err != nil {
		return nil, fmt.Errorf("%s: %s: fields other than if must be static: %w", doc, path, err)
	}
	e := &Entry{Path: path, Fields: fields}
	if cond != nil {
		where := doc + ": " + path
		for _, k := range []string{"name", "apiVersion", "api"} {
			if s, ok := fields[k].(string); ok {
				where += " (" + s + ")"
				break
			}
		}
		if e.Condition, err = newExpression(where, cond, scope); err != nil {
			return nil, err
		}
	}
	return e, nil
}

// collectEntries walks decls, calling fn for every list element struct and
// every struct with an `if` field, without descending into either.
func collectEntries(decls []ast.Decl, prefix string, fn func(string, *ast.StructLit)) {
	for _, d := range decls {
		fd, ok := d.(*ast.Field)
		if !ok {
			continue
		}
		path := labelName(fd.Label)
		if prefix != "" {
			path = prefix + "." + path
		}
		collectValue(fd.Value, path, fn)
	}
}

func collectValue(v ast.Expr, path string, fn func(string, *ast.StructLit)) {
	switch x := v.(type) {
	case *ast.StructLit:
		if hasIf(x) {
			fn(path, x)
			return
		}
		collectEntries(x.Elts, path, fn)
	case *ast.ListLit:
		for i, el := range x.Elts {
			p := fmt.Sprintf("%s[%d]", path, i)
			if st, ok := el.(*ast.StructLit); ok {
				fn(p, st)
				continue
			}
			collectValue(el, p, fn)
		}
	}
}

func hasIf(st *ast.StructLit) bool {
	for _, el := range st.Elts {
		if fd, ok := el.(*ast.Field); ok && labelName(fd.Label) == "if" {
			return true
		}
	}
	return false
}

// checkReads refuses a free identifier outside scope.Roots and, with a
// parameter schema, a parameter path the schema does not declare. It returns
// the parameter paths read.
func checkReads(n ast.Node, scope Scope, importNames map[string]bool) ([][]string, error) {
	roots := map[string]bool{}
	for _, r := range scope.Roots {
		roots[r] = true
	}
	var paths, systemPaths [][]string
	var err error
	walkRefs(n, func(id *ast.Ident) {
		if err != nil || id.Node != nil || predeclared[id.Name] || importNames[id.Name] {
			return
		}
		if !roots[id.Name] {
			err = fmt.Errorf("may read only %s; found %s", listOrNone(scope.Roots), id.Name)
		}
	}, func(root string, path []string) {
		switch root {
		case RootParameter:
			paths = append(paths, path)
		case RootSystem:
			systemPaths = append(systemPaths, path)
		}
	})
	if err != nil {
		return nil, err
	}
	if scope.APIs != nil {
		apis := map[string]bool{}
		for _, a := range scope.APIs {
			apis[a] = true
		}
		for _, p := range systemPaths {
			if len(p) < 2 || p[0] != "apis" {
				return nil, fmt.Errorf("reads system.%s; only system.apis.<name> may be read", strings.Join(p, "."))
			}
			if !apis[p[1]] {
				return nil, fmt.Errorf("reads system.apis.%s, which is not declared; declared: %s", p[1], listOrNone(scope.APIs))
			}
		}
	}
	if scope.Parameters != nil {
		for _, p := range paths {
			if !declared(*scope.Parameters, p) {
				return nil, fmt.Errorf("reads parameter.%s, which the parameters do not declare", strings.Join(p, "."))
			}
		}
	}
	return paths, nil
}

// walkRefs calls ref for every identifier used as a reference (not a label or
// a selector) and param for every static <root>.<path> read.
func walkRefs(n ast.Node, ref func(*ast.Ident), param func(string, []string)) {
	ast.Walk(n, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.Field:
			if x.Value != nil {
				walkRefs(x.Value, ref, param)
			}
			return false
		case *ast.ImportDecl:
			return false
		case *ast.SelectorExpr, *ast.IndexExpr:
			if root, path := selectorPath(x.(ast.Expr)); root != nil {
				ref(root)
				if len(path) > 0 {
					param(root.Name, path)
				}
				return false
			}
			if s, ok := x.(*ast.SelectorExpr); ok {
				walkRefs(s.X, ref, param)
				return false
			}
		case *ast.Ident:
			ref(x)
		}
		return true
	}, nil)
}

// selectorPath unwinds a chain of selectors and string indexes to its root
// identifier and static path. root is nil when the chain is not static.
func selectorPath(e ast.Expr) (*ast.Ident, []string) {
	var rev []string
	for {
		switch x := e.(type) {
		case *ast.SelectorExpr:
			rev = append(rev, labelName(x.Sel))
			e = x.X
		case *ast.IndexExpr:
			lit, ok := x.Index.(*ast.BasicLit)
			if !ok {
				return nil, nil
			}
			s, err := strconv.Unquote(lit.Value)
			if err != nil {
				return nil, nil
			}
			rev = append(rev, s)
			e = x.X
		case *ast.Ident:
			path := make([]string, len(rev))
			for i := range rev {
				path[i] = rev[len(rev)-1-i]
			}
			return x, path
		default:
			return nil, nil
		}
	}
}

func declared(schema cue.Value, path []string) bool {
	v := schema
	for _, p := range path {
		next := v.LookupPath(cue.MakePath(cue.Str(p)))
		if !next.Exists() {
			next = v.LookupPath(cue.MakePath(cue.Str(p).Optional()))
		}
		if !next.Exists() {
			next = v.LookupPath(cue.MakePath(cue.AnyString))
		}
		if !next.Exists() {
			return false
		}
		v = next
	}
	return true
}

// DescribeParameterError reads an error from validating parameters against
// their schema as one clause per parameter, such as `parameter installWith:
// conflicting values "vela" and "helm"`, leaving out CUE's disjunction
// summaries.
func DescribeParameterError(err error) string {
	var order []string
	msgs := map[string][]string{}
	for _, e := range cueerrors.Errors(err) {
		path := e.Path()
		if len(path) > 0 && path[0] == RootParameter {
			path = path[1:]
		}
		key := strings.Join(path, ".")
		format, args := e.Msg()
		msg := fmt.Sprintf(format, args...)
		if strings.HasSuffix(msg, "errors in empty disjunction:") {
			continue
		}
		if _, seen := msgs[key]; !seen {
			order = append(order, key)
		}
		msgs[key] = append(msgs[key], msg)
	}
	if len(order) == 0 {
		return "parameter: " + err.Error()
	}
	clauses := make([]string, 0, len(order))
	for _, k := range order {
		clauses = append(clauses, "parameter "+k+": "+strings.Join(msgs[k], "; "))
	}
	return strings.Join(clauses, ". ")
}

// withDefaults returns values over the schema's defaults: every field the
// values or a default make concrete. A value the schema refuses is an error.
func withDefaults(schema *cue.Value, values map[string]any) (map[string]any, error) {
	if schema == nil {
		return values, nil
	}
	if values == nil {
		values = map[string]any{}
	}
	u := schema.Unify(schema.Context().Encode(values))
	if err := u.Validate(); err != nil {
		return nil, errors.New(DescribeParameterError(err))
	}
	out, _ := concrete(u).(map[string]any)
	if out == nil {
		out = map[string]any{}
	}
	return out, nil
}

// concrete is v with its defaults taken, keeping only what is concrete.
func concrete(v cue.Value) any {
	d, _ := v.Default()
	if d.IncompleteKind() == cue.StructKind {
		out := map[string]any{}
		it, err := d.Fields()
		if err != nil {
			return nil
		}
		for it.Next() {
			if c := concrete(it.Value()); c != nil {
				out[it.Selector().Unquoted()] = c
			}
		}
		return out
	}
	if !d.IsConcrete() {
		return nil
	}
	var x any
	if err := d.Decode(&x); err != nil {
		return nil
	}
	return x
}

// falsifyUnset returns expr with every term that reads an unset parameter
// replaced by false. A term is an operand of && or ||, through parentheses;
// the input nodes are not changed.
func falsifyUnset(expr ast.Expr, params map[string]any) ast.Expr {
	switch x := expr.(type) {
	case *ast.ParenExpr:
		return &ast.ParenExpr{X: falsifyUnset(x.X, params)}
	case *ast.BinaryExpr:
		if x.Op == token.LAND || x.Op == token.LOR {
			return &ast.BinaryExpr{X: falsifyUnset(x.X, params), Op: x.Op, Y: falsifyUnset(x.Y, params)}
		}
	}
	var paths [][]string
	walkRefs(expr, func(*ast.Ident) {}, func(root string, path []string) {
		if root == RootParameter {
			paths = append(paths, path)
		}
	})
	if unset(paths, params) {
		return ast.NewBool(false)
	}
	return expr
}

// falsifyUnsetFields applies falsifyUnset to every field value in decls,
// descending into structs.
func falsifyUnsetFields(decls []ast.Decl, params map[string]any) {
	for _, d := range decls {
		fd, ok := d.(*ast.Field)
		if !ok || fd.Value == nil {
			continue
		}
		switch v := fd.Value.(type) {
		case *ast.StructLit:
			falsifyUnsetFields(v.Elts, params)
		case *ast.ListLit:
		default:
			fd.Value = falsifyUnset(v, params)
		}
	}
}

func unset(paths [][]string, params map[string]any) bool {
	for _, p := range paths {
		var cur any = params
		for _, s := range p {
			m, ok := cur.(map[string]any)
			if !ok {
				return true
			}
			if cur, ok = m[s]; !ok {
				return true
			}
		}
	}
	return false
}

func inputsCUE(in Inputs) (string, error) {
	var b strings.Builder
	for _, kv := range []struct {
		name string
		v    any
	}{
		{RootParameter, orEmpty(in.Parameter)},
		{RootContext, orEmpty(in.Context)},
		{RootSystem, map[string]any{"apis": in.APIs}},
	} {
		raw, err := json.Marshal(kv.v)
		if err != nil {
			return "", fmt.Errorf("encode %s: %w", kv.name, err)
		}
		b.WriteString(kv.name + ": " + string(raw) + "\n")
	}
	return b.String(), nil
}

func orEmpty(m map[string]any) map[string]any {
	if m == nil {
		return map[string]any{}
	}
	return m
}

func boolAt(v cue.Value, field, where, src string) (bool, error) {
	f := v.LookupPath(cue.ParsePath(field))
	if err := f.Err(); err != nil {
		return false, &Error{Where: where, Source: src, Err: err}
	}
	if f.IncompleteKind() != cue.BoolKind {
		return false, &Error{Where: where, Source: src, Err: fmt.Errorf("not a bool (found %v)", f)}
	}
	b, err := f.Bool()
	if err != nil {
		return false, &Error{Where: where, Source: src, Err: err}
	}
	return b, nil
}

func labelName(l ast.Label) string {
	name, _, err := ast.LabelName(l)
	if err != nil {
		if id, ok := l.(*ast.Ident); ok {
			return id.Name
		}
	}
	return name
}

func importName(spec *ast.ImportSpec) string {
	if spec.Name != nil {
		return spec.Name.Name
	}
	p, _ := strconv.Unquote(spec.Path.Value)
	if i := strings.LastIndex(p, "/"); i >= 0 {
		p = p[i+1:]
	}
	return p
}

func listOrNone(s []string) string {
	if len(s) == 0 {
		return "none"
	}
	c := append([]string(nil), s...)
	sort.Strings(c)
	return strings.Join(c, ", ")
}
