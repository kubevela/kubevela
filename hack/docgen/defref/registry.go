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
	goast "go/ast"
	goparser "go/parser"
	gotoken "go/token"
	"strconv"
	"strings"
)

// Contexts a provider package is imported in, each its own compiler. The same import path can name a different
// package in each: vela/kube is workflow's in a step, kubevela/pkg's in a component template, and kuberead's
// read-only one in a source.
const (
	stepContext     = "step"
	templateContext = "template"
	sourceContext   = "source"
)

// contexts lists them in the order pages show them.
var contexts = []string{stepContext, templateContext, sourceContext}

// registration is a provider package as KubeVela registers it: the name it is imported by (vela/<Name>) and the Go
// import path of the package holding its CUE.
type registration struct {
	Name       string
	ImportPath string
}

// stepRegistrations reads pkg/workflow/providers/compiler.go: every NewInternalPackage(name, x.GetTemplate(), ...)
// and every x.Package it lists. A name that isn't a literal is a constant in the same file; an x.Package's name is
// left empty, for its own package's ProviderName.
func stepRegistrations(src []byte) ([]registration, error) {
	f, err := goparser.ParseFile(gotoken.NewFileSet(), "compiler.go", src, 0)
	if err != nil {
		return nil, err
	}
	imps, consts := goImports(f), goConsts(f)
	var out []registration
	goast.Inspect(f, func(n goast.Node) bool {
		switch n := n.(type) {
		case *goast.CallExpr:
			sel, ok := n.Fun.(*goast.SelectorExpr)
			if !ok || sel.Sel.Name != "NewInternalPackage" || len(n.Args) < 2 {
				return true
			}
			name := goString(n.Args[0], consts)
			tmpl, ok := n.Args[1].(*goast.CallExpr)
			if !ok {
				return true
			}
			if s, ok := tmpl.Fun.(*goast.SelectorExpr); ok {
				if x, ok := s.X.(*goast.Ident); ok && name != "" {
					out = append(out, registration{Name: name, ImportPath: imps[x.Name]})
				}
			}
			return false
		case *goast.SelectorExpr:
			if r, ok := packageVar(n, imps); ok {
				out = append(out, r)
			}
		}
		return true
	})
	return out, nil
}

// compilerRegistrations reads pkg/cue/cuex/compiler.go for the packages one of its compilers is built with
// (WorkloadCompiler renders component, trait and policy templates; SourceCompiler sources): each x.Package in the
// compiler's initialiser, or in a function it calls for them (WorkloadPackages()).
func compilerRegistrations(src []byte, compiler string) ([]registration, error) {
	f, err := goparser.ParseFile(gotoken.NewFileSet(), "compiler.go", src, 0)
	if err != nil {
		return nil, err
	}
	imps := goImports(f)
	funcs := map[string]*goast.FuncDecl{}
	var init goast.Node
	for _, d := range f.Decls {
		switch d := d.(type) {
		case *goast.FuncDecl:
			funcs[d.Name.Name] = d
		case *goast.GenDecl:
			for _, s := range d.Specs {
				if vs, ok := s.(*goast.ValueSpec); ok && len(vs.Names) == 1 && vs.Names[0].Name == compiler && len(vs.Values) == 1 {
					init = vs.Values[0]
				}
			}
		}
	}
	if init == nil {
		return nil, nil
	}
	var out []registration
	var walk func(goast.Node)
	walk = func(n goast.Node) {
		goast.Inspect(n, func(n goast.Node) bool {
			switch n := n.(type) {
			case *goast.CallExpr:
				if id, ok := n.Fun.(*goast.Ident); ok && funcs[id.Name] != nil {
					walk(funcs[id.Name])
				}
			case *goast.SelectorExpr:
				if r, ok := packageVar(n, imps); ok {
					out = append(out, r)
				}
			}
			return true
		})
	}
	walk(init)
	return out, nil
}

// packageVar reads x.Package, a provider package's own exported Package, as a registration named by that package.
func packageVar(sel *goast.SelectorExpr, imps map[string]string) (registration, bool) {
	x, ok := sel.X.(*goast.Ident)
	if !ok || sel.Sel.Name != "Package" || imps[x.Name] == "" {
		return registration{}, false
	}
	return registration{ImportPath: imps[x.Name]}, true
}

// providerName is the ProviderName constant a provider package's Go source declares, or "".
func providerName(srcs [][]byte) string {
	for _, src := range srcs {
		f, err := goparser.ParseFile(gotoken.NewFileSet(), "provider.go", src, 0)
		if err != nil {
			continue
		}
		if v := goConsts(f)["ProviderName"]; v != "" {
			return v
		}
	}
	return ""
}

// wrappedPackage is the import path of the provider package whose name and template a package's Package is built
// from (NewInternalPackage(x.ProviderName, ...)), as a package that only replaces another's Go functions is, or "".
func wrappedPackage(srcs [][]byte) string {
	for _, src := range srcs {
		f, err := goparser.ParseFile(gotoken.NewFileSet(), "provider.go", src, 0)
		if err != nil {
			continue
		}
		imps, found := goImports(f), ""
		goast.Inspect(f, func(n goast.Node) bool {
			c, ok := n.(*goast.CallExpr)
			if !ok || found != "" {
				return found == ""
			}
			if s, ok := c.Fun.(*goast.SelectorExpr); !ok || s.Sel.Name != "NewInternalPackage" || len(c.Args) == 0 {
				return true
			}
			if a, ok := c.Args[0].(*goast.SelectorExpr); ok && a.Sel.Name == "ProviderName" {
				if x, ok := a.X.(*goast.Ident); ok {
					found = imps[x.Name]
				}
			}
			return false
		})
		if found != "" {
			return found
		}
	}
	return ""
}

// extendedPackage is the import path of the provider package whose template a package's own GetTemplate returns
// or adds to (it uses x.GetTemplate() or x.Template), or "".
func extendedPackage(srcs [][]byte) string {
	for _, src := range srcs {
		f, err := goparser.ParseFile(gotoken.NewFileSet(), "provider.go", src, 0)
		if err != nil {
			continue
		}
		imps, found := goImports(f), ""
		for _, d := range f.Decls {
			fn, ok := d.(*goast.FuncDecl)
			if !ok || fn.Name.Name != "GetTemplate" || fn.Body == nil {
				continue
			}
			goast.Inspect(fn.Body, func(n goast.Node) bool {
				if s, ok := n.(*goast.SelectorExpr); ok && (s.Sel.Name == "GetTemplate" || s.Sel.Name == "Template") {
					if x, ok := s.X.(*goast.Ident); ok {
						found = imps[x.Name]
					}
				}
				return true
			})
		}
		if found != "" {
			return found
		}
	}
	return ""
}

// goImports maps each import's name in a Go file to its path.
func goImports(f *goast.File) map[string]string {
	out := map[string]string{}
	for _, s := range f.Imports {
		p, _ := strconv.Unquote(s.Path.Value)
		name := p[strings.LastIndex(p, "/")+1:]
		if s.Name != nil {
			name = s.Name.Name
		}
		out[name] = p
	}
	return out
}

// goConsts maps a Go file's string constants to their values.
func goConsts(f *goast.File) map[string]string {
	out := map[string]string{}
	for _, d := range f.Decls {
		gd, ok := d.(*goast.GenDecl)
		if !ok || gd.Tok != gotoken.CONST {
			continue
		}
		for _, s := range gd.Specs {
			vs, ok := s.(*goast.ValueSpec)
			if !ok {
				continue
			}
			for i, n := range vs.Names {
				if i < len(vs.Values) {
					if lit, ok := vs.Values[i].(*goast.BasicLit); ok && lit.Kind == gotoken.STRING {
						out[n.Name], _ = strconv.Unquote(lit.Value)
					}
				}
			}
		}
	}
	return out
}

// goString is a string literal, or a constant's value.
func goString(e goast.Expr, consts map[string]string) string {
	switch e := e.(type) {
	case *goast.BasicLit:
		v, _ := strconv.Unquote(e.Value)
		return v
	case *goast.Ident:
		return consts[e.Name]
	}
	return ""
}
