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

package sources

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync/atomic"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/cuecontext"
	cueformat "cuelang.org/go/cue/format"
	"github.com/kubevela/pkg/cel/template"
	"github.com/kubevela/workflow/pkg/cue/process"
	"k8s.io/utils/lru"

	"github.com/oam-dev/kubevela/pkg/definition/celexpr"
	"github.com/oam-dev/kubevela/pkg/definition/propexpr"
)

// typeOnlyKey marks a render as a validation rather than a real one.
type typeOnlyKey struct{}

// WithTypeOnly marks a context as validating, so an expression is typed from its
// source schema rather than resolved.
//
// It also starts a record of whether anything in the validation is typed
// (RenderMayBeOpen): each validation starts with none.
func WithTypeOnly(ctx context.Context) context.Context {
	return context.WithValue(context.WithValue(ctx, typeOnlyKey{}, true), openRenderKey{}, &openRender{})
}

type openRenderKey struct{}

// openRender records whether a validation rendered anything open. Shared by
// every context derived from the one WithTypeOnly returned, so the component's
// render and each trait's see what the others typed.
type openRender struct{ open atomic.Bool }

// MarkTyped records that a render under ctx carries a type in place of a value.
// It does nothing outside a validation.
func MarkTyped(ctx context.Context) {
	if ctx == nil {
		return
	}
	if r, ok := ctx.Value(openRenderKey{}).(*openRender); ok {
		r.open.Store(true)
	}
}

// WithOpenValues marks every render under ctx as open from the start, for a
// validation whose context, rather than its properties, carries types (the
// policy-context pass renders against a schema).
func WithOpenValues(ctx context.Context) context.Context {
	r := &openRender{}
	r.open.Store(true)
	return context.WithValue(ctx, openRenderKey{}, r)
}

// RenderMayBeOpen reports whether a resource rendered under ctx may hold a
// leaf that is not knowable yet, and so has to be pruned before it is handed
// on as JSON. Always for a placeholder dry-run; for a validation, only once a
// type was rendered in it (MarkTyped, WithOpenValues). A validation that typed
// nothing renders the concrete values a real render does, so it skips the
// prune, which walks and decodes every leaf: over a third of what validating a
// large Application held.
func RenderMayBeOpen(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	if ComponentPlaceholders(ctx) {
		return true
	}
	if !TypeOnly(ctx) {
		return false
	}
	r, ok := ctx.Value(openRenderKey{}).(*openRender)
	return !ok || r.open.Load()
}

// TypeOnly reports whether this render is a validation.
func TypeOnly(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	on, _ := ctx.Value(typeOnlyKey{}).(bool)
	return on
}

// CUEType is a CUE type expression standing in for a value that is not knowable
// until render: "int", "string", "[...string]".
//
// A type and not a placeholder value: `replicas: int` unifies with a `>0 & int`
// constraint, while a sentinel 0 is refused as out of bound.
type CUEType string

// TypedParams replaces every $( ) expression in a component's properties with
// the type its source schema declares, leaving every other value alone.
//
// A struct read keeps its shape: the required-field check flattens what was
// provided and looks for "meta.region".
func TypedParams(ctx process.Context, params map[string]any, surface string) (map[string]any, error) {
	if len(params) == 0 {
		return params, nil
	}
	// The schemas and the CUE context are built on first use: most components
	// carry no expression at all, and for those this is a walk and nothing more.
	t := &paramTyper{ctx: ctx, surface: surface, compiled: map[string]cue.Value{}}
	out, changed, err := t.walk(params)
	if err != nil {
		return nil, err
	}
	typed, ok := out.(map[string]any)
	if !changed || !ok {
		return params, nil
	}
	return typed, nil
}

type paramTyper struct {
	ctx      process.Context
	surface  string
	schemas  map[string]string
	compiled map[string]cue.Value
	cuectx   *cue.Context
	ready    bool
}

// prepare builds what typing needs, once, on the first expression seen.
func (t *paramTyper) prepare() {
	if t.ready {
		return
	}
	t.ready = true
	if t.cuectx == nil {
		t.cuectx = cuecontext.New()
	}
	if t.schemas == nil && t.ctx != nil {
		t.schemas = SchemasForContext(t.ctx)
	}
}

func (t *paramTyper) walk(node any) (any, bool, error) {
	// A branch with nothing to type is returned as it came in. Most components
	// carry no expression at all, so copying the tree would be the whole cost.
	switch v := node.(type) {
	case map[string]any:
		var out map[string]any
		for key, child := range v {
			typed, changed, err := t.walk(child)
			if err != nil {
				return nil, false, err
			}
			if !changed {
				continue
			}
			if out == nil {
				out = make(map[string]any, len(v))
				for k, c := range v {
					out[k] = c
				}
			}
			out[key] = typed
		}
		if out == nil {
			return v, false, nil
		}
		return out, true, nil
	case []any:
		var out []any
		for i, child := range v {
			typed, changed, err := t.walk(child)
			if err != nil {
				return nil, false, err
			}
			if !changed {
				continue
			}
			if out == nil {
				out = make([]any, len(v))
				copy(out, v)
			}
			out[i] = typed
		}
		if out == nil {
			return v, false, nil
		}
		return out, true, nil
	case string:
		typed, err := t.typeOfLeaf(v)
		if err != nil {
			return nil, false, err
		}
		return typed, typed != node, nil
	default:
		return node, false, nil
	}
}

// typeOfLeaf returns what a string leaf should contribute: itself when it holds
// no expression, otherwise the type the expression produces.
func (t *paramTyper) typeOfLeaf(raw string) (any, error) {
	if !template.MayContainExpr(raw) {
		return raw, nil
	}
	parsed, err := template.Parse(raw)
	if err != nil {
		//nolint:nilerr // a malformed expression is reported by the expression validator
		return raw, nil
	}
	if !parsed.HasExpr() {
		// Literal and not the raw string: the render collapses `$$(` to `$(`,
		// so checking the raw form would judge a value that never reaches CUE.
		return parsed.Literal(), nil
	}
	t.prepare()
	expr, whole := parsed.SoleExpr()
	if !whole {
		// Interpolated into text, so the result is a string whatever the parts
		// are. celexpr refuses a struct or list in that position separately.
		return CUEType("string"), nil
	}
	// A plain read of a declared field, the common case, is typed from the
	// schema subtree, which carries the field's shape and not just its kind.
	if shaped, ok := t.fromSchema(expr); ok {
		return shaped, nil
	}
	// Anything computed: a ternary, arithmetic, a function call. CEL knows the
	// result type without knowing the values.
	return t.fromCEL(expr)
}

// fromSchema types a plain `source.<binding>.<path>` read from the binding's
// declared schema, or the whole binding when the path stops at its name.
// Reports false for anything else, including a read of a binding with no schema
// to judge by.
func (t *paramTyper) fromSchema(expr string) (any, bool) {
	refs, err := celexpr.PropertyReferences(expr)
	if err != nil || len(refs) != 1 {
		return nil, false
	}
	ref := refs[0]
	if !propexpr.IsSource(ref) || len(ref.Path) == 0 || ref.String() != expr {
		// Not a bare read: the expression does something with the value.
		return nil, false
	}
	schema, ok := t.schemaFor(ref.Path[0])
	if !ok {
		return nil, false
	}
	field := schema
	for _, segment := range ref.Path[1:] {
		field = field.LookupPath(cue.MakePath(cue.Str(segment)))
		if !field.Exists() {
			// The read is refused by the schema check; nothing to type here.
			return nil, false
		}
	}
	return t.shapeOf(field), true
}

// shapeOf converts a schema field into what TypedParams emits: a nested map for
// a struct, so its fields survive flattening, and a type expression otherwise.
//
// Optional fields are left out. The required-field check treats every key it
// finds here as provided, and a field the schema marks optional is one the
// source may never supply.
func (t *paramTyper) shapeOf(field cue.Value) any {
	if field.IncompleteKind() == cue.StructKind {
		iter, err := field.Fields(cue.Optional(false), cue.Definitions(false))
		if err != nil {
			return CUEType("{...}")
		}
		out := map[string]any{}
		for iter.Next() {
			sel := iter.Selector()
			if !sel.IsString() {
				continue
			}
			out[sel.Unquoted()] = t.shapeOf(iter.Value())
		}
		if len(out) == 0 {
			// Nothing guaranteed: an open map declaring a value type and no
			// keys, or a struct whose fields are all optional.
			return CUEType("{...}")
		}
		return out
	}
	return CUEType(t.typeExprFor(field))
}

// typeExprFor renders what a schema field guarantees, constraints and all.
//
// Two constraints unify to bottom exactly when no value satisfies both, so
// carrying the source's guarantee lets admission refuse a consumer it can never
// satisfy. Only when the constraint stands alone: one expressed in terms of
// another field means nothing lifted out of its schema, and falls back to the
// kind.
func (t *paramTyper) typeExprFor(field cue.Value) string {
	kind := kindExpr(field.IncompleteKind(), field)
	syntax := field.Syntax(cue.Raw())
	if syntax == nil {
		return kind
	}
	rendered, err := cueformat.Node(syntax)
	if err != nil {
		return kind
	}
	expr := strings.TrimSpace(string(rendered))
	if expr == "" || strings.Contains(expr, "\n") {
		return kind
	}
	if !standaloneConstraint(t.cuectx, expr) {
		return kind
	}
	return expr
}

// standaloneConstraintCacheSize bounds the distinct constraint expressions kept.
// They come from SourceDefinition schemas, so the set is small and stable.
const standaloneConstraintCacheSize = 512

// standaloneConstraintCache answers whether a constraint means the same thing
// away from its schema. A pure function of the text, and the check costs a CUE
// compile, which admission would otherwise repeat for every component reading
// the same field.
var standaloneConstraintCache = lru.New(standaloneConstraintCacheSize)

// standaloneConstraint reports whether expr compiles on its own and still admits
// something. A constraint that narrowed to nothing would refuse every
// Application reading the field.
func standaloneConstraint(cuectx *cue.Context, expr string) bool {
	if hit, ok := standaloneConstraintCache.Get(expr); ok {
		if usable, ok := hit.(bool); ok {
			return usable
		}
	}
	usable := false
	if v := cuectx.CompileString("v: " + expr); v.Err() == nil {
		usable = v.LookupPath(cue.MakePath(cue.Str("v"))).Validate(cue.Concrete(false)) == nil
	}
	standaloneConstraintCache.Add(expr, usable)
	return usable
}

// fromCEL types a computed expression from its output type alone.
func (t *paramTyper) fromCEL(expr string) (any, error) {
	env, err := celexpr.EnvForContext(t.schemas, propexpr.ContextFor(t.surface))
	if err != nil {
		return nil, err
	}
	out, err := celexpr.OutputType(env, expr)
	if err != nil {
		// The expression validator reports this properly. Leaving it untyped
		// here keeps one failure to one message.
		//nolint:nilerr // reported elsewhere
		return CUEType("_"), nil
	}
	return CUEType(celTypeExpr(out.String())), nil
}

func (t *paramTyper) schemaFor(binding string) (cue.Value, bool) {
	if v, ok := t.compiled[binding]; ok {
		return v, v.Exists()
	}
	text, ok := t.schemas[binding]
	if !ok {
		t.compiled[binding] = cue.Value{}
		return cue.Value{}, false
	}
	v := t.cuectx.CompileString(text)
	if v.Err() != nil {
		v = cue.Value{}
	}
	t.compiled[binding] = v
	return v, v.Exists()
}

// kindExpr names a CUE kind as a type expression, for a field whose own
// constraint cannot be carried.
func kindExpr(k cue.Kind, field cue.Value) string {
	switch k {
	case cue.StringKind:
		return "string"
	case cue.IntKind:
		return "int"
	case cue.FloatKind:
		return "float"
	case cue.NumberKind:
		return "number"
	case cue.BoolKind:
		return "bool"
	case cue.ListKind:
		if elem := field.LookupPath(cue.MakePath(cue.AnyIndex)); elem.Exists() {
			return "[..." + kindExpr(elem.IncompleteKind(), elem) + "]"
		}
		return "[...]"
	case cue.NullKind:
		return "null"
	default:
		return "_"
	}
}

// celTypeExpr names a CEL type as a CUE type expression.
func celTypeExpr(t string) string {
	switch t {
	case "string":
		return "string"
	case "int", "uint":
		return "int"
	case "double":
		return "float"
	case "bool":
		return "bool"
	case "bytes":
		return "bytes"
	case "null_type":
		return "null"
	}
	if strings.HasPrefix(t, "list(") {
		return "[..." + celTypeExpr(strings.TrimSuffix(strings.TrimPrefix(t, "list("), ")")) + "]"
	}
	if strings.HasPrefix(t, "map(") {
		return "{...}"
	}
	// dyn, any, a message type: nothing precise to say, so constrain nothing.
	return "_"
}

// ParamsAsCUE renders typed properties as CUE. Values without a type in them
// render as the JSON they would have anyway; a type cannot survive JSON.
func ParamsAsCUE(params map[string]any) (string, error) {
	text, _, err := ParamsAsCUEReportingTypes(params)
	return text, err
}

// ParamsAsCUEReportingTypes is ParamsAsCUE, also reporting whether any type was
// written.
func ParamsAsCUEReportingTypes(params map[string]any) (string, bool, error) {
	typed := false
	text, err := renderCUE(params, &typed)
	return text, typed, err
}

// renderCUE writes a value as CUE. JSON is valid CUE, so only the type markers
// need special handling: they are written bare rather than quoted. It sets
// *typed when it writes one.
func renderCUE(node any, typed *bool) (string, error) {
	switch v := node.(type) {
	case CUEType:
		*typed = true
		return string(v), nil
	case map[string]any:
		keys := make([]string, 0, len(v))
		for key := range v {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		parts := make([]string, 0, len(keys))
		for _, key := range keys {
			rendered, err := renderCUE(v[key], typed)
			if err != nil {
				return "", err
			}
			label, err := json.Marshal(key)
			if err != nil {
				return "", err
			}
			parts = append(parts, fmt.Sprintf("%s: %s", label, rendered))
		}
		return "{" + strings.Join(parts, ", ") + "}", nil
	case []any:
		parts := make([]string, 0, len(v))
		for _, child := range v {
			rendered, err := renderCUE(child, typed)
			if err != nil {
				return "", err
			}
			parts = append(parts, rendered)
		}
		return "[" + strings.Join(parts, ", ") + "]", nil
	default:
		raw, err := json.Marshal(node)
		if err != nil {
			return "", err
		}
		return string(raw), nil
	}
}

// ConcreteForValidation makes a typed render marshalable: a component's output
// becomes the base its traits render against, and the engine passes that as
// JSON, which an unknowable leaf cannot survive.
//
// Those leaves are left out rather than zeroed. A trait patches the base by
// unification, and a zero value conflicts with every literal it might patch in,
// which would refuse an Application that renders fine. An absent field unifies
// with anything.
//
// The output and not the parameters. The parameter block is checked against the
// definition's constraints, where a missing field would fail the required-field
// check; the output is checked against nothing.
func ConcreteForValidation(v cue.Value) (cue.Value, bool) {
	return concreteFor(v, false)
}

// ConcreteForOpenRender is ConcreteForValidation for whichever open render ctx
// is. A placeholder dry-run first takes each leaf's default, which is where a
// component read's placeholder sits wherever its parameter takes text; a
// validation does not, since a default there says nothing about the value.
func ConcreteForOpenRender(ctx context.Context, v cue.Value) (cue.Value, bool) {
	return concreteFor(v, ComponentPlaceholders(ctx) && !TypeOnly(ctx))
}

func concreteFor(v cue.Value, takeDefaults bool) (cue.Value, bool) {
	pruned, changed := pruneIncomplete(v, takeDefaults)
	if !changed {
		return v, false
	}
	if pruned == any(dropped) {
		// Nothing at the top level is knowable: an empty list for a list and an
		// empty object otherwise, so that what the caller marshals is marshalable.
		if v.IncompleteKind() == cue.ListKind {
			pruned = []any{}
		} else {
			pruned = map[string]any{}
		}
	}
	out := v.Context().Encode(pruned)
	if out.Err() != nil {
		return v, false
	}
	return out, true
}

// dropped marks a leaf that carries no value worth passing on. A sentinel and
// not nil, because nil is what a CUE null decodes to.
type droppedLeaf struct{}

var dropped = droppedLeaf{}

func pruneIncomplete(v cue.Value, takeDefaults bool) (any, bool) {
	switch v.IncompleteKind() {
	case cue.StructKind:
		iter, err := v.Fields()
		if err != nil {
			return map[string]any{}, false
		}
		out := map[string]any{}
		changed := false
		for iter.Next() {
			sel := iter.Selector()
			if !sel.IsString() {
				continue
			}
			child, childChanged := pruneIncomplete(iter.Value(), takeDefaults)
			if child == any(dropped) {
				changed = true
				continue
			}
			out[sel.Unquoted()] = child
			changed = changed || childChanged
		}
		return out, changed
	case cue.ListKind:
		iter, err := v.List()
		if err != nil {
			return []any{}, false
		}
		out := []any{}
		changed := false
		for iter.Next() {
			child, childChanged := pruneIncomplete(iter.Value(), takeDefaults)
			if child == any(dropped) {
				// A list unifies by position and cannot lose an element without
				// moving the rest, so one unknowable element takes the whole
				// list. A stand-in would conflict with whatever a trait patches
				// at that index, which is what leaving it out avoids.
				return dropped, true
			}
			out = append(out, child)
			changed = changed || childChanged
		}
		return out, changed
	default:
		// A scalar, handled below.
	}
	if v.IsConcrete() {
		var decoded any
		if err := v.Decode(&decoded); err == nil {
			return decoded, false
		}
	}
	if takeDefaults {
		if d, ok := v.Default(); ok && d.IsConcrete() {
			var decoded any
			if err := d.Decode(&decoded); err == nil {
				return decoded, true
			}
		}
	}
	return dropped, true
}

// OpenParams reports whether a render's parameters may carry types instead of
// values: a validation, or a dry-run standing in for component reads. Such a
// render writes parameters as CUE and prunes what stays open from its output.
func OpenParams(ctx context.Context) bool {
	return TypeOnly(ctx) || ComponentPlaceholders(ctx)
}
