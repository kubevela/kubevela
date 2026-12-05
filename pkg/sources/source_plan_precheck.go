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

	celengine "github.com/kubevela/pkg/cel"
	"github.com/kubevela/pkg/cel/template"

	"github.com/oam-dev/kubevela/pkg/definition/celexpr"
)

// planTree, planJSON and evalTree are the expression engine's entry points that plan a
// properties blob. They are variables so tests can count the plans made.
var (
	planTree = func(tree interface{}) (*celengine.Plan, error) { return celexpr.Vela.Plan(tree) }
	planJSON = func(doc []byte) (*celengine.Plan, error) { return celexpr.Vela.PlanJSON(doc) }
	evalTree = func(ctx context.Context, tree interface{}, resolvers map[string]celengine.Resolver, opts celengine.TreeOptions) (interface{}, error) {
		return celexpr.Vela.EvalTree(ctx, tree, resolvers, opts)
	}
)

// mayHoldExpression reports whether any string in a decoded properties blob may hold an
// expression: whether it contains the "$(" delimiter. It is the cheap check admission and the
// component-read planner make on the raw bytes, for a blob already decoded,
// where a \u escape that spells the delimiter has already become "$(". A blob without one has
// nothing for the planner to find, and planning it still walks every leaf, building its path,
// and copies the tree.
//
// It visits the values template.Walk visits, the strings in maps and lists, but builds no paths
// and stops at the first hit. Keys are never expressions.
func mayHoldExpression(node interface{}) bool {
	switch v := node.(type) {
	case string:
		return template.MayContainExpr(v)
	case map[string]interface{}:
		for _, child := range v {
			if mayHoldExpression(child) {
				return true
			}
		}
	case []interface{}:
		for _, child := range v {
			if mayHoldExpression(child) {
				return true
			}
		}
	}
	return false
}

// copyTree is what evaluating a blob without expressions returns: the same tree, rebuilt, so the
// caller can change the result without changing its input. It mirrors template.Map, without the
// paths.
func copyTree(node interface{}) interface{} {
	switch v := node.(type) {
	case map[string]interface{}:
		if v == nil {
			return v
		}
		out := make(map[string]interface{}, len(v))
		for k, child := range v {
			out[k] = copyTree(child)
		}
		return out
	case []interface{}:
		if v == nil {
			return v
		}
		out := make([]interface{}, len(v))
		for i, child := range v {
			out[i] = copyTree(child)
		}
		return out
	default:
		return node
	}
}
