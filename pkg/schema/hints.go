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
	"encoding/json"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"cuelang.org/go/cue"

	"github.com/oam-dev/kubevela/pkg/appfile"
	cueutils "github.com/oam-dev/kubevela/pkg/cue"
	uischema "github.com/oam-dev/kubevela/pkg/utils/schema"
)

// UIHintPrefix starts a doc comment line that tells VelaUX how to render a
// parameter, one hint per line: `// +ui:format=table`, `// +ui:advanced`.
const UIHintPrefix = "+ui:"

// ExtensionUI is the OpenAPI extension carrying a property's UI hints.
const ExtensionUI = "x-vela-ui"

// UIHints are the `+ui:` markers of a parameter.
type UIHints struct {
	// Type names the VelaUX widget, overriding the one the shape implies.
	Type string `json:"type,omitempty"`
	// Format is how a list of structs is laid out: `table` for one row each.
	Format string `json:"format,omitempty"`
	// RowKey names the field that identifies a row of a list: unique, and
	// the row's title.
	RowKey string `json:"rowKey,omitempty"`
	// ItemLabel names the field that titles each item of a list.
	ItemLabel   string `json:"itemLabel,omitempty"`
	Label       string `json:"label,omitempty"`
	Placeholder string `json:"placeholder,omitempty"`
	// Error is the message shown when a value fails the parameter's
	// constraints, in place of one naming the raw constraint.
	Error string `json:"error,omitempty"`
	// Section names the collapsible section of the form the parameter is
	// shown in; the value keeps its place in the parameter.
	Section string `json:"section,omitempty"`
	// OptionsFrom names where the parameter's choices are read when the form
	// opens: configs:<template>, clusters or envs.
	OptionsFrom string `json:"optionsFrom,omitempty"`
	// RequiresAddon names the addon the parameter only works with: VelaUX
	// shows it disabled, with a link to the addon, until that is enabled.
	RequiresAddon string `json:"requiresAddon,omitempty"`
	// OptionsRequireAddon names, per choice of the parameter, the addon that
	// choice only works with: VelaUX offers it disabled until that is enabled.
	// A choice the parameter does not offer is dropped, unless its choices
	// come from OptionsFrom.
	OptionsRequireAddon map[string]string `json:"optionsRequireAddon,omitempty"`
	// OptionLabels names, per choice of the parameter, the label VelaUX shows
	// for it in place of the value. A choice the parameter does not offer is
	// dropped, unless its choices come from OptionsFrom.
	OptionLabels map[string]string `json:"optionLabels,omitempty"`
	// OneOf draws a choice between structs as a choice of sub-form: one
	// option per branch, named by the field only that branch has, and behind
	// "more" where that field is marked advanced.
	OneOf bool `json:"oneOf,omitempty"`
	// Docs is a page about the parameter, linked from the form as "Learn
	// more". Only an http or https URL naming a host is kept.
	Docs string `json:"docs,omitempty"`
	// Generate names what VelaUX's Generate button makes for the parameter, in
	// the browser: password, hex32 or bcrypt. Any other value is dropped.
	Generate string `json:"generate,omitempty"`
	// ShowWhen are the conditions, one per line and all holding, under which
	// VelaUX shows the parameter; see parseShowWhen for the grammar. A line
	// outside the grammar or naming no field in scope is dropped, and a
	// required parameter keeps none: the form never hides what the template
	// needs.
	ShowWhen []string `json:"showWhen,omitempty"`
	// Expression is `never` for a parameter that must be written as a
	// literal, even in an Application that reads $( ) expressions.
	Expression string   `json:"expression,omitempty"`
	Suggest    []string `json:"suggest,omitempty"`
	ColSpan    int      `json:"colSpan,omitempty"`
	// Order places the parameter among its siblings, ahead of declaration
	// order.
	Order *int `json:"order,omitempty"`
	// Advanced puts the parameter behind VelaUX's Advanced toggle.
	Advanced bool `json:"advanced,omitempty"`
	Hidden   bool `json:"hidden,omitempty"`
}

// generators are the values VelaUX's Generate button can make.
var generators = map[string]bool{"password": true, "hex32": true, "bcrypt": true}

// isDocsLink says whether value is an http or https URL naming a host.
func isDocsLink(value string) bool {
	u, err := url.Parse(value)
	return err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Host != ""
}

func (h UIHints) empty() bool {
	return h.Type == "" && h.Format == "" && h.RowKey == "" && h.ItemLabel == "" && h.Label == "" &&
		h.Placeholder == "" && h.Error == "" && h.Section == "" && h.OptionsFrom == "" && h.RequiresAddon == "" &&
		len(h.OptionsRequireAddon) == 0 && len(h.OptionLabels) == 0 && len(h.ShowWhen) == 0 && h.Generate == "" && h.Docs == "" && !h.OneOf && h.Expression == "" &&
		len(h.Suggest) == 0 && h.ColSpan == 0 && h.Order == nil && !h.Advanced && !h.Hidden
}

// doc is what a parameter's doc comment says.
type doc struct {
	description string
	immutable   bool
	ui          UIHints
}

func docOf(v cue.Value) doc {
	var parts []string
	for _, cg := range v.Doc() {
		parts = append(parts, cg.Text())
	}
	return parseDoc(strings.Join(parts, "\n"))
}

// parseDoc reads a doc comment: the description after +usage=, cut at
// +short, with the +immutable and +ui: lines lifted out. +ignore hides a
// parameter from the CLI only, so here its line is dropped and the field kept.
func parseDoc(text string) doc {
	var d doc
	var kept []string
	for _, line := range strings.Split(text, "\n") {
		t := strings.TrimSpace(line)
		switch {
		case t == appfile.ImmutableTag:
			d.immutable = true
		case t == cueutils.IgnorePrefix:
		case strings.HasPrefix(t, UIHintPrefix):
			d.ui.set(strings.TrimPrefix(t, UIHintPrefix))
		default:
			kept = append(kept, line)
		}
	}
	desc := strings.TrimSpace(strings.Join(kept, "\n"))
	if strings.Contains(desc, appfile.UsageTag) {
		desc = strings.Split(desc, appfile.UsageTag)[1]
	}
	if strings.Contains(desc, appfile.ShortTag) {
		desc = strings.Split(desc, appfile.ShortTag)[0]
	}
	d.description = strings.TrimSpace(desc)
	return d
}

// set applies one `key=value` or bare `key` hint. An unknown key is ignored,
// so a template written for a newer VelaUX still renders on an older one.
func (h *UIHints) set(hint string) {
	key, value, _ := strings.Cut(hint, "=")
	key, value = strings.TrimSpace(key), strings.TrimSpace(value)
	switch key {
	case "type":
		h.Type = value
	case "format":
		h.Format = value
	case "rowKey":
		h.RowKey = value
	case "itemLabel":
		h.ItemLabel = value
	case "label":
		h.Label = value
	case "placeholder":
		h.Placeholder = value
	case "error":
		h.Error = value
	case "section":
		h.Section = value
	case "optionsFrom":
		h.OptionsFrom = value
	case "requiresAddon":
		// <addon> holds back the field; <choice>:<addon> holds back one choice.
		// An addon name has no colon, so the last one splits them.
		i := strings.LastIndex(value, ":")
		if i < 0 {
			h.RequiresAddon = value
			break
		}
		if h.OptionsRequireAddon == nil {
			h.OptionsRequireAddon = map[string]string{}
		}
		h.OptionsRequireAddon[strings.TrimSpace(value[:i])] = strings.TrimSpace(value[i+1:])
	case "optionLabel":
		// <choice>:<label>, one line per choice. A choice rarely has a colon and
		// a label may, so the first one splits them.
		i := strings.Index(value, ":")
		if i < 0 {
			break
		}
		if h.OptionLabels == nil {
			h.OptionLabels = map[string]string{}
		}
		h.OptionLabels[strings.TrimSpace(value[:i])] = strings.TrimSpace(value[i+1:])
	case "oneOf":
		h.OneOf = value == "" || value == "true"
	case "docs":
		if isDocsLink(value) {
			h.Docs = value
		}
	case "generate":
		if generators[value] {
			h.Generate = value
		}
	case "showWhen":
		h.ShowWhen = append(h.ShowWhen, value)
	case "expression":
		h.Expression = value
	case "suggest":
		for _, s := range strings.Split(value, ",") {
			if s = strings.TrimSpace(s); s != "" {
				h.Suggest = append(h.Suggest, s)
			}
		}
	case "colSpan":
		if n, err := strconv.Atoi(value); err == nil {
			h.ColSpan = n
		}
	case "order":
		if n, err := strconv.Atoi(value); err == nil {
			h.Order = &n
		}
	case "advanced":
		h.Advanced = value == "" || value == "true"
	case "hidden":
		h.Hidden = value == "" || value == "true"
	}
}

// showWhenPath is a field a showWhen condition reads: a sibling, a child
// (`tls.enabled`) or a field of an enclosing form (`../mode`).
var showWhenPath = regexp.MustCompile(`^(\.\./)*[A-Za-z_$][A-Za-z0-9_$-]*(\.[A-Za-z_$][A-Za-z0-9_$-]*)*$`)

// showWhenIn is `<path> in [<value>, ...]`.
var showWhenIn = regexp.MustCompile(`^(\S+)\s+in\s+(\[.*\])$`)

// parseShowWhen reads one showWhen expression as the condition VelaUX
// evaluates: `<path>` (the field is true), `!<path>` (it is not),
// `<path> == <value>`, `<path> != <value>` or `<path> in [<value>, ...]`,
// each value a JSON literal such as "vela", 2 or true. Anything else reports
// false, and the field is shown.
func parseShowWhen(expr string) (uischema.Condition, bool) {
	expr = strings.TrimSpace(expr)
	if m := showWhenIn.FindStringSubmatch(expr); m != nil {
		var values []any
		if !showWhenPath.MatchString(m[1]) || json.Unmarshal([]byte(m[2]), &values) != nil {
			return uischema.Condition{}, false
		}
		return uischema.Condition{JSONKey: m[1], Op: "in", Value: values}, true
	}
	// The first operator splits the expression, since a path holds no `=`.
	eq, ne := strings.Index(expr, "=="), strings.Index(expr, "!=")
	i, op := eq, ""
	if ne >= 0 && (eq < 0 || ne < eq) {
		i, op = ne, "!="
	}
	if i >= 0 {
		path := strings.TrimSpace(expr[:i])
		var value any
		if !showWhenPath.MatchString(path) || json.Unmarshal([]byte(strings.TrimSpace(expr[i+2:])), &value) != nil {
			return uischema.Condition{}, false
		}
		return uischema.Condition{JSONKey: path, Op: op, Value: value}, true
	}
	if path := strings.TrimSpace(strings.TrimPrefix(expr, "!")); path != expr && showWhenPath.MatchString(path) {
		return uischema.Condition{JSONKey: path, Op: "!=", Value: true}, true
	}
	if showWhenPath.MatchString(expr) {
		return uischema.Condition{JSONKey: expr, Value: true}, true
	}
	return uischema.Condition{}, false
}

// apply sets the field's description, immutability and hints from a doc
// comment, keeping suggestions the shape already gave.
func (f *Field) apply(d doc) {
	f.Description, f.Immutable = d.description, d.immutable
	suggest := f.UI.Suggest
	f.UI = d.ui
	for _, s := range suggest {
		if !containsString(f.UI.Suggest, s) {
			f.UI.Suggest = append(f.UI.Suggest, s)
		}
	}
}

func containsString(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
