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

package crate

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"cuelang.org/go/cue"
	cueerrors "cuelang.org/go/cue/errors"

	"github.com/oam-dev/kubevela/pkg/crate/naming"
	"github.com/oam-dev/kubevela/pkg/cue/condition"
	"github.com/oam-dev/kubevela/pkg/oam"
)

// ConditionImports are the packages a crate's enabled may import. vela/kube
// is the read-only set the condition compiler serves.
var ConditionImports = []string{"vela/kube"}

// Version is a version as a condition reads it.
type Version struct {
	Major      int    `json:"major"`
	Minor      int    `json:"minor"`
	GitVersion string `json:"gitVersion"`
}

// Cluster is what a condition reads as context.cluster.
type Cluster struct {
	KubernetesVersion Version `json:"kubernetesVersion"`
	VelaVersion       string  `json:"velaVersion"`
}

// Install is what the installer brings to Decide: values for the crate's
// parameters, its line selection and where it installs.
type Install struct {
	// Parameters are values for _crate.cue's parameter schema.
	Parameters map[string]any
	// Lines narrows which lines install: a line set false here does not, a
	// line set true installs only if the crate also enables it, and a line not
	// named takes the value of "*", or is left to the crate without one.
	Lines map[string]bool
	// Definitions narrows a line's members, keyed <line>/<name>, or */<name>
	// for that member in every line: a member set false here does not
	// install; one set true, or not named, does.
	Definitions map[string]bool
	// Deprecated are lines kept for the Applications that use them although
	// the selection leaves them out, each with the addon:<addon>@<version> that
	// first left it out: they install as the crate decides, their
	// definitions marked deprecated, less those the crate's other enabled
	// lines replace.
	Deprecated map[string]string
	// DeprecatedDefinitions are members kept for the Applications that use
	// them although Definitions leaves them out, keyed <line>/<name>, each
	// with the addon:<addon>@<version> that first left it out: they install, marked
	// deprecated.
	DeprecatedDefinitions map[string]string
	// Namespace is where the definitions install.
	Namespace string
	Cluster   Cluster
}

// conditionScope is what a crate's enabled may read: its own parameters and
// context, and the read-only packages. It never reads its installer.
func conditionScope(params *cue.Value) condition.Scope {
	return condition.Scope{
		Roots:      []string{condition.RootParameter, condition.RootContext},
		Imports:    ConditionImports,
		Parameters: params,
	}
}

// Decide returns a copy of c with each line's Enabled set: the crate's own
// enabled, AND the line's, AND the installer's selection. The installer can
// switch a line off but never on. compiler serves conditions that import
// packages. c itself is left as parsed, since a fetched crate is shared.
func Decide(ctx context.Context, parsed *Crate, in Install, compiler condition.Compiler) (*Crate, error) {
	c := *parsed
	c.Lines = make(map[string]Line, len(parsed.Lines))
	for k, v := range parsed.Lines {
		c.Lines[k] = v
	}
	if err := decide(ctx, &c, in, compiler); err != nil {
		return nil, err
	}
	return &c, nil
}

func decide(ctx context.Context, c *Crate, in Install, compiler condition.Compiler) error {
	for _, v := range append(sortedKeys(in.Lines), sortedKeys(in.Deprecated)...) {
		if _, ok := c.Lines[v]; !ok && v != AllLines {
			return fmt.Errorf("crate %s has no line %s; it has %v", c.Name, v, sortedLineNames(c))
		}
	}
	params, err := effectiveParameters(c, in.Parameters)
	if err != nil {
		return err
	}
	base := map[string]any{
		"crate":     map[string]any{"name": c.Name, "version": c.Version},
		"namespace": in.Namespace,
		"cluster":   in.Cluster,
	}
	inputs := condition.Inputs{Parameter: params, Context: base}

	crateOn := !c.Disabled
	if crateOn && c.Condition != nil {
		if crateOn, _, err = c.Condition.Eval(ctx, inputs, compiler); err != nil {
			return err
		}
	}
	for _, v := range sortedLineNames(c) {
		line := c.Lines[v]
		on := line.Enabled && crateOn
		if on && line.Condition != nil {
			lineCtx := map[string]any{"apiVersion": v}
			for k, val := range base {
				lineCtx[k] = val
			}
			lineInputs := inputs
			lineInputs.Context = lineCtx
			var present bool
			if on, present, err = line.Condition.Eval(ctx, lineInputs, compiler); err != nil {
				return err
			}
			on = on || !present
		}
		if sel, named := lineSelection(in.Lines, v); named && !sel && in.Deprecated[v] == "" {
			on = false
		}
		line.Enabled = on
		c.Lines[v] = line
	}
	if err := narrowMembers(c, in.Definitions, in.DeprecatedDefinitions); err != nil {
		return err
	}
	withoutReplaced(c, in.Deprecated)
	markDeprecated(c, in.Deprecated)
	markDeprecatedMembers(c, in.DeprecatedDefinitions)
	c.decided = true
	return nil
}

// AllLines is the key of an installer's line selection that names every
// line the selection does not name itself.
const AllLines = naming.AllLines

// lineSelection is what sel says of line v: its own entry, else "*".
func lineSelection(sel map[string]bool, v string) (on, named bool) {
	if on, named = sel[v]; named {
		return on, true
	}
	on, named = sel[AllLines]
	return on, named
}

// CheckParameters refuses values the crate's parameter schema does not
// accept, naming the field.
func (c *Crate) CheckParameters(values map[string]any) error {
	_, err := effectiveParameters(c, values)
	return err
}

// effectiveParameters is values over the crate's parameter defaults. A
// value for a field the schema does not declare is refused at any depth:
// the schema is closed as a definition and unified with values, so a
// pattern field or an open struct (...) takes the names it allows. Other
// errors are reported against the schema as written, so their paths start
// at the parameter.
func effectiveParameters(c *Crate, values map[string]any) (map[string]any, error) {
	if c.Parameters == nil {
		if len(values) > 0 {
			return nil, fmt.Errorf("crate %s parameters: the crate declares none", c.Name)
		}
		return map[string]any{}, nil
	}
	if values == nil {
		values = map[string]any{}
	}
	schemaPath := cue.MakePath(cue.Def(closedSchema))
	ctx := c.Parameters.Context()
	closed := ctx.CompileString("{}").FillPath(schemaPath, *c.Parameters).LookupPath(schemaPath)
	encoded := condition.EncodeParameters(ctx, values)
	v := closed.Unify(encoded)
	if err := v.Validate(cue.Concrete(true)); err != nil {
		if unknown := undeclaredField(closed, err); unknown != nil {
			return nil, fmt.Errorf("crate %s parameters: %w", c.Name, unknown)
		}
	}
	v = c.Parameters.Unify(encoded)
	if err := v.Validate(cue.Concrete(true)); err != nil {
		return nil, fmt.Errorf("crate %s parameters: %w", c.Name, err)
	}
	out := map[string]any{}
	if err := v.Decode(&out); err != nil {
		return nil, fmt.Errorf("crate %s parameters: %w", c.Name, err)
	}
	return out, nil
}

// closedSchema is the definition the parameter schema is closed under.
const closedSchema = "#parameter"

// undeclaredField reports the first field, by path, that err refuses as
// not allowed by the closed schema, naming the fields its parent declares.
// It is nil when err refuses no such field.
func undeclaredField(closed cue.Value, err error) error {
	var paths [][]string
	for _, e := range cueerrors.Errors(err) {
		if msg, _ := e.Msg(); msg != "field not allowed" {
			continue
		}
		p := e.Path()
		if len(p) > 0 && p[0] == closedSchema {
			p = p[1:]
		}
		if len(p) > 0 {
			paths = append(paths, p)
		}
	}
	if len(paths) == 0 {
		return nil
	}
	sort.Slice(paths, func(i, j int) bool { return strings.Join(paths[i], ".") < strings.Join(paths[j], ".") })
	p := paths[0]
	parent := p[:len(p)-1]
	prefix := ""
	if len(parent) > 0 {
		prefix = strings.Join(parent, ".") + "."
	}
	at := closed
	for _, name := range parent {
		if i, err := strconv.Atoi(name); err == nil && at.IncompleteKind() == cue.ListKind {
			next := at.LookupPath(cue.MakePath(cue.Index(i)))
			if !next.Exists() {
				next = at.LookupPath(cue.MakePath(cue.AnyIndex))
			}
			at = next
			continue
		}
		next := at.LookupPath(cue.MakePath(cue.Str(name)))
		if !next.Exists() {
			next = at.LookupPath(cue.MakePath(cue.Str(name).Optional()))
		}
		at = next
	}
	var declared []string
	if it, err := at.Fields(cue.Optional(true)); err == nil {
		for it.Next() {
			declared = append(declared, prefix+it.Selector().Unquoted())
		}
	}
	sort.Strings(declared)
	list := "none"
	if len(declared) > 0 {
		list = strings.Join(declared, ", ")
	}
	return fmt.Errorf("%s: the crate declares no such parameter; it declares %s", strings.Join(p, "."), list)
}

func sortedLineNames(c *Crate) []string {
	names := make([]string, 0, len(c.Lines))
	for v := range c.Lines {
		names = append(names, v)
	}
	sort.Strings(names)
	return names
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// narrowMembers drops each member the installer sets false, keyed
// <line>/<name>, except one kept deprecated; the line's definitions are
// copied, not edited in place.
func narrowMembers(c *Crate, sel map[string]bool, kept map[string]string) error {
	for _, key := range sortedKeys(kept) {
		if err := checkMember(c, key); err != nil {
			return err
		}
	}
	drop := map[string]map[string]bool{}
	for key, on := range sel {
		v, name, ok := strings.Cut(key, "/")
		if !ok || v == "" || name == "" {
			return fmt.Errorf("crate %s: %q: a member is selected as <line>/<name>", c.Name, key)
		}
		if v == "*" {
			matched := false
			for _, lv := range sortedLineNames(c) {
				for _, d := range c.Lines[lv].Definitions {
					if memberName(d) == name {
						matched = true
						if !on {
							if drop[lv] == nil {
								drop[lv] = map[string]bool{}
							}
							drop[lv][name] = true
						}
					}
				}
			}
			if !matched {
				return fmt.Errorf("crate %s: no line has member %s", c.Name, name)
			}
			continue
		}
		line, ok := c.Lines[v]
		if !ok {
			return fmt.Errorf("crate %s has no line %s; it has %v", c.Name, v, sortedLineNames(c))
		}
		var names []string
		found := false
		for _, d := range line.Definitions {
			n := memberName(d)
			names = append(names, n)
			found = found || n == name
		}
		if !found {
			sort.Strings(names)
			return fmt.Errorf("crate %s line %s has no member %s; it has %s", c.Name, v, name, strings.Join(names, ", "))
		}
		if !on {
			if drop[v] == nil {
				drop[v] = map[string]bool{}
			}
			drop[v][name] = true
		}
	}
	for v, names := range drop {
		line := c.Lines[v]
		out := make([]map[string]interface{}, 0, len(line.Definitions))
		for _, d := range line.Definitions {
			if !names[memberName(d)] || kept[v+"/"+memberName(d)] != "" {
				out = append(out, d)
			}
		}
		line.Definitions = out
		c.Lines[v] = line
	}
	return nil
}

// checkMember reports a <line>/<name> key that names no member of c.
func checkMember(c *Crate, key string) error {
	v, name, ok := strings.Cut(key, "/")
	if !ok || v == "" || name == "" {
		return fmt.Errorf("crate %s: %q: a member is selected as <line>/<name>", c.Name, key)
	}
	line, ok := c.Lines[v]
	if !ok {
		return fmt.Errorf("crate %s has no line %s; it has %v", c.Name, v, sortedLineNames(c))
	}
	var names []string
	for _, d := range line.Definitions {
		n := memberName(d)
		if n == name {
			return nil
		}
		names = append(names, n)
	}
	sort.Strings(names)
	return fmt.Errorf("crate %s line %s has no member %s; it has %s", c.Name, v, name, strings.Join(names, ", "))
}

// withoutReplaced leaves out of each line kept deprecated the definitions
// that a definition of the same kind in another enabled line replaces: the
// Applications using them resolve to the replacing one.
func withoutReplaced(c *Crate, deprecated map[string]string) {
	if len(deprecated) == 0 {
		return
	}
	enabled := &Crate{Lines: map[string]Line{}}
	for v, line := range c.Lines {
		if deprecated[v] == "" {
			enabled.Lines[v] = line
		}
	}
	replaced := replacedBy(enabled)
	for v := range deprecated {
		if line, ok := c.Lines[v]; ok && line.Enabled {
			line.Definitions = replaced.without(c.Name, v, line.Definitions)
			c.Lines[v] = line
		}
	}
}

// markDeprecated marks each definition of a deprecated line as an addon
// upgrade marks a definition it keeps; the definitions are copied.
func markDeprecated(c *Crate, deprecated map[string]string) {
	for v, by := range deprecated {
		line := c.Lines[v]
		defs := make([]map[string]interface{}, 0, len(line.Definitions))
		for _, d := range line.Definitions {
			defs = append(defs, markedDeprecated(d, by))
		}
		line.Definitions = defs
		c.Lines[v] = line
	}
}

// markDeprecatedMembers marks each member kept deprecated, keyed
// <line>/<name>; the line's definitions are copied.
func markDeprecatedMembers(c *Crate, kept map[string]string) {
	for key, by := range kept {
		v, name, _ := strings.Cut(key, "/")
		line := c.Lines[v]
		defs := make([]map[string]interface{}, 0, len(line.Definitions))
		for _, d := range line.Definitions {
			if memberName(d) == name {
				d = markedDeprecated(d, by)
			}
			defs = append(defs, d)
		}
		line.Definitions = defs
		c.Lines[v] = line
	}
}

// markedDeprecated is a copy of d labelled deprecated and annotated with the
// addon:<addon>@<version> that left it out.
func markedDeprecated(d map[string]interface{}, by string) map[string]interface{} {
	d = deepCopyJSON(d)
	meta, _ := d["metadata"].(map[string]interface{})
	if meta == nil {
		meta = map[string]interface{}{}
		d["metadata"] = meta
	}
	labels, _ := meta["labels"].(map[string]interface{})
	if labels == nil {
		labels = map[string]interface{}{}
		meta["labels"] = labels
	}
	annotations, _ := meta["annotations"].(map[string]interface{})
	if annotations == nil {
		annotations = map[string]interface{}{}
		meta["annotations"] = annotations
	}
	labels[oam.LabelDefinitionDeprecated] = "true"
	annotations[oam.AnnotationDefinitionDeprecatedBy] = by
	return d
}

// deepCopyJSON copies a decoded object's nested maps and slices.
func deepCopyJSON(in map[string]interface{}) map[string]interface{} {
	out := make(map[string]interface{}, len(in))
	for k, v := range in {
		out[k] = deepCopyJSONValue(v)
	}
	return out
}

func deepCopyJSONValue(v interface{}) interface{} {
	switch t := v.(type) {
	case map[string]interface{}:
		return deepCopyJSON(t)
	case []interface{}:
		out := make([]interface{}, len(t))
		for i, e := range t {
			out[i] = deepCopyJSONValue(e)
		}
		return out
	default:
		return v
	}
}

func memberName(d map[string]interface{}) string {
	if meta, ok := d["metadata"].(map[string]interface{}); ok {
		if n, ok := meta["name"].(string); ok {
			return n
		}
	}
	return ""
}
