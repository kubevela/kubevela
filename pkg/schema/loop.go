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
	"context"
	"encoding/json"
	"strings"

	"cuelang.org/go/cue"
	"github.com/getkin/kin-openapi/openapi3"
	celengine "github.com/kubevela/pkg/cel"
	"github.com/kubevela/pkg/cel/template"
	"k8s.io/klog/v2"

	"github.com/oam-dev/kubevela/pkg/definition/celexpr"
	"github.com/oam-dev/kubevela/pkg/definition/propexpr"
)

// LoopItemKind is the kind at a path within one item of a forEach loop, given its
// items: a literal list is typed as written, and one expression that is exactly
// a read is typed by what that read declares one element down. Anything else, a
// computed list or items from a workflow variable, declares nothing.
func LoopItemKind(items []byte, readKind func(template.Reference) (cue.Kind, bool)) func([]string) (cue.Kind, bool) {
	return ParseLoopItems(items).Kind(readKind)
}

// LoopItemMayBeAbsent reports whether a path within one item of a forEach loop
// may be missing, given its items: in a literal list, a field some object items
// leave out or an index past some items' lists; for one expression that is
// exactly a read, what mayBeAbsent says one element down. Like LoopItemKind, it
// is nil for any other items.
func LoopItemMayBeAbsent(items []byte, mayBeAbsent func(template.Reference) bool) func([]string) bool {
	return ParseLoopItems(items).MayBeAbsent(mayBeAbsent)
}

// LoopItems is a forEach's items read once, for every read of each.* in the
// loop: a literal list's schema, or the read the items consist of.
type LoopItems struct {
	literal *openapi3.Schema
	read    template.Reference
	ok      bool
	// nodes counts the literal's values, keys and elements whose schema was inferred.
	nodes int
}

// Nodes is how many literal values, keys and elements the items' schema was inferred from: what
// keeping the schema costs. Items that are a read, or untyped, cost none.
func (l LoopItems) Nodes() int { return l.nodes }

// MaxLoopItemNodesPerRequest bounds the literal nodes whose schemas one request keeps: each node
// inferred holds about a kilobyte of schema, and a request may have many loops each just within
// maxLoopItemNodes. Loops past it are left untyped, as an oversized list is.
const MaxLoopItemNodesPerRequest = 4 * maxLoopItemNodes

// maxLoopItemNodes bounds the literal items whose schema is inferred: values,
// keys and elements together. A literal forEach.items is a short list written
// by hand; past this, inferring it is work the author controls the size of, so
// such items are untyped, as a computed list is, and the engine checks them
// once it has the values.
const maxLoopItemNodes = 10000

// ParseLoopItems reads a forEach's items; LoopItemKind and LoopItemMayBeAbsent
// are its Kind and MayBeAbsent.
func ParseLoopItems(items []byte) LoopItems {
	return ParseLoopItemsContext(context.Background(), items)
}

// ParseLoopItemsContext is ParseLoopItems that reads nothing once ctx is done:
// the items are then untyped, as a computed list is. It checks before decoding
// the items and before inferring their schema, the two steps whose cost grows
// with them; the inference itself is bounded by maxLoopItemNodes.
func ParseLoopItemsContext(ctx context.Context, items []byte) LoopItems {
	if ctx.Err() != nil {
		return LoopItems{}
	}
	literal, read, nodes, ok := loopItems(ctx, items)
	return LoopItems{literal: literal, read: read, ok: ok, nodes: nodes}
}

// Kind is LoopItemKind for these items.
func (l LoopItems) Kind(readKind func(template.Reference) (cue.Kind, bool)) func([]string) (cue.Kind, bool) {
	switch {
	case !l.ok:
		return nil
	case l.literal != nil:
		literal := l.literal
		return func(path []string) (cue.Kind, bool) { return KindAt(literal, append([]string{"0"}, path...)) }
	}
	read := l.read
	return func(path []string) (cue.Kind, bool) { return readKind(elementRead(read, path)) }
}

// MayBeAbsent is LoopItemMayBeAbsent for these items.
func (l LoopItems) MayBeAbsent(mayBeAbsent func(template.Reference) bool) func([]string) bool {
	switch {
	case !l.ok:
		return nil
	case l.literal != nil:
		literal := l.literal
		return func(path []string) bool { return MayBeAbsentAt(literal, append([]string{"0"}, path...)) }
	}
	read := l.read
	return func(path []string) bool { return mayBeAbsent(elementRead(read, path)) }
}

// loopItems is a forEach's items as a literal list's schema, or as the read
// they consist of; ok is false for items that are neither, or a literal list
// of more than maxLoopItemNodes.
func loopItems(ctx context.Context, items []byte) (literal *openapi3.Schema, read template.Reference, nodes int, ok bool) {
	if len(items) == 0 {
		return nil, read, 0, false
	}
	var v interface{}
	if err := json.Unmarshal(items, &v); err != nil {
		return nil, read, 0, false
	}
	switch x := v.(type) {
	case []interface{}:
		if nodes = countNodes(x, maxLoopItemNodes); nodes > maxLoopItemNodes {
			klog.V(4).InfoS("forEach items left untyped: more literal nodes than inferred", "limit", maxLoopItemNodes)
			return nil, read, 0, false
		}
		if ctx.Err() != nil {
			return nil, read, 0, false
		}
		return LiteralSchema(x), read, nodes, true
	case string:
		ref, ok := BareRead(x)
		if !ok || ref.Root == propexpr.EachIdent {
			return nil, read, 0, false
		}
		return nil, ref, 0, true
	}
	return nil, read, 0, false
}

// countNodes counts the values, keys and elements of v, stopping past limit.
func countNodes(v interface{}, limit int) int {
	if limit < 0 {
		// The caller is already past the limit.
		return 1
	}
	n := 1
	switch x := v.(type) {
	case []interface{}:
		for _, e := range x {
			if n += countNodes(e, limit-n); n > limit {
				return n
			}
		}
	case map[string]interface{}:
		for _, e := range x {
			if n += 1 + countNodes(e, limit-n); n > limit {
				return n
			}
		}
	}
	return n
}

// elementRead is the read of path within one element of the list read reads.
func elementRead(read template.Reference, path []string) template.Reference {
	return template.Reference{Root: read.Root, Path: append(append(append([]string{}, read.Path...), "0"), path...)}
}

// BareRead is the read a value consists of when it is one $( ) expression doing
// nothing but read, such as $(source.cfg.regions).
func BareRead(value string) (template.Reference, bool) {
	parsed, err := template.Parse(value)
	if err != nil || !parsed.HasExpr() || !parsed.Whole() {
		return template.Reference{}, false
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return template.Reference{}, false
	}
	plan, err := celexpr.Vela.PlanJSON(raw)
	if err != nil {
		return template.Reference{}, false
	}
	var reads []celengine.Read
	for _, root := range celexpr.Roots {
		reads = append(reads, plan.Reads(root.Name)...)
	}
	if len(reads) != 1 {
		return template.Reference{}, false
	}
	ref := reads[0].Reference
	expr := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(value, "$("), ")"))
	if ref.Defaulted || expr != ref.String() {
		return template.Reference{}, false
	}
	return ref, true
}
