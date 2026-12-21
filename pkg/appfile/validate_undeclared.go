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
	"k8s.io/klog/v2"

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
	snippet, err := cueParamBlock(declared)
	if err != nil {
		return undeclared, nil
	}
	resolved, err := schemaOf(snippet)
	if err != nil {
		klog.V(4).Infof("judging undeclared parameters without resolving conditionals: %v", err)
		return undeclared, nil
	}
	undeclared, _ = splitDeclared(resolved, params, "")
	return undeclared, nil
}

// splitDeclared walks params against schema and returns the paths the schema
// does not declare, and params with those paths left out, at every depth.
func splitDeclared(schema cue.Value, params map[string]any, prefix string) ([]string, map[string]any) {
	// A pattern constraint ([string]: T) declares every string-keyed field at this level.
	if schema.LookupPath(cue.MakePath(cue.AnyString)).Exists() {
		return nil, params
	}

	declared := make(map[string]cue.Value)
	it, err := schema.Fields(cue.Optional(true), cue.Definitions(false), cue.Hidden(false))
	if err != nil {
		// Fields that cannot be enumerated cannot be judged.
		return nil, params
	}
	for it.Next() {
		declared[cueutils.GetSelectorLabel(it.Selector())] = it.Value()
	}

	var undeclared []string
	kept := make(map[string]any, len(params))
	for key, val := range params {
		path := key
		if prefix != "" {
			path = prefix + "." + key
		}
		fieldSchema, ok := declared[key]
		if !ok {
			undeclared = append(undeclared, path)
			continue
		}
		switch v := val.(type) {
		case map[string]any:
			if fieldSchema.IncompleteKind() == cue.StructKind {
				u, k := splitDeclared(fieldSchema, v, path)
				undeclared = append(undeclared, u...)
				kept[key] = k
				continue
			}
		case []any:
			if fieldSchema.IncompleteKind() == cue.ListKind {
				items := make([]any, len(v))
				for i, item := range v {
					items[i] = item
					m, isMap := item.(map[string]any)
					if !isMap {
						continue
					}
					elem := listElemSchema(fieldSchema, i)
					if !elem.Exists() || elem.IncompleteKind() != cue.StructKind {
						continue
					}
					u, k := splitDeclared(elem, m, fmt.Sprintf("%s[%d]", path, i))
					undeclared = append(undeclared, u...)
					items[i] = k
				}
				kept[key] = items
				continue
			}
		}
		kept[key] = val
	}
	return undeclared, kept
}

// listElemSchema is the schema of a list's i-th element. Once values are
// unified in, the list is concrete and has no element pattern left.
func listElemSchema(list cue.Value, i int) cue.Value {
	if v := list.LookupPath(cue.MakePath(cue.Index(i))); v.Exists() {
		return v
	}
	return list.LookupPath(cue.MakePath(cue.AnyIndex))
}

func undeclaredError(undeclared []string) error {
	sort.Strings(undeclared)
	return fmt.Errorf("undeclared parameters: %s", strings.Join(undeclared, ","))
}
