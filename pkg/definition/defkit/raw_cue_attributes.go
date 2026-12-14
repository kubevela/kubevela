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
	"encoding/json"
	"fmt"
	"reflect"
	"strings"

	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/cuecontext"
	"cuelang.org/go/cue/format"
	"cuelang.org/go/cue/parser"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	defast "github.com/oam-dev/kubevela/pkg/definition/ast"
)

// rawCUEAttribute is a setting declared through the builder that a generated
// definition writes under `attributes`, where `vela def apply` copies it into
// the spec.
type rawCUEAttribute struct {
	key string
	// value is what the spec field holds, encoded to JSON for comparison.
	value any
	// alsoTopLevel marks keys the loaders also accept beside `attributes`
	// (extends and abstract).
	alsoTopLevel bool
}

// rawCUEAttributes lists the builder settings shared by every definition kind.
func (b *baseDefinition) rawCUEAttributes() []rawCUEAttribute {
	var attrs []rawCUEAttribute
	if b.GetVersion() != "" {
		attrs = append(attrs, rawCUEAttribute{key: "version", value: b.GetVersion()})
	}
	if r := b.GetRestrictions(); r != nil {
		attrs = append(attrs, rawCUEAttribute{key: "restrictions", value: r})
	}
	return attrs
}

// inheritanceAttributes lists extends and abstract.
func (i *inheritance) inheritanceAttributes() []rawCUEAttribute {
	var attrs []rawCUEAttribute
	if i.extends != "" {
		attrs = append(attrs, rawCUEAttribute{key: "extends", value: i.extends, alsoTopLevel: true})
	}
	if i.abstract {
		attrs = append(attrs, rawCUEAttribute{key: "abstract", value: true, alsoTopLevel: true})
	}
	return attrs
}

// rawCUEWithSettings returns the raw CUE, renamed to the builder's name, with
// the builder settings merged into its `attributes`. Raw CUE replaces the
// generated header, so without this a RestrictNamespaces, Quota, Abstract,
// Version or similar call on a raw-CUE definition never reached the installed
// definition, and the definition was usable everywhere.
//
// A setting the raw CUE already declares with the same value is left as it
// is. A different value is an error: neither side may silently win.
func (b *baseDefinition) rawCUEWithSettings(attrs []rawCUEAttribute) (string, error) {
	raw := b.GetRawCUEWithName()
	if len(attrs) == 0 {
		return raw, nil
	}
	merged, err := mergeRawCUEAttributes(raw, b.GetName(), attrs)
	if err != nil {
		return "", fmt.Errorf("definition %q: %w", b.GetName(), err)
	}
	return merged, nil
}

// mustRawCUEWithSettings is rawCUEWithSettings for ToCue, which has no error
// return. Register reports the same error before anything is generated.
func (b *baseDefinition) mustRawCUEWithSettings(attrs []rawCUEAttribute) string {
	s, err := b.rawCUEWithSettings(attrs)
	if err != nil {
		panic("defkit: " + err.Error())
	}
	return s
}

// rawCUEHeader returns the top-level field that holds the definition header.
// The field labelled with the definition name wins. Otherwise it is the first
// regular field other than template, as the definition loader reads it: CUE
// definitions (#Helper) and hidden fields (_helper) are never the header.
func rawCUEHeader(decls []ast.Decl, name string) *ast.Field {
	var first *ast.Field
	for _, decl := range decls {
		field, ok := decl.(*ast.Field)
		if !ok {
			continue
		}
		label := defast.GetFieldLabel(field.Label)
		if label == "" || label == "template" {
			continue
		}
		if id, isIdent := field.Label.(*ast.Ident); isIdent && (strings.HasPrefix(id.Name, "#") || strings.HasPrefix(id.Name, "_")) {
			continue
		}
		if name != "" && label == name {
			return field
		}
		if first == nil {
			first = field
		}
	}
	return first
}

func mergeRawCUEAttributes(raw, name string, attrs []rawCUEAttribute) (string, error) {
	f, err := parser.ParseFile("-", raw, parser.ParseComments)
	if err != nil {
		return "", fmt.Errorf("raw CUE does not parse, so its builder settings (%s) cannot be added: %w", attrKeys(attrs), err)
	}
	headerField := rawCUEHeader(f.Decls, name)
	if headerField == nil {
		return "", fmt.Errorf("raw CUE has no definition header, so its builder settings (%s) cannot be added", attrKeys(attrs))
	}
	header, ok := headerField.Value.(*ast.StructLit)
	if !ok {
		return "", fmt.Errorf("the header of the raw CUE is not a struct, so its builder settings (%s) cannot be added", attrKeys(attrs))
	}

	var attrStructs []*ast.StructLit
	for _, elt := range header.Elts {
		field, ok := elt.(*ast.Field)
		if !ok || defast.GetFieldLabel(field.Label) != "attributes" {
			continue
		}
		s, ok := field.Value.(*ast.StructLit)
		if !ok {
			return "", fmt.Errorf("attributes in the raw CUE is not a struct literal, so its builder settings (%s) cannot be added", attrKeys(attrs))
		}
		attrStructs = append(attrStructs, s)
	}

	var add []ast.Decl
	for _, a := range attrs {
		declared := fieldsNamed(a.key, attrStructs...)
		if a.alsoTopLevel {
			declared = append(declared, fieldsNamed(a.key, header)...)
		}
		if len(declared) == 0 {
			decl, err := attributeDecl(a)
			if err != nil {
				return "", err
			}
			add = append(add, decl)
			continue
		}
		for _, d := range declared {
			if err := sameValue(a, d); err != nil {
				return "", err
			}
		}
	}
	if len(add) == 0 {
		return raw, nil
	}
	if len(attrStructs) > 0 {
		attrStructs[0].Elts = append(attrStructs[0].Elts, add...)
	} else {
		header.Elts = append(header.Elts, &ast.Field{
			Label: ast.NewIdent("attributes"),
			Value: &ast.StructLit{Elts: add},
		})
	}
	out, err := format.Node(f, format.Simplify())
	if err != nil {
		return "", fmt.Errorf("formatting raw CUE with builder settings: %w", err)
	}
	return string(out), nil
}

func attrKeys(attrs []rawCUEAttribute) string {
	keys := make([]string, 0, len(attrs))
	for _, a := range attrs {
		keys = append(keys, a.key)
	}
	return strings.Join(keys, ", ")
}

func fieldsNamed(key string, structs ...*ast.StructLit) []*ast.Field {
	var out []*ast.Field
	for _, s := range structs {
		for _, elt := range s.Elts {
			if field, ok := elt.(*ast.Field); ok && defast.GetFieldLabel(field.Label) == key {
				out = append(out, field)
			}
		}
	}
	return out
}

// attributeDecl writes one setting as a CUE field.
func attributeDecl(a rawCUEAttribute) (ast.Decl, error) {
	v := a.value
	if r, ok := a.value.(*common.DefinitionRestrictions); ok {
		v = *r
	}
	val := cuecontext.New().Encode(v)
	if val.Err() != nil {
		return nil, fmt.Errorf("encoding %s: %w", a.key, val.Err())
	}
	expr, ok := val.Syntax().(ast.Expr)
	if !ok {
		return nil, fmt.Errorf("encoding %s: not an expression", a.key)
	}
	return &ast.Field{Label: ast.NewIdent(a.key), Value: expr}, nil
}

// sameValue reports an error unless the raw CUE field holds the builder value.
func sameValue(a rawCUEAttribute, field *ast.Field) error {
	src, err := format.Node(field.Value)
	if err != nil {
		return fmt.Errorf("reading %s from the raw CUE: %w", a.key, err)
	}
	val := cuecontext.New().CompileBytes(src)
	if val.Err() != nil {
		return fmt.Errorf("the raw CUE sets %s to an expression that cannot be compared with the builder's value; set it in one place only: %w", a.key, val.Err())
	}
	rawJSON, err := val.MarshalJSON()
	if err != nil {
		return fmt.Errorf("the raw CUE sets %s to a value that is not concrete; set it in one place only: %w", a.key, err)
	}
	builderJSON, err := json.Marshal(a.value)
	if err != nil {
		return fmt.Errorf("encoding %s: %w", a.key, err)
	}
	var got, want any
	if err := json.Unmarshal(rawJSON, &got); err != nil {
		return err
	}
	if err := json.Unmarshal(builderJSON, &want); err != nil {
		return err
	}
	if !reflect.DeepEqual(got, want) {
		return fmt.Errorf("the raw CUE sets %s to %s but the builder declares %s; set it in one place only", a.key, rawJSON, builderJSON)
	}
	return nil
}
