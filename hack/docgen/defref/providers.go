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
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"sort"
	"strconv"
	"strings"

	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/format"
	"cuelang.org/go/cue/parser"
	"cuelang.org/go/cue/token"
)

// Function is a provider function a workflow step can call: what it takes and what it gives back.
type Function struct {
	Context string `json:"context"`
	Package string `json:"package"`
	Name    string `json:"name"`
	Do      string `json:"do,omitempty"`
	Extends string `json:"extends,omitempty"`
	// Description is the comment above the function in its provider file.
	Description string  `json:"description,omitempty"`
	Params      []Field `json:"params,omitempty"`
	Returns     []Field `json:"returns,omitempty"`
	// ReturnsOptional is a $returns declared $returns?.
	ReturnsOptional bool   `json:"returnsOptional,omitempty"`
	Hash            string `json:"hash"`
	// Flat is the layout before 1.10: parameters and results are the function's own fields, not $params and $returns.
	Flat bool `json:"-"`
}

// Field is one field of a function's parameters or results. A struct with fields of its own has Type "struct".
type Field struct {
	Name     string `json:"name"`
	Type     string `json:"type"`
	Default  string `json:"default,omitempty"`
	Optional bool   `json:"optional,omitempty"`
	Usage    string `json:"usage,omitempty"`
	// Immutable is a field marked // +immutable: set when the component is first deployed.
	Immutable bool    `json:"immutable,omitempty"`
	Fields    []Field `json:"fields,omitempty"`
	// Alternatives are the shapes a field written as a disjunction of structs may take.
	Alternatives [][]Field `json:"alternatives,omitempty"`
}

// providers is what a kubevela tag ships of the providers: each function, keyed by fnKey.
type providers struct {
	Functions map[string]Function
	// Types are the other exported definitions packages declare (velaconfig's #ObjectRef), keyed by fnKey.
	Types map[string]bool
	// Contexts maps a provider directory, from its repository's root, to the contexts that import its package.
	Contexts map[string][]string
	// Flat is the layout before 1.10, the one the site's CUE actions page is written for.
	Flat bool
	// Undeclared lists, per package ("<context> vela/<name>"), the definitions its files refer to that none of
	// them declares: the package doesn't compile.
	Undeclared map[string][]string
}

// fnKey identifies a function: its context, its package and its name, e.g. "step vela/kube.#Apply". The context
// matters because one import path can name a different package in a step and in a template.
func fnKey(context, pkg, name string) string { return context + " " + pkg + "." + name }

// contextOf is the context a definition's template imports packages in: a workflow step's, or a component, trait or
// policy template's.
func contextOf(definition string) string {
	switch {
	case strings.HasPrefix(definition, "workflowstep/"):
		return stepContext
	case strings.HasPrefix(definition, "source/"):
		return sourceContext
	}
	return templateContext
}

// providerFunctions reads the providers a kubevela tag ships, from the packages it registers, wherever they live:
// kubevela, the workflow version its go.mod pins, or the kubevela/pkg version it pins.
//
// Before 1.10 each provider file is a package in scope inside vela/op by its file name, with its fields flat, and
// vela/op and vela/ql add functions of their own; there is only the step context. From 1.10 workflow steps import
// what pkg/workflow/providers/compiler.go registers, and templates what pkg/cue/cuex/compiler.go builds
// WorkloadCompiler with; functions take $params and give $returns. vela/op's own functions are the ones its legacy
// files declare and no package does.
func providerFunctions(kv, wf, pk repo, tag string) (*providers, error) {
	wfRef, err := workflowRef(kv, wf, tag)
	if err != nil {
		return nil, err
	}
	out := map[string]Function{}
	types := map[string]bool{}
	dirs := map[string][]string{}
	undeclared := map[string][]string{}
	add := func(fns []Function, context, where string) {
		for _, f := range fns {
			f.Context = context
			key := fnKey(context, f.Package, f.Name)
			if old, ok := out[key]; ok && old.Hash != f.Hash {
				fmt.Fprintf(os.Stderr, "defref: warning: %s at %s differs from an earlier copy; keeping the first\n", key, where)
				continue
			}
			out[key] = f
		}
	}
	if flatProviders(kv, wf, tag, wfRef) {
		pkgs := []source{{wf, wfRef, "pkg/stdlib/actions/v1/pkgs"}}
		wrappers := []struct {
			source
			wrapper string
		}{{source{wf, wfRef, "pkg/stdlib/actions/v1/op.cue"}, opPackage}}
		if project == kubevelaProject {
			pkgs = append(pkgs, source{kv, tag, "pkg/stdlib/pkgs"})
			wrappers = append(wrappers, struct {
				source
				wrapper string
			}{source{kv, tag, "pkg/stdlib/op.cue"}, opPackage}, struct {
				source
				wrapper string
			}{source{kv, tag, "pkg/stdlib/ql.cue"}, qlPackage})
		}
		for _, s := range pkgs {
			files, err := s.r.files(s.ref, s.dir)
			if err != nil {
				return nil, err
			}
			for _, f := range cueFiles(files) {
				src, err := s.r.show(s.ref, f)
				if err != nil {
					return nil, err
				}
				fns, err := providerFile("vela/"+strings.TrimSuffix(path.Base(f), ".cue"), src, true)
				if err != nil {
					return nil, fmt.Errorf("%s at %s: %w", f, s.ref, err)
				}
				add(fns, stepContext, s.ref)
			}
		}
		for _, s := range wrappers {
			src, err := s.r.show(s.ref, s.dir)
			if err != nil {
				return nil, err
			}
			fns, err := opOwnFunctions(s.wrapper, src)
			if err != nil {
				return nil, fmt.Errorf("%s at %s: %w", s.dir, s.ref, err)
			}
			add(fns, stepContext, s.ref)
		}
		return &providers{Functions: out, Types: types, Contexts: dirs, Flat: true, Undeclared: undeclared}, nil
	}

	pkRef, err := pkgRef(kv, pk, tag)
	if err != nil {
		return nil, err
	}
	resolve := func(importPath string) (source, bool) {
		for _, m := range []struct {
			module string
			s      source
		}{
			{"github.com/oam-dev/kubevela/", source{kv, tag, ""}},
			{"github.com/kubevela/workflow/", source{wf, wfRef, ""}},
			{"github.com/kubevela/pkg/", source{pk, pkRef, ""}},
		} {
			if dir, ok := strings.CutPrefix(importPath, m.module); ok {
				m.s.dir = dir
				return m.s, true
			}
		}
		return source{}, false
	}
	regs := map[string][]registration{}
	compiler := "pkg/workflow/providers/compiler.go"
	if project == workflowProject {
		compiler = "pkg/providers/compiler.go"
	}
	src, err := kv.show(tag, compiler)
	if err != nil {
		return nil, err
	}
	if regs[stepContext], err = stepRegistrations(src); err != nil {
		return nil, err
	}
	if src, err := kv.show(tag, "pkg/cue/cuex/compiler.go"); err == nil {
		for context, compiler := range map[string]string{templateContext: "WorkloadCompiler", sourceContext: "SourceCompiler"} {
			if regs[context], err = compilerRegistrations(src, compiler); err != nil {
				return nil, err
			}
		}
	}
	for _, context := range contexts {
		for _, reg := range regs[context] {
			if reg.Name == "op" || reg.Name == "ql" {
				continue // vela/op and vela/ql: their own functions are read from the legacy files below.
			}
			s, cues, gos, err := packageSources(resolve, reg.ImportPath, tag)
			if err != nil {
				return nil, err
			}
			// A package that keeps another's name and template, replacing only its Go functions, is documented as
			// that one.
			if w := wrappedPackage(gos); w != "" && reg.Name == "" {
				if s, cues, gos, err = packageSources(resolve, w, tag); err != nil {
					return nil, err
				}
			}
			dirs[s.dir] = append(dirs[s.dir], context)
			name := reg.Name
			if name == "" {
				name = providerName(gos)
			}
			if name == "" {
				name = path.Base(s.dir)
			}
			type cueFile struct {
				s    source
				path string
			}
			var all []cueFile
			for _, f := range cues {
				all = append(all, cueFile{s, f})
			}
			if e := extendedPackage(gos); e != "" {
				base, more, _, err := packageSources(resolve, e, tag)
				if err != nil {
					return nil, err
				}
				for _, f := range more {
					all = append(all, cueFile{base, f})
				}
			}
			var srcs [][]byte
			for _, c := range all {
				s, f := c.s, c.path
				b, err := s.r.show(s.ref, f)
				if err != nil {
					return nil, err
				}
				srcs = append(srcs, b)
				fns, err := providerFile("vela/"+name, b, false)
				if err != nil {
					return nil, fmt.Errorf("%s at %s: %w", f, s.ref, err)
				}
				add(fns, context, s.ref)
				for _, t := range typeNames(b) {
					types[fnKey(context, "vela/"+name, t)] = true
				}
			}
			if refs := undeclaredRefs(srcs); len(refs) > 0 {
				undeclared[context+" vela/"+name] = refs
			}
		}
	}
	for _, s := range []source{{wf, wfRef, "pkg/providers"}, {kv, tag, "pkg/workflow/providers"}} {
		files, err := s.r.files(s.ref, s.dir)
		if err != nil {
			return nil, err
		}
		for _, f := range cueFiles(files) {
			if !strings.HasPrefix(f, s.dir+"/legacy/") {
				continue
			}
			own, err := legacyOwn(s.r, s.ref, files, f)
			if err != nil {
				return nil, err
			}
			fns := make([]Function, 0, len(own))
			for _, k := range sortedKeys(own) {
				fns = append(fns, own[k])
			}
			add(fns, stepContext, s.ref)
		}
	}
	return &providers{Functions: out, Types: types, Contexts: dirs, Undeclared: undeclared}, nil
}

// typeNames lists the exported definitions a provider file declares that aren't functions: types such as
// velaconfig's #ObjectRef.
func typeNames(src []byte) []string {
	f, err := parser.ParseFile("provider.cue", src)
	if err != nil {
		return nil
	}
	var out []string
	for _, decl := range f.Decls {
		field, ok := decl.(*ast.Field)
		if !ok {
			continue
		}
		name, _, _ := ast.LabelName(field.Label)
		if _, _, isFn := function("", name, field.Value); !isFn && len(name) > 1 && name[0] == '#' && name[1] >= 'A' && name[1] <= 'Z' {
			out = append(out, name)
		}
	}
	return out
}

// cueFiles keeps the CUE files that aren't tests.
func cueFiles(files []string) []string {
	var out []string
	for _, f := range files {
		if strings.HasSuffix(f, ".cue") && !strings.HasSuffix(f, "_test.cue") {
			out = append(out, f)
		}
	}
	return out
}

// legacyCounterpart is the package a legacy provider file copies, and its file: the non-legacy directory in the same
// repository that holds a file of the same name (legacy/workspace/workspace.cue is vela/builtin's). With none, the
// package is named for the legacy directory and file is "".
func legacyCounterpart(files []string, legacy string) (pkg, file string) {
	base := path.Base(legacy)
	for _, f := range files {
		if f != legacy && path.Base(f) == base && !strings.Contains(f, "/legacy/") {
			return "vela/" + path.Base(path.Dir(f)), f
		}
	}
	return "vela/" + path.Base(path.Dir(legacy)), ""
}

// legacyOwn is the functions a legacy provider file declares that its package doesn't: vela/op's own, such as
// #DeployCloudResource.
func legacyOwn(r repo, ref string, files []string, legacy string) (map[string]Function, error) {
	src, err := r.show(ref, legacy)
	if err != nil {
		return nil, err
	}
	// The legacy files keep the layout before $params: a function's parameters are its own fields.
	fns, err := providerFile(opPackage, src, true)
	if err != nil {
		return nil, fmt.Errorf("%s at %s: %w", legacy, ref, err)
	}
	declared := map[string]bool{}
	if pkg, file := legacyCounterpart(files, legacy); file != "" {
		csrc, err := r.show(ref, file)
		if err != nil {
			return nil, err
		}
		cfns, err := providerFile(pkg, csrc, false)
		if err != nil {
			return nil, fmt.Errorf("%s at %s: %w", file, ref, err)
		}
		for _, f := range cfns {
			declared[f.Name] = true
		}
	}
	out := map[string]Function{}
	for _, f := range fns {
		if !declared[f.Name] {
			out[f.Name] = f
		}
	}
	return out, nil
}

// providerFile reads the functions a provider file declares: each top-level #Fn with a #do, which is what makes the
// engine call a provider. flat is the layout before 1.10, where a function's parameters and results are its own
// fields.
func providerFile(pkg string, src []byte, flat bool) ([]Function, error) {
	f, err := parser.ParseFile(path.Base(pkg)+".cue", src, parser.ParseComments)
	if err != nil {
		return nil, err
	}
	var out []Function
	for _, decl := range f.Decls {
		field, ok := decl.(*ast.Field)
		if !ok {
			continue
		}
		name, _, _ := ast.LabelName(field.Label)
		fn, body, ok := function(pkg, name, field.Value)
		if !ok {
			continue
		}
		fn.Description = docComment(field)
		fn.Flat = flat
		switch {
		case flat:
			fn.Params = flatParams(fn, field.Value)
		case body == nil:
			fn.Params = fields(bodyOf(field.Value))
		default:
			fn.Params = fields(structField(body, "$params"))
			fn.Returns = fields(structField(body, "$returns"))
			fn.ReturnsOptional = optionalField(body, "$returns")
		}
		if fn.Hash, err = hashFunction(fn, field.Value); err != nil {
			return nil, err
		}
		out = append(out, fn)
	}
	return out, nil
}

// function reads a top-level declaration as a function: an exported definition (#Apply, not #loadSecretInfo) that is
// another function with fields set (#HTTPPost: #HTTPDo & {method: "POST"}), or a struct that calls a provider (#do),
// calls other functions, or is open for steps (#Steps). body is the struct it adds.
func function(pkg, name string, v ast.Expr) (Function, *ast.StructLit, bool) {
	if len(name) < 2 || name[0] != '#' || name[1] < 'A' || name[1] > 'Z' {
		return Function{}, nil, false
	}
	fn := Function{Package: pkg, Name: name}
	if b, ok := v.(*ast.BinaryExpr); ok && b.Op == token.AND {
		switch x := b.X.(type) {
		case *ast.Ident:
			fn.Extends = x.Name
		case *ast.SelectorExpr:
			// #HTTPPost: http.#Do & {...} in vela/op before 1.10.
			if pkg, ok := x.X.(*ast.Ident); ok {
				sel, _, _ := ast.LabelName(x.Sel)
				fn.Extends = pkg.Name + "." + sel
			}
		}
		v = b.Y
	}
	body, ok := v.(*ast.StructLit)
	if !ok {
		return Function{}, nil, false
	}
	fn.Do = stringField(body, "#do")
	switch {
	case fn.Extends != "":
		return fn, nil, true
	case fn.Do != "" || callsFunction(body) || openOnly(body):
		return fn, body, true
	}
	// A struct of plain fields is a type, such as vela/op's #Placement.
	return Function{}, nil, false
}

// callsFunction reports whether a struct calls another function anywhere inside it: x: #Fn & {...} or
// x: pkg.#Fn & {...}, as composites like #DeployCloudResource do.
func callsFunction(s *ast.StructLit) bool {
	found := false
	ast.Walk(s, func(n ast.Node) bool {
		b, ok := n.(*ast.BinaryExpr)
		if found || !ok || b.Op != token.AND {
			return !found
		}
		var name string
		switch x := b.X.(type) {
		case *ast.Ident:
			name = x.Name
		case *ast.SelectorExpr:
			name, _, _ = ast.LabelName(x.Sel)
		}
		found = len(name) > 1 && name[0] == '#' && name[1] >= 'A' && name[1] <= 'Z'
		return !found
	}, nil)
	return found
}

// openOnly reports a struct that is only ..., such as #Steps, which the engine runs as a group of steps.
func openOnly(s *ast.StructLit) bool {
	if len(s.Elts) != 1 {
		return false
	}
	_, ok := s.Elts[0].(*ast.Ellipsis)
	return ok
}

// opOwnFunctions reads a wrapper's source before 1.10 (vela/op, vela/ql) for the functions written in it, rather than aliased from a
// provider package: #Steps, #ConditionalWait, #ApplyApplication and the like.
func opOwnFunctions(wrapper string, src []byte) ([]Function, error) {
	f, err := parser.ParseFile("op.cue", src, parser.ParseComments)
	if err != nil {
		return nil, err
	}
	var out []Function
	for _, decl := range f.Decls {
		field, ok := decl.(*ast.Field)
		if !ok {
			continue
		}
		name, _, _ := ast.LabelName(field.Label)
		fn, _, ok := function(wrapper, name, field.Value)
		if !ok {
			continue
		}
		fn.Description = docComment(field)
		fn.Flat = true
		fn.Params = flatParams(fn, field.Value)
		if fn.Hash, err = hashFunction(fn, field.Value); err != nil {
			return nil, err
		}
		out = append(out, fn)
	}
	return out, nil
}

// fields lists a struct's regular fields, skipping definitions (#do, #provider) and hidden or $-prefixed ones.
func fields(s *ast.StructLit) []Field {
	if s == nil {
		return nil
	}
	var out []Field
	for _, el := range s.Elts {
		field, ok := el.(*ast.Field)
		if !ok {
			continue
		}
		name, _, err := ast.LabelName(field.Label)
		if err != nil || strings.HasPrefix(name, "#") || strings.HasPrefix(name, "_") || strings.HasPrefix(name, "$") {
			continue
		}
		f := Field{Name: name, Optional: field.Constraint == token.OPTION, Usage: usage(field)}
		v := field.Value
		if b, ok := v.(*ast.BinaryExpr); ok && b.Op == token.OR {
			if u, ok := b.X.(*ast.UnaryExpr); ok && u.Op == token.MUL {
				f.Default = oneLine(u.X)
				v = b.Y
			}
		}
		if st, ok := v.(*ast.StructLit); ok {
			if sub := fields(st); len(sub) > 0 {
				f.Type, f.Fields = "struct", sub
			}
		}
		if st, ok := listElem(v).(*ast.StructLit); ok && f.Type == "" {
			if sub := fields(st); len(sub) > 0 {
				f.Type, f.Fields = "list", sub
			}
		}
		if f.Type == "" {
			f.Type = oneLine(v)
		}
		out = append(out, f)
	}
	return out
}

// flatParams is a function's parameters in the layout before $params: its own fields, or for a composite (no #do, or
// 1.9's #do: "steps"), only its inputs.
func flatParams(fn Function, v ast.Expr) []Field {
	body := bodyOf(v)
	if (fn.Do == "" || fn.Do == "steps") && body != nil {
		return fields(inputs(body))
	}
	return fields(body)
}

// inputs keeps the fields of a composite function in the layout before $params that a caller sets: the steps it runs
// (prepare: #Prepare & {...}) and the copies it takes for them (env_: env) are left out.
func inputs(s *ast.StructLit) *ast.StructLit {
	out := &ast.StructLit{}
	for _, el := range s.Elts {
		field, ok := el.(*ast.Field)
		if !ok {
			continue
		}
		if name, _, _ := ast.LabelName(field.Label); strings.HasSuffix(name, "_") || !declaration(field.Value) {
			continue
		}
		out.Elts = append(out.Elts, field)
	}
	return out
}

// cueTypes are the identifiers a field's declaration may name (types, and close); any other is a reference to a value.
var cueTypes = map[string]bool{"string": true, "int": true, "uint": true, "bool": true, "number": true,
	"float": true, "bytes": true, "_": true, "null": true, "close": true, "int8": true, "int16": true, "int32": true,
	"int64": true, "uint8": true, "uint16": true, "uint32": true, "uint64": true, "float32": true, "float64": true}

// declaration is whether a value only declares what a field takes, with no reference to another field or function.
func declaration(v ast.Expr) bool {
	ok := true
	ast.Walk(v, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.Ident:
			if !cueTypes[n.Name] {
				ok = false
			}
		case *ast.SelectorExpr, *ast.Comprehension:
			ok = false
		case *ast.Field:
			// A nested field's label isn't a reference; only its value is checked.
			if !declaration(n.Value) {
				ok = false
			}
			return false
		}
		return ok
	}, nil)
	return ok
}

// bodyOf is the struct literal a declaration adds: its value, or the right of a conjunction.
func bodyOf(v ast.Expr) *ast.StructLit {
	if b, ok := v.(*ast.BinaryExpr); ok && b.Op == token.AND {
		v = b.Y
	}
	st, _ := v.(*ast.StructLit)
	return st
}

// structField is the struct a field of s holds, or nil.
func structField(s *ast.StructLit, name string) *ast.StructLit {
	for _, el := range s.Elts {
		if field, ok := el.(*ast.Field); ok {
			if n, _, _ := ast.LabelName(field.Label); n == name {
				st, _ := field.Value.(*ast.StructLit)
				return st
			}
		}
	}
	return nil
}

// optionalField is whether s declares a field name?.
func optionalField(s *ast.StructLit, name string) bool {
	for _, el := range s.Elts {
		if field, ok := el.(*ast.Field); ok {
			if n, _, _ := ast.LabelName(field.Label); n == name {
				return field.Constraint == token.OPTION
			}
		}
	}
	return false
}

// stringField is the string literal a field of s holds, or "".
func stringField(s *ast.StructLit, name string) string {
	for _, el := range s.Elts {
		if field, ok := el.(*ast.Field); ok {
			if n, _, _ := ast.LabelName(field.Label); n == name {
				if lit, ok := field.Value.(*ast.BasicLit); ok && lit.Kind == token.STRING {
					v, _ := strconv.Unquote(lit.Value)
					return v
				}
			}
		}
	}
	return ""
}

// docComment is the comment block directly above a declaration, without its // markers; +usage= lines and the
// file's leading "// kube.cue" style name are left out.
func docComment(n ast.Node) string {
	var lines []string
	for _, cg := range ast.Comments(n) {
		if !cg.Doc {
			continue
		}
		for _, c := range cg.List {
			t := strings.TrimSpace(strings.TrimPrefix(c.Text, "//"))
			if strings.HasPrefix(t, "+") || strings.HasSuffix(t, ".cue") {
				continue
			}
			lines = append(lines, t)
		}
	}
	return strings.TrimSpace(strings.Join(lines, " "))
}

// markers reads a field's // +ignore, // +ui:hidden and // +immutable comments: hidden fields are left off the
// reference, as VelaUX leaves them off its forms.
func markers(n ast.Node) (hidden, immutable bool) {
	for _, cg := range ast.Comments(n) {
		for _, c := range cg.List {
			line := strings.TrimSpace(strings.TrimPrefix(c.Text, "//"))
			switch {
			case strings.HasPrefix(line, "+ignore"), strings.HasPrefix(line, "+ui:hidden"):
				hidden = true
			case strings.HasPrefix(line, "+immutable"):
				immutable = true
			}
		}
	}
	return hidden, immutable
}

// usage is a field's // +usage= comment.
func usage(n ast.Node) string {
	for _, cg := range ast.Comments(n) {
		for _, c := range cg.List {
			if u, ok := strings.CutPrefix(strings.TrimSpace(strings.TrimPrefix(c.Text, "//")), "+usage="); ok {
				return strings.TrimSpace(u)
			}
		}
	}
	return ""
}

// oneLine is an expression's CUE source on one line.
func oneLine(n ast.Node) string {
	b, err := format.Node(n)
	if err != nil {
		return ""
	}
	return strings.Join(strings.Fields(string(b)), " ")
}

// hashFunction hashes what a function's page shows (its fields and their usage) and its source without comments, so
// spacing and plain comments don't count as a change.
func hashFunction(fn Function, n ast.Node) (string, error) {
	shown, err := json.Marshal([]any{fn.Do, fn.Description, fn.Params, fn.Returns})
	if err != nil {
		return "", err
	}
	b, err := format.Node(n, format.Simplify())
	if err != nil {
		return "", err
	}
	var kept []string
	for _, l := range strings.Split(string(b), "\n") {
		if t := strings.TrimSpace(l); t != "" && !strings.HasPrefix(t, "//") {
			kept = append(kept, strings.Join(strings.Fields(t), " "))
		}
	}
	sum := sha256.Sum256(append(shown, []byte(strings.Join(kept, "\n"))...))
	return hex.EncodeToString(sum[:8]), nil
}

// undeclaredRefs lists the definitions (#Name) a package's files refer to without a package qualifier that no file
// declares at its top level or around the reference.
func undeclaredRefs(srcs [][]byte) []string {
	declared := map[string]bool{}
	var files []*ast.File
	for _, src := range srcs {
		f, err := parser.ParseFile("provider.cue", src)
		if err != nil {
			continue
		}
		files = append(files, f)
		ast.Walk(f, func(n ast.Node) bool {
			if field, ok := n.(*ast.Field); ok {
				if name, _, err := ast.LabelName(field.Label); err == nil && strings.HasPrefix(name, "#") {
					declared[name] = true
				}
			}
			return true
		}, nil)
	}
	seen := map[string]bool{}
	var out []string
	for _, f := range files {
		ast.Walk(f, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.Field:
				// The label declares; only the value can refer.
				ast.Walk(n.Value, func(m ast.Node) bool {
					if id, ok := m.(*ast.Ident); ok && isRef(id) && !declared[id.Name] && !seen[id.Name] {
						seen[id.Name] = true
						out = append(out, id.Name)
					}
					_, isSel := m.(*ast.SelectorExpr)
					if isSel {
						// pkg.#X is another package's; only its package part is a reference here.
						return false
					}
					return true
				}, nil)
				return false
			}
			return true
		}, nil)
	}
	sort.Strings(out)
	return out
}

// isRef is an identifier naming a definition, such as #Component, as opposed to #do or #provider.
func isRef(id *ast.Ident) bool {
	return len(id.Name) > 1 && id.Name[0] == '#' && id.Name[1] >= 'A' && id.Name[1] <= 'Z'
}

// packageSources reads a provider package's directory at the ref its module is resolved to: its CUE files, and its
// Go sources.
func packageSources(resolve func(string) (source, bool), importPath, tag string) (source, []string, [][]byte, error) {
	s, ok := resolve(importPath)
	if !ok {
		return source{}, nil, nil, fmt.Errorf("%s registers %s, which isn't in kubevela, workflow or kubevela/pkg", tag, importPath)
	}
	files, err := s.r.files(s.ref, s.dir)
	if err != nil {
		return source{}, nil, nil, err
	}
	var cues []string
	var gos [][]byte
	for _, f := range files {
		if path.Dir(f) != s.dir || strings.HasSuffix(f, "_test.go") || strings.HasSuffix(f, "_test.cue") {
			continue
		}
		switch path.Ext(f) {
		case ".cue":
			cues = append(cues, f)
		case ".go":
			b, err := s.r.show(s.ref, f)
			if err != nil {
				return source{}, nil, nil, err
			}
			gos = append(gos, b)
		}
	}
	return s, cues, gos, nil
}

// source is a directory of one repository at a ref.
type source struct {
	r   repo
	ref string
	dir string
}
