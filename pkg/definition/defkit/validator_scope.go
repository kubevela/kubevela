/*
Copyright 2025 The KubeVela Authors.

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

package defkit

import (
	"fmt"
	"strings"

	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/parser"

	defast "github.com/oam-dev/kubevela/pkg/definition/ast"
)

// Validators name the fields they check (LocalField("name")), and CUE resolves
// those names lexically: a field that a referenced helper (#Ref) or a raw
// schema declares is not in scope of the struct literal unified onto it. So
// when validators are unified onto such a schema, its field labels are
// declared again in that literal as `label?: _`, which adds no constraint and
// keeps a required or optional field as the schema declares it.

// helperFieldLabels returns the labels of the struct a helper describes: the
// fields of an object helper, or of each element of a list helper.
func helperFieldLabels(h HelperDefinition) ([]string, bool) {
	if !h.HasParam() {
		return schemaFieldLabels(h.GetSchema())
	}
	switch p := h.GetParam().(type) {
	case *MapParam:
		if p.GetSchema() != "" {
			return schemaFieldLabels(p.GetSchema())
		}
		if len(p.GetFields()) == 0 && len(p.GetConditionalFields()) == 0 {
			return nil, false
		}
		return paramLabels(p.GetFields(), p.GetConditionalFields()), true
	case *ArrayParam:
		if len(p.GetFields()) == 0 {
			return nil, false
		}
		return paramLabels(p.GetFields(), nil), true
	case *StructParam:
		var labels []string
		for _, f := range p.GetFields() {
			labels = append(labels, f.Name())
		}
		return labels, len(labels) > 0
	}
	return nil, false
}

func paramLabels(fields []Param, branches []*ConditionalBranch) []string {
	var labels []string
	seen := map[string]bool{}
	add := func(name string) {
		if name != "" && !seen[name] {
			seen[name] = true
			labels = append(labels, name)
		}
	}
	for _, f := range fields {
		add(f.Name())
	}
	for _, b := range branches {
		for _, f := range b.GetParams() {
			add(f.Name())
		}
	}
	return labels
}

// schemaFieldLabels returns the labels of a raw CUE struct schema, or of the
// element struct of a list schema such as [...{...}].
func schemaFieldLabels(schema string) ([]string, bool) {
	expr, err := parser.ParseExpr("schema", schema)
	if err != nil {
		return nil, false
	}
	for {
		switch e := expr.(type) {
		case *ast.ParenExpr:
			expr = e.X
			continue
		case *ast.CallExpr:
			// close({...})
			if id, ok := e.Fun.(*ast.Ident); ok && id.Name == "close" && len(e.Args) == 1 {
				expr = e.Args[0]
				continue
			}
		case *ast.ListLit:
			if len(e.Elts) == 1 {
				if ell, ok := e.Elts[0].(*ast.Ellipsis); ok && ell.Type != nil {
					expr = ell.Type
					continue
				}
			}
		case *ast.StructLit:
			var labels []string
			for _, elt := range e.Elts {
				if f, ok := elt.(*ast.Field); ok {
					if l := defast.GetFieldLabel(f.Label); l != "" {
						labels = append(labels, l)
					}
				}
			}
			return labels, true
		}
		return nil, false
	}
}

// recordHelperLabels records the field labels of every helper, for validators.
func (g *CUEGenerator) recordHelperLabels(helpers []HelperDefinition) {
	g.helperLabels = nil
	for _, h := range helpers {
		if labels, ok := helperFieldLabels(h); ok {
			if g.helperLabels == nil {
				g.helperLabels = map[string][]string{}
			}
			g.helperLabels[h.GetName()] = labels
		}
	}
}

// refLabels returns the field labels of the helper ref, or panics: without
// them the validators cannot name the fields they check.
func (g *CUEGenerator) refLabels(param, ref string) []string {
	labels, ok := g.helperLabels[ref]
	if !ok {
		panic(fmt.Sprintf("defkit: parameter %q has Validators or ConditionalFields on #%s, whose fields are not known; declare #%s with Helper and an Object or Array of fields", param, ref, ref))
	}
	return labels
}

// rawSchemaLabels returns the field labels of a raw schema, or panics.
func rawSchemaLabels(param, schema string) []string {
	labels, ok := schemaFieldLabels(schema)
	if !ok {
		panic(fmt.Sprintf("defkit: parameter %q has Validators or ConditionalFields on a raw schema that is not a struct literal, so they cannot name its fields", param))
	}
	return labels
}

// writeScopeLabels declares labels as `label?: _` inside the struct being
// written at depth+1.
func (g *CUEGenerator) writeScopeLabels(sb *strings.Builder, labels []string, depth int) {
	indent := strings.Repeat(g.indent, depth+1)
	for _, l := range labels {
		sb.WriteString(fmt.Sprintf("%s%s?: _\n", indent, cueLabel(l)))
	}
}
