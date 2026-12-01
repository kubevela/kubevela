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
	"fmt"
	"path"
	"regexp"
	"sort"
	"strings"

	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/format"
	"cuelang.org/go/cue/parser"
	"cuelang.org/go/cue/token"
)

// Example is a curated example of calling provider functions: a CUE file that imports the packages it calls. It is
// shown on the page of each function it calls, at every patch it fits (exampleFits).
type Example struct {
	// File is where the example comes from, for reports.
	File string `json:"file"`
	// Title is the comment block the file starts with.
	Title  string `json:"title,omitempty"`
	Source string `json:"source"`
	Calls  []Use  `json:"calls"`
	// Dir is the provider directory the example sits beside, from its repository's root; the contexts that import
	// that package are the ones the example is checked in.
	Dir string `json:"-"`
}

// CallSite is a field in a shipped definition that calls a provider function.
type CallSite struct {
	Definition string `json:"definition"`
	Source     string `json:"source"`
}

// readExample reads an example file, resolving the calls it makes through the wrappers it may use.
func readExample(file string, src []byte, w wrappers) (Example, error) {
	if _, err := parser.ParseFile(path.Base(file), src); err != nil {
		return Example{}, err
	}
	ex := Example{File: file}
	// A curated example is named <repository>:<path from its root>; its directory is the one above examples/.
	if _, rel, ok := strings.Cut(file, ":"); ok {
		if i := strings.LastIndex(rel, "/examples/"); i >= 0 {
			ex.Dir = rel[:i]
		}
	}
	lines := strings.Split(strings.TrimSpace(string(src)), "\n")
	var title []string
	for len(lines) > 0 && strings.HasPrefix(strings.TrimSpace(lines[0]), "//") {
		title = append(title, strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(lines[0]), "//")))
		lines = lines[1:]
	}
	ex.Title = strings.Join(title, " ")
	ex.Source = strings.TrimSpace(strings.Join(lines, "\n"))
	var err error
	if ex.Calls, err = uses(src, w); err != nil {
		return Example{}, err
	}
	return ex, nil
}

// callSites lists, for each provider function a definition calls, the fields that call it: x: pkg.#Fn & {...}.
// Calls through a wrapper are filed under the function behind it.
func callSites(def string, src []byte, w wrappers) (map[string][]CallSite, error) {
	f, err := parser.ParseFile("definition.cue", src)
	if err != nil {
		return nil, err
	}
	pkgs := imports(f)
	out := map[string][]CallSite{}
	ast.Walk(f, func(n ast.Node) bool {
		field, ok := n.(*ast.Field)
		if !ok {
			return true
		}
		v := field.Value
		if b, ok := v.(*ast.BinaryExpr); ok && b.Op == token.AND {
			v = b.X
		}
		sel, ok := v.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		x, ok := sel.X.(*ast.Ident)
		if !ok {
			return true
		}
		p, ok := pkgs[x.Name]
		fn, _, _ := ast.LabelName(sel.Sel)
		if !ok || !strings.HasPrefix(fn, "#") {
			return true
		}
		u := Use{Package: p, Function: fn}
		if a, ok := w[p][fn]; ok {
			u = a
		}
		b, err := format.Node(field)
		if err != nil {
			return true
		}
		key := u.Package + "." + u.Function
		out[key] = append(out[key], CallSite{Definition: def, Source: string(b)})
		// A group's body holds calls of its own.
		return true
	}, nil)
	return out, nil
}

// shortest keeps the n shortest call sites, one per definition, shortest first.
func shortest(sites []CallSite, n int) []CallSite {
	sort.SliceStable(sites, func(i, j int) bool { return len(sites[i].Source) < len(sites[j].Source) })
	var out []CallSite
	seen := map[string]bool{}
	for _, s := range sites {
		if len(out) == n {
			break
		}
		if !seen[s.Definition] {
			seen[s.Definition] = true
			out = append(out, s)
		}
	}
	return out
}

var (
	actionHeading = regexp.MustCompile(`(?m)^### (\w+)\s*$`)
	exampleBlock  = regexp.MustCompile("(?s)\\*\\*Example\\*\\*\\s*```[a-z]*\\n(.*?)```")
)

// actionsDocExamples reads the examples on the 1.9 docs' CUE actions page (kept as examples/vela-op-v1.9.md),
// which are written for vela/op before 1.10: one per function heading.
func actionsDocExamples(file string, md []byte, w wrappers) ([]Example, error) {
	var out []Example
	heads := actionHeading.FindAllSubmatchIndex(md, -1)
	for i, h := range heads {
		end := len(md)
		if i+1 < len(heads) {
			end = heads[i+1][0]
		}
		m := exampleBlock.FindSubmatch(md[h[1]:end])
		if m == nil {
			continue
		}
		name := string(md[h[2]:h[3]])
		ex, err := readExample(file+"#"+strings.ToLower(name), m[1], w)
		if err != nil {
			return nil, fmt.Errorf("%s, %s: %w", file, name, err)
		}
		out = append(out, ex)
	}
	return out, nil
}

// exampleFits checks an example from its CUE syntax alone: each call is to a function the patch has, in the
// example's context, and sets only fields that function declares, with values of the kind each declares (a string
// where it takes a string, a struct where it takes a struct). Functions end in ..., so this is also what catches an
// example written for another layout, such as 1.9's flat fields against a function that takes $params.
func exampleFits(src []byte, context string, w wrappers, fns map[string]Function, types map[string]bool) error {
	f, err := parser.ParseFile("example.cue", src)
	if err != nil {
		return err
	}
	pkgs := imports(f)
	var problems []string
	ast.Walk(f, func(n ast.Node) bool {
		field, ok := n.(*ast.Field)
		if !ok {
			return true
		}
		v := field.Value
		var args *ast.StructLit
		if b, ok := v.(*ast.BinaryExpr); ok && b.Op == token.AND {
			v = b.X
			args, _ = b.Y.(*ast.StructLit)
		}
		sel, ok := v.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		x, ok := sel.X.(*ast.Ident)
		if !ok {
			return true
		}
		p, known := pkgs[x.Name]
		name, _, _ := ast.LabelName(sel.Sel)
		if !known || !strings.HasPrefix(name, "#") {
			return true
		}
		u := Use{Package: p, Function: name}
		if a, ok := w[p][name]; ok {
			u = a
		}
		fn, ok := fns[fnKey(context, u.Package, u.Function)]
		if !ok && types[fnKey(context, u.Package, u.Function)] {
			return true
		}
		if !ok {
			problems = append(problems, fmt.Sprintf("calls %s.%s, which this patch doesn't have in a %s", u.Package, u.Function, context))
			return false
		}
		if args != nil {
			for _, bad := range argProblems(args, fn) {
				problems = append(problems, fmt.Sprintf("%s on %s.%s", bad, u.Package, u.Function))
			}
		}
		return true
	}, nil)
	if len(problems) > 0 {
		return fmt.Errorf("%s", strings.Join(problems, "; "))
	}
	return nil
}

// argProblems lists what args sets that fn doesn't declare, or sets to the wrong kind, looking inside $params and
// $returns for a function that takes them.
func argProblems(args *ast.StructLit, fn Function) []string {
	if fn.Extends != "" || (len(fn.Params) == 0 && len(fn.Returns) == 0) {
		// A composite or an open container such as #Steps: anything goes.
		return nil
	}
	if fn.Flat {
		return fieldProblems(args, fn.Params, "")
	}
	var out []string
	for _, el := range args.Elts {
		field, ok := el.(*ast.Field)
		if !ok {
			continue
		}
		name, _, err := ast.LabelName(field.Label)
		if err != nil || strings.HasPrefix(name, "#") || strings.HasPrefix(name, "_") {
			continue
		}
		inner, isStruct := field.Value.(*ast.StructLit)
		_, isScalar := field.Value.(*ast.BasicLit)
		_, isList := field.Value.(*ast.ListLit)
		switch {
		case (name == "$params" || name == "$returns") && (isScalar || isList):
			out = append(out, "sets "+name+" to a value that isn't a struct")
		case name == "$params" && isStruct:
			out = append(out, fieldProblems(inner, fn.Params, "$params.")...)
		case name == "$returns" && isStruct:
			out = append(out, fieldProblems(inner, fn.Returns, "$returns.")...)
		case name != "$params" && name != "$returns":
			out = append(out, "sets "+name+", which it doesn't declare (it takes $params)")
		}
	}
	return out
}

// fieldProblems checks the fields a struct sets against the fields declared for it, recursing into declared
// structs.
func fieldProblems(s *ast.StructLit, declared []Field, prefix string) []string {
	byName := map[string]Field{}
	for _, f := range declared {
		byName[f.Name] = f
	}
	var out []string
	for _, el := range s.Elts {
		field, ok := el.(*ast.Field)
		if !ok {
			continue
		}
		name, _, err := ast.LabelName(field.Label)
		if err != nil || strings.HasPrefix(name, "#") || strings.HasPrefix(name, "_") {
			continue
		}
		d, ok := byName[name]
		if !ok {
			out = append(out, "sets "+prefix+name+", which it doesn't declare")
			continue
		}
		if inner, ok := field.Value.(*ast.StructLit); ok && len(d.Fields) > 0 {
			out = append(out, fieldProblems(inner, d.Fields, prefix+name+".")...)
			continue
		}
		if got := literalKind(field.Value); got != "" {
			if want := declaredKinds(d); len(want) > 0 && !want[got] {
				out = append(out, fmt.Sprintf("sets %s%s to a %s, where it takes %s", prefix, name, got, d.Type))
			}
		}
	}
	return out
}

// literalKind is the kind of a literal value: string, number, bool, struct or list; "" for anything else (a
// reference, an expression), which isn't checked.
func literalKind(e ast.Expr) string {
	switch e := e.(type) {
	case *ast.BasicLit:
		switch e.Kind {
		case token.STRING:
			return "string"
		case token.INT, token.FLOAT:
			return "number"
		case token.TRUE, token.FALSE:
			return "bool"
		}
	case *ast.Ident:
		if e.Name == "true" || e.Name == "false" {
			return "bool"
		}
	case *ast.StructLit:
		return "struct"
	case *ast.ListLit:
		return "list"
	case *ast.Interpolation:
		return "string"
	}
	return ""
}

// declaredKinds reads the kinds a field's declared type allows, from its source: string | *"x", {...}, [...string],
// int, bool. A type naming anything else (a definition, _) allows anything, and gives none.
func declaredKinds(f Field) map[string]bool {
	if f.Type == "struct" {
		return map[string]bool{"struct": true}
	}
	out := map[string]bool{}
	for _, alt := range append(strings.Split(f.Type, "|"), f.Default) {
		alt = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(alt), "*"))
		switch {
		case alt == "":
		case alt == "string" || strings.HasPrefix(alt, `"`) || strings.HasPrefix(alt, "=~") || strings.HasPrefix(alt, "!="):
			out["string"] = true
		case alt == "int" || alt == "number" || alt == "float" || alt == "uint" || (alt[0] >= '0' && alt[0] <= '9') || strings.HasPrefix(alt, ">") || strings.HasPrefix(alt, "<"):
			out["number"] = true
		case alt == "bool" || alt == "true" || alt == "false":
			out["bool"] = true
		case strings.HasPrefix(alt, "{"):
			out["struct"] = true
		case strings.HasPrefix(alt, "["):
			out["list"] = true
		default:
			return nil
		}
	}
	return out
}
