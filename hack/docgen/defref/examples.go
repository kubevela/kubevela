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
	"strconv"
	"strings"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/cuecontext"
	"cuelang.org/go/cue/format"
	"cuelang.org/go/cue/parser"
	"cuelang.org/go/cue/token"

	"github.com/oam-dev/kubevela/pkg/cue/upgrade"
)

// Example is a curated example of calling provider functions: a CUE file that imports the packages it calls. It is
// shown on the page of each function it calls, at every patch it compiles against.
type Example struct {
	// File is where the example comes from, for reports.
	File string `json:"file"`
	// Title is the comment block the file starts with.
	Title  string `json:"title,omitempty"`
	Source string `json:"source"`
	Calls  []Use  `json:"calls"`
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

// compileExample checks an example against the packages a patch ships: each vela/* import is replaced by a struct of
// that package's CUE, named as the example imports it; the whole must compile and the example's fields validate. The packages' own
// imports move to the top. A call to a function the package lacks is only incomplete here: exampleFits reports it.
func compileExample(src []byte, pkgs map[string][][]byte) error {
	f, err := parser.ParseFile("example.cue", src, parser.ParseComments)
	if err != nil {
		return err
	}
	var specs []*ast.ImportSpec
	seen := map[string]bool{}
	hoist := func(s *ast.ImportSpec) {
		key := s.Path.Value
		if s.Name != nil {
			key = s.Name.Name + " " + key
		}
		if !seen[key] {
			seen[key] = true
			specs = append(specs, &ast.ImportSpec{Name: s.Name, Path: ast.NewString(mustUnquote(s.Path.Value))})
		}
	}
	var body []ast.Decl
	var own []string
	bound := map[string]string{} // import name -> the let it is bound to
	for _, decl := range f.Decls {
		imp, ok := decl.(*ast.ImportDecl)
		if !ok {
			if field, ok := decl.(*ast.Field); ok {
				if name, _, err := ast.LabelName(field.Label); err == nil {
					own = append(own, name)
				}
			}
			body = append(body, decl)
			continue
		}
		for _, spec := range imp.Specs {
			p := mustUnquote(spec.Path.Value)
			if !strings.HasPrefix(p, "vela/") {
				hoist(spec)
				continue
			}
			files, ok := pkgs[p]
			if !ok {
				return fmt.Errorf("imports %s, which this patch doesn't have", p)
			}
			name := path.Base(p)
			if spec.Name != nil {
				name = spec.Name.Name
			}
			var elts []ast.Decl
			for i, src := range files {
				pf, err := parser.ParseFile(fmt.Sprintf("%s-%d.cue", name, i), src)
				if err != nil {
					return fmt.Errorf("%s: %w", p, err)
				}
				for _, d := range pf.Decls {
					switch d := d.(type) {
					case *ast.ImportDecl:
						for _, s := range d.Specs {
							hoist(s)
						}
					case *ast.Package:
					default:
						elts = append(elts, d)
					}
				}
			}
			// A let, not a field: only what the example reaches is evaluated, as when the engine imports it. Its name
			// can't be the import's, which a field inside the package may share (vela/config's $params: config).
			bound[name] = "__pkg_" + name
			body = append(body, &ast.LetClause{Ident: ast.NewIdent(bound[name]), Expr: &ast.StructLit{Elts: elts}})
		}
	}
	for _, d := range body {
		ast.Walk(d, func(n ast.Node) bool {
			if sel, ok := n.(*ast.SelectorExpr); ok {
				if x, ok := sel.X.(*ast.Ident); ok && bound[x.Name] != "" {
					sel.X = ast.NewIdent(bound[x.Name])
				}
			}
			return true
		}, nil)
	}
	out := &ast.File{}
	if len(specs) > 0 {
		out.Decls = append(out.Decls, &ast.ImportDecl{Specs: specs})
	}
	out.Decls = append(out.Decls, body...)
	b, err := format.Node(out)
	if err != nil {
		return err
	}
	// Older packages add lists with +, which the CUE of their day allowed; rewrite it as KubeVela does definitions.
	up, err := upgrade.Upgrade(string(b))
	if err != nil {
		return err
	}
	v := cuecontext.New().CompileString(up)
	if v.Err() != nil {
		return v.Err()
	}
	// Only the example's own fields: a package can hold a field that is an error on purpose (1.9's NoExist: _|_).
	for _, name := range own {
		if err := v.LookupPath(cue.MakePath(cue.Str(name))).Validate(); err != nil {
			return err
		}
	}
	return nil
}

func mustUnquote(s string) string {
	u, err := strconv.Unquote(s)
	if err != nil {
		return s
	}
	return u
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
		return false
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

// actionsDocExamples reads the examples on the site's CUE actions page (platform-engineers/workflow/cue-actions.md),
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

// exampleFits checks each call in an example sets only fields its function declares. Functions end in ..., so the
// compiler accepts any field; this is what catches an example written for another layout, such as 1.9's flat
// fields against a function that takes $params.
func exampleFits(src []byte, w wrappers, fns map[string]Function) error {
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
		b, ok := field.Value.(*ast.BinaryExpr)
		if !ok || b.Op != token.AND {
			return true
		}
		sel, ok := b.X.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		x, ok := sel.X.(*ast.Ident)
		p, known := pkgs[x.Name]
		name, _, _ := ast.LabelName(sel.Sel)
		args, isStruct := b.Y.(*ast.StructLit)
		if !ok || !known || !isStruct {
			return true
		}
		u := Use{Package: p, Function: name}
		if a, ok := w[p][name]; ok {
			u = a
		}
		fn, ok := fns[u.Package+"."+u.Function]
		if !ok {
			problems = append(problems, fmt.Sprintf("calls %s.%s, which this patch doesn't have", u.Package, u.Function))
			return false
		}
		for _, bad := range unknownFields(args, fn) {
			problems = append(problems, fmt.Sprintf("sets %s on %s.%s, which doesn't declare it", bad, u.Package, u.Function))
		}
		return false
	}, nil)
	if len(problems) > 0 {
		return fmt.Errorf("%s", strings.Join(problems, "; "))
	}
	return nil
}

// unknownFields lists the fields args sets that fn doesn't declare, looking inside $params and $returns.
func unknownFields(args *ast.StructLit, fn Function) []string {
	if fn.Extends != "" || (len(fn.Params) == 0 && len(fn.Returns) == 0) {
		// A composite or an open container such as #Steps: anything goes.
		return nil
	}
	nested := !fn.Flat
	declared := func(fs []Field) map[string]bool {
		m := map[string]bool{}
		for _, f := range fs {
			m[f.Name] = true
		}
		return m
	}
	params, returns := declared(fn.Params), declared(fn.Returns)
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
		switch {
		case name == "$params" || name == "$returns":
			inner, ok := field.Value.(*ast.StructLit)
			if !ok {
				continue
			}
			want := params
			if name == "$returns" {
				want = returns
			}
			for _, el := range inner.Elts {
				if f, ok := el.(*ast.Field); ok {
					if n, _, err := ast.LabelName(f.Label); err == nil && !want[n] {
						out = append(out, name+"."+n)
					}
				}
			}
		case nested, !params[name]:
			out = append(out, name)
		}
	}
	return out
}
