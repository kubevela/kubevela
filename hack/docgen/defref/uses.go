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
	"path"
	"sort"
	"strconv"
	"strings"

	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/parser"
)

// Use is a provider function a definition calls. Via names the wrapper package it was called through, when the
// definition reached it by an alias in vela/op.
type Use struct {
	Package  string `json:"package"`
	Function string `json:"function"`
	Via      string `json:"via,omitempty"`
}

// opPackage is the wrapper over the providers that older definitions import.
const opPackage = "vela/op"

// qlPackage is vela/op's counterpart for queries before 1.10.
const qlPackage = "vela/ql"

// wrappers maps a wrapper package (vela/op, vela/ql) to each of its functions' provider function.
type wrappers map[string]map[string]Use

// imports maps each vela/* import's name in the file to its path.
func imports(f *ast.File) map[string]string {
	out := map[string]string{}
	for _, spec := range f.Imports {
		p, err := strconv.Unquote(spec.Path.Value)
		if err != nil || !strings.HasPrefix(p, "vela/") {
			continue
		}
		name := path.Base(p)
		if spec.Name != nil {
			name = spec.Name.Name
		}
		out[name] = p
	}
	return out
}

// calls lists each pkg.#Fn the file selects from a vela/* import, once each.
func calls(f *ast.File) map[Use]bool {
	pkgs := imports(f)
	out := map[Use]bool{}
	ast.Walk(f, func(n ast.Node) bool {
		sel, ok := n.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		x, ok := sel.X.(*ast.Ident)
		if !ok {
			return true
		}
		name, _, _ := ast.LabelName(sel.Sel)
		if p, ok := pkgs[x.Name]; ok && strings.HasPrefix(name, "#") {
			out[Use{Package: p, Function: name}] = true
		}
		return true
	}, nil)
	return out
}

// opAliases reads vela/op's source before 1.10: each of its definitions that is just another package's function
// (#Apply: kube.#Apply) maps to that function. Definitions written in vela/op itself are left out.
func opAliases(wrapper string, src []byte) (map[string]Use, error) {
	f, err := parser.ParseFile("op.cue", src, parser.ParseComments)
	if err != nil {
		return nil, err
	}
	pkgs := imports(f)
	out := map[string]Use{}
	for _, decl := range f.Decls {
		field, ok := decl.(*ast.Field)
		if !ok {
			continue
		}
		name, _, _ := ast.LabelName(field.Label)
		sel, ok := field.Value.(*ast.SelectorExpr)
		if !ok {
			continue
		}
		x, ok := sel.X.(*ast.Ident)
		if !ok {
			continue
		}
		target, _, _ := ast.LabelName(sel.Sel)
		p, ok := pkgs[x.Name]
		if !ok {
			// Before 1.10 vela/op imports nothing: KubeVela puts each provider package in scope by its name.
			p = "vela/" + x.Name
		}
		out[name] = Use{Package: p, Function: target, Via: wrapper}
	}
	return out, nil
}

// legacyFunctions reads one of the legacy provider files vela/op is assembled from (1.10 on): each function it
// declares is that provider package's function, reached through vela/op, and a bare alias (#Load: #LoadComponets)
// is the function it names. Types (#Placement) are left out.
func legacyFunctions(pkg string, src []byte) (map[string]Use, error) {
	f, err := parser.ParseFile(path.Base(pkg)+".cue", src, parser.ParseComments)
	if err != nil {
		return nil, err
	}
	out := map[string]Use{}
	aliases := map[string]string{}
	for _, decl := range f.Decls {
		field, ok := decl.(*ast.Field)
		if !ok {
			continue
		}
		name, _, _ := ast.LabelName(field.Label)
		if id, ok := field.Value.(*ast.Ident); ok && strings.HasPrefix(id.Name, "#") {
			aliases[name] = id.Name
			continue
		}
		if _, _, isFn := function(pkg, name, field.Value); isFn {
			out[name] = Use{Package: pkg, Function: name, Via: opPackage}
		}
	}
	for name, target := range aliases {
		if u, ok := out[target]; ok {
			out[name] = u
		}
	}
	return out, nil
}

// uses lists the provider functions a definition calls, sorted, following the wrappers' aliases to the provider
// behind them.
func uses(src []byte, w wrappers) ([]Use, error) {
	f, err := parser.ParseFile("definition.cue", src, parser.ParseComments)
	if err != nil {
		return nil, err
	}
	seen := map[Use]bool{}
	for u := range calls(f) {
		if a, ok := w[u.Package][u.Function]; ok {
			u = a
		}
		seen[u] = true
	}
	out := make([]Use, 0, len(seen))
	for u := range seen {
		out = append(out, u)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Package != out[j].Package {
			return out[i].Package < out[j].Package
		}
		return out[i].Function < out[j].Function
	})
	return out, nil
}
