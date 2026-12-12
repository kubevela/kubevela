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

package schema

import (
	"fmt"
	"strings"
)

// checkHints drops the hints that name something a field's form lacks: a
// showWhen outside the grammar or reading no field in scope, any showWhen on a
// required field (the form must not hide what the template needs), and an
// optionLabel or per-choice requiresAddon for a choice the field does not offer,
// unless its choices come from optionsFrom.
// It runs before rendering, so the UI schema and x-vela-ui agree.
func (f *Field) checkHints() {
	f.checkChildren(nil)
}

// checkChildren checks the fields f's form shows, with scopes the forms
// enclosing it, innermost last.
func (f *Field) checkChildren(scopes [][]*Field) {
	switch f.Kind {
	case KindObject, KindOneOf:
		shown := f.formFields()
		if len(shown) == 0 && f.Values == nil {
			return
		}
		scopes = append(scopes, shown)
		for _, c := range f.ownFields() {
			c.UI.check(c, shown, scopes)
			c.checkChildren(scopes)
		}
	case KindArray:
		if f.Items != nil {
			f.Items.checkChildren(scopes)
		}
	default:
		// Other kinds hold no fields.
	}
	if f.Values != nil {
		// Additional values have no siblings of their own, but their fields
		// can refer to one another and to fields in enclosing forms.
		f.Values.UI.check(f.Values, nil, nil)
		f.Values.checkChildren(scopes)
	}
}

// ownFields are the fields f holds itself, every branch's for a choice, as
// opposed to formFields, which may be copies made for the form.
func (f *Field) ownFields() []*Field {
	if f.Kind != KindOneOf {
		return f.Fields
	}
	var out []*Field
	for _, v := range f.Variants {
		if v.Kind == KindObject {
			out = append(out, v.Fields...)
		}
	}
	return out
}

// check prunes h, the hints of f, a field shown among shown.
func (h *UIHints) check(f *Field, shown []*Field, scopes [][]*Field) {
	required := !f.Optional
	if !containsField(shown, f) {
		// The form shows a copy of the field, such as the union of a choice's.
		for _, s := range shown {
			if s.Name == f.Name {
				required = !s.Optional
				break
			}
		}
	}
	var keep []string
	for _, expr := range h.ShowWhen {
		if c, ok := parseShowWhen(expr); ok && !required && resolves(c.JSONKey, scopes) {
			keep = append(keep, expr)
		}
	}
	h.ShowWhen = keep
	if h.OptionsFrom != "" {
		// Its choices are read when the form opens.
		return
	}
	choices := choicesOf(f)
	h.OptionLabels = onlyChoices(h.OptionLabels, choices)
	h.OptionsRequireAddon = onlyChoices(h.OptionsRequireAddon, choices)
}

func containsField(fields []*Field, f *Field) bool {
	for _, x := range fields {
		if x == f {
			return true
		}
	}
	return false
}

// resolves says whether a showWhen path names a field: a sibling, a child of
// one, or with each leading ../ a field of the form one further out.
func resolves(path string, scopes [][]*Field) bool {
	up := 0
	for strings.HasPrefix(path, "../") {
		path, up = path[3:], up+1
	}
	if up >= len(scopes) {
		return false
	}
	scope := scopes[len(scopes)-1-up]
	for _, name := range strings.Split(path, ".") {
		var next *Field
		for _, s := range scope {
			if s.Name == name {
				next = s
				break
			}
		}
		if next == nil {
			return false
		}
		scope = next.formFields()
	}
	return true
}

// choicesOf are the values a field offers, as the hints name them: its enum's,
// its suggestions, or true and false for a bool.
func choicesOf(f *Field) map[string]bool {
	out := map[string]bool{}
	for _, e := range f.Enum {
		out[fmt.Sprint(e)] = true
	}
	for _, s := range f.UI.Suggest {
		out[s] = true
	}
	if f.Kind == KindBool {
		out["true"], out["false"] = true, true
	}
	return out
}

// onlyChoices keeps the entries of m keyed by one of choices.
func onlyChoices(m map[string]string, choices map[string]bool) map[string]string {
	var out map[string]string
	for k, v := range m {
		if !choices[k] {
			continue
		}
		if out == nil {
			out = map[string]string{}
		}
		out[k] = v
	}
	return out
}
