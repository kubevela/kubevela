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

package appfile

import (
	"fmt"
	"sort"
	"strings"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/format"
	"cuelang.org/go/cue/parser"

	cueutils "github.com/oam-dev/kubevela/pkg/cue"
	velaprocess "github.com/oam-dev/kubevela/pkg/cue/process"
)

// undeclaredParams lists the paths of params that the schema schemaOf reads does
// not declare. When there are any, the schema is read again with the declared
// part of params unified in, so a field declared under a conditional those
// params decide is resolved. The undeclared paths are left out of that, so they
// stay undeclared.
func undeclaredParams(schemaOf func(extra string) (cue.Value, error), params map[string]any) ([]string, error) {
	schema, err := schemaOf("")
	if err != nil {
		return nil, err
	}
	undeclared, declared := splitDeclared(schema, params, "")
	if len(undeclared) == 0 {
		return nil, nil
	}
	// A failed read leaves the first result; its error is not logged, as it can quote the values.
	if snippet, err := cueParamBlock(declared); err == nil {
		if resolved, err := schemaOf(snippet); err == nil {
			undeclared, _ = splitDeclared(resolved, params, "")
		}
	}
	return undeclared, nil
}

// splitDeclared walks params against schema and returns the paths the schema
// does not declare, and params with those paths left out, at every depth.
func splitDeclared(schema cue.Value, params map[string]any, prefix string) ([]string, map[string]any) {
	declared := make(map[string]cue.Value)
	it, err := schema.Fields(cue.Optional(true), cue.Definitions(false), cue.Hidden(false))
	if err != nil {
		// Fields that cannot be enumerated cannot be judged.
		return nil, params
	}
	for it.Next() {
		declared[cueutils.GetSelectorLabel(it.Selector())] = it.Value()
	}
	// A pattern constraint ([string]: T) declares every other string key, with T as its schema.
	pattern := schemaAt(schema, cue.AnyString)

	var undeclared []string
	kept := make(map[string]any, len(params))
	for key, val := range params {
		path := key
		if prefix != "" {
			path = prefix + "." + key
		}
		fieldSchema, ok := declared[key]
		if !ok {
			if !pattern.Exists() {
				undeclared = append(undeclared, path)
				continue
			}
			fieldSchema = pattern
		}
		u, k := splitValue(fieldSchema, val, path)
		undeclared = append(undeclared, u...)
		kept[key] = k
	}
	return undeclared, kept
}

// splitValue is splitDeclared for a value of any kind: structs and lists are
// walked, anything else is kept as it is.
func splitValue(schema cue.Value, val any, path string) ([]string, any) {
	u, k, _ := fitValue(schema, val, path)
	return u, k
}

// fitValue is splitValue, also reporting whether every map and list in val met
// a schema of its kind. Against a disjunction with several struct or list
// branches, val is judged by the branch it fits, with the fewest undeclared.
func fitValue(schema cue.Value, val any, path string) ([]string, any, bool) {
	var kind cue.Kind
	switch val.(type) {
	case map[string]any:
		kind = cue.StructKind
	case []any:
		kind = cue.ListKind
	default:
		return nil, val, true
	}
	var best []string
	kept, found, fits := val, false, false
	for _, b := range branchesOfKind(schema, kind) {
		var u []string
		var k any
		ok := true
		if v, isMap := val.(map[string]any); isMap {
			u, k = splitDeclared(b, v, path)
		} else {
			u, k, ok = fitList(b, val.([]any), path)
		}
		if !found || (ok && !fits) || (ok == fits && len(u) < len(best)) {
			best, kept, found, fits = u, k, true, ok
		}
	}
	return best, kept, fits
}

func fitList(list cue.Value, v []any, path string) ([]string, any, bool) {
	var undeclared []string
	items := make([]any, len(v))
	fits := true
	for i, item := range v {
		items[i] = item
		if elem := listElemSchema(list, i); elem.Exists() {
			u, k, ok := fitValue(elem, item, fmt.Sprintf("%s[%d]", path, i))
			undeclared = append(undeclared, u...)
			items[i] = k
			fits = fits && ok
		}
	}
	return undeclared, items, fits
}

// branchesOfKind is the branches of kind k of schema: schema itself, or those
// of a disjunction such as {a?: int} | {b?: int} | string | null.
func branchesOfKind(schema cue.Value, k cue.Kind) []cue.Value {
	kind := schema.IncompleteKind()
	if kind&k == 0 {
		return nil
	}
	var out []cue.Value
	switch op, args := schema.Expr(); op {
	case cue.OrOp:
		for _, a := range args {
			out = append(out, branchesOfKind(a, k)...)
		}
		return out
	case cue.AndOp:
		// Values unified in leave (A | B) & (C | D) & E: judge each A & C & E, and so on.
		if combos, ok := distribute(args, k); ok {
			return combos
		}
	default:
	}
	if kind == k {
		out = append(out, schema)
	}
	return out
}

// maxBranches bounds the branches distribute builds, so admission stays cheap.
const maxBranches = 64

// distribute unifies one branch of kind k from each disjunction among conjuncts
// with the other conjuncts, in every combination. It is false when no conjunct
// is a disjunction or there are more than maxBranches combinations.
func distribute(conjuncts []cue.Value, k cue.Kind) ([]cue.Value, bool) {
	combos := []cue.Value{{}}
	split := false
	for _, c := range conjuncts {
		opts := []cue.Value{c}
		if op, _ := c.Expr(); op == cue.OrOp {
			opts, split = branchesOfKind(c, k), true
		}
		var next []cue.Value
		for _, x := range combos {
			for _, o := range opts {
				u := o
				if x.Exists() {
					u = x.Unify(o)
				}
				if u.Err() != nil {
					continue
				}
				if len(next) == maxBranches {
					return nil, false
				}
				next = append(next, u)
			}
		}
		combos = next
	}
	return combos, split
}

// schemaAt is the schema under sel, or a value that does not exist when there
// is none or it is in error, so a broken schema declares nothing.
func schemaAt(schema cue.Value, sel cue.Selector) cue.Value {
	v := schema.LookupPath(cue.MakePath(sel))
	if v.Err() != nil {
		return cue.Value{}
	}
	return v
}

// listElemSchema is the schema of a list's i-th element. Once values are
// unified in, the list is concrete and has no element pattern left.
func listElemSchema(list cue.Value, i int) cue.Value {
	if v := schemaAt(list, cue.Index(i)); v.Exists() {
		return v
	}
	return schemaAt(list, cue.AnyIndex)
}

// undeclaredUnderAnyBranch keeps, of the paths under those undeclared, the ones
// that no branch of templateStr's conditionals declares either. Admission cannot
// decide such a condition when a parameter it reads is supplied only at runtime,
// but a typo is declared under no branch.
func undeclaredUnderAnyBranch(undeclared []string, templateStr string, params map[string]any,
	schemaOf func(templateStr string) (cue.Value, error)) []string {
	all, ok := allBranchesTemplate(templateStr)
	if !ok {
		return undeclared
	}
	schema, err := schemaOf(all)
	if err != nil {
		return undeclared
	}
	// splitDeclared admits what it cannot enumerate, which here would drop every flagged path.
	if _, err := schema.Fields(cue.Optional(true)); err != nil {
		return undeclared
	}
	anyBranch, _ := splitDeclared(schema, params, "")
	var out []string
	for _, p := range anyBranch {
		for _, u := range undeclared {
			if p == u || strings.HasPrefix(p, u+".") || strings.HasPrefix(p, u+"[") {
				out = append(out, p)
				break
			}
		}
	}
	return out
}

// allBranchesTemplate rewrites templateStr so that every `if` in its parameter
// and its definitions is taken, and reports whether there was any.
func allBranchesTemplate(templateStr string) (string, bool) {
	f, err := parser.ParseFile("", templateStr)
	if err != nil {
		return "", false
	}
	changed := false
	for _, d := range f.Decls {
		field, ok := d.(*ast.Field)
		if !ok {
			continue
		}
		name, _, err := ast.LabelName(field.Label)
		if err != nil || (name != velaprocess.ParameterFieldName && !strings.HasPrefix(name, "#")) {
			continue
		}
		if takeBranches(field.Value) {
			changed = true
		}
	}
	if !changed {
		return "", false
	}
	b, err := format.Node(f)
	if err != nil {
		return "", false
	}
	return string(b), true
}

func takeBranches(expr ast.Expr) bool {
	changed := false
	switch x := expr.(type) {
	case *ast.StructLit:
		for i, e := range x.Elts {
			switch d := e.(type) {
			case *ast.Field:
				changed = takeBranches(d.Value) || changed
			case *ast.Comprehension:
				changed = takeBranches(d.Value) || changed
				if onlyIfClauses(d) {
					x.Elts[i] = &ast.EmbedDecl{Expr: d.Value}
					changed = true
				}
			case *ast.EmbedDecl:
				changed = takeBranches(d.Expr) || changed
			}
		}
	case *ast.ListLit:
		for _, e := range x.Elts {
			if el, ok := e.(*ast.Ellipsis); ok {
				if el.Type != nil {
					changed = takeBranches(el.Type) || changed
				}
				continue
			}
			changed = takeBranches(e) || changed
		}
	case *ast.BinaryExpr:
		changed = takeBranches(x.X) || changed
		changed = takeBranches(x.Y) || changed
	case *ast.UnaryExpr:
		changed = takeBranches(x.X) || changed
	case *ast.ParenExpr:
		changed = takeBranches(x.X) || changed
	}
	return changed
}

func onlyIfClauses(c *ast.Comprehension) bool {
	for _, cl := range c.Clauses {
		if _, ok := cl.(*ast.IfClause); !ok {
			return false
		}
	}
	return len(c.Clauses) > 0
}

func undeclaredError(undeclared []string) error {
	sort.Strings(undeclared)
	return fmt.Errorf("undeclared parameters: %s", strings.Join(undeclared, ","))
}
