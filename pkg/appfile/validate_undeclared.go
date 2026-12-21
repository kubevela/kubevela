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

	cueutils "github.com/oam-dev/kubevela/pkg/cue"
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
	switch v := val.(type) {
	case map[string]any:
		if st, ok := ofKind(schema, cue.StructKind); ok {
			return splitDeclared(st, v, path)
		}
	case []any:
		if list, ok := ofKind(schema, cue.ListKind); ok {
			var undeclared []string
			items := make([]any, len(v))
			for i, item := range v {
				items[i] = item
				if elem := listElemSchema(list, i); elem.Exists() {
					u, k := splitValue(elem, item, fmt.Sprintf("%s[%d]", path, i))
					undeclared = append(undeclared, u...)
					items[i] = k
				}
			}
			return undeclared, items
		}
	}
	return nil, val
}

// ofKind is schema as kind k, taking the one branch of kind k from a
// disjunction such as k | string | null.
func ofKind(schema cue.Value, k cue.Kind) (cue.Value, bool) {
	kind := schema.IncompleteKind()
	if kind == k {
		return schema, true
	}
	if kind&k == 0 {
		return schema, false
	}
	var match []cue.Value
	if op, args := schema.Expr(); op == cue.OrOp {
		for _, a := range args {
			if a.IncompleteKind() == k {
				match = append(match, a)
			}
		}
	}
	if len(match) != 1 {
		return schema, false
	}
	return match[0], true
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

func undeclaredError(undeclared []string) error {
	sort.Strings(undeclared)
	return fmt.Errorf("undeclared parameters: %s", strings.Join(undeclared, ","))
}
