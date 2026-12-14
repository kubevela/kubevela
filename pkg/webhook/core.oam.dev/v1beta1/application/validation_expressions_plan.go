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
package application

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"

	celengine "github.com/kubevela/pkg/cel"
	"k8s.io/apimachinery/pkg/util/validation/field"

	"github.com/oam-dev/kubevela/pkg/definition/celexpr"
)

// leafPlan is one properties blob as admission addresses it, leaves with field
// paths, beside the plan of its expressions, so every check reads the
// expressions once rather than parsing each leaf again.
type leafPlan struct {
	leaves []inputLeaf
	plan   *celengine.Plan
	// faults are the expressions that do not parse or compile; the plan is
	// nil when there are any.
	faults  celengine.CheckErrors
	leafFor map[string]inputLeaf
	// malformed is set when the blob is not JSON, and nothing else is.
	malformed error
}

// leafPathBudgetPerByte and leafPathBudgetFloor bound the field paths admission
// builds for one properties blob: their lengths, summed over every key and list
// element, may be at most leafPathBudgetPerByte times the blob's size plus
// leafPathBudgetFloor. A path is the concatenation of its ancestors' keys, so a
// blob of long keys or deep nesting otherwise costs path length times leaf
// count, quadratic in its size, before anything is checked. Ordinary properties
// sum to between one and five times their size (Kubernetes-shaped nesting of
// eight levels sits near four); 16 leaves room for unusually deep ones, and the
// floor for small blobs whose keys outweigh their values. Within the budget,
// admission memory for a blob is a small multiple of its size.
const (
	leafPathBudgetPerByte = 16
	leafPathBudgetFloor   = 4096
)

// leafPathBudget is the most path bytes admission builds for raw.
func leafPathBudget(raw []byte) int {
	return leafPathBudgetPerByte*len(raw) + leafPathBudgetFloor
}

// leafPathBytes sums the length of the engine-syntax path of every key and list
// element below node, the paths a walk of the blob builds, stopping once the sum
// passes limit. It allocates nothing.
func leafPathBytes(node interface{}, prefix, limit int) int {
	if limit < 0 {
		// The caller's sum is already past the limit.
		return 0
	}
	total := 0
	switch v := node.(type) {
	case map[string]interface{}:
		for k, child := range v {
			n := len(k)
			if prefix > 0 {
				n += prefix + 1
			}
			total += n + leafPathBytes(child, n, limit-total-n)
			if total > limit {
				return total
			}
		}
	case []interface{}:
		for i, child := range v {
			n := prefix + 2 + len(strconv.Itoa(i))
			total += n + leafPathBytes(child, n, limit-total-n)
			if total > limit {
				return total
			}
		}
	}
	return total
}

// mayHoldExpression is false only for a blob no string of which can hold an
// expression: one without the delimiter, and without a \u escape that could
// spell half of it. Other escapes are common: the API server escapes every &,
// < and > it sends, so URLs and PromQL carry them.
func mayHoldExpression(raw []byte) bool {
	if bytes.Contains(raw, []byte("$(")) {
		return true
	}
	for rest := raw; ; {
		i := bytes.Index(rest, []byte(`\u`))
		if i < 0 {
			return false
		}
		rest = rest[i+2:]
		if len(rest) >= 4 && (bytes.EqualFold(rest[:4], []byte("0024")) || bytes.EqualFold(rest[:4], []byte("0028"))) {
			return true
		}
	}
}

// planLeaves plans one properties blob. keepLiterals keeps every leaf, which a
// source's properties need to be checked against its parameters; otherwise only
// the leaves holding an expression are kept, the only ones a fault or a read can
// be at.
func planLeaves(raw []byte, base *field.Path, keepLiterals bool) leafPlan {
	// A blob with no expression has nothing to check and no plan: the passes
	// skip it without loading the definition it feeds, or flattening it.
	if !keepLiterals && !mayHoldExpression(raw) && json.Valid(raw) {
		return leafPlan{}
	}
	// The engine decodes the same way, so its error for a blob that is not JSON
	// is this one.
	var decoded interface{}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return leafPlan{malformed: err}
	}
	// The budget is checked before the engine walks the blob, which builds the
	// same paths.
	if limit := leafPathBudget(raw); leafPathBytes(decoded, 0, limit) > limit {
		return leafPlan{malformed: fmt.Errorf("the field paths in these properties add up to more than the %d bytes "+
			"admission checks expressions in (%d per byte of properties, plus %d); use shorter keys or less nesting",
			limit, leafPathBudgetPerByte, leafPathBudgetFloor)}
	}
	plan, err := celexpr.Vela.PlanJSON(raw)
	err = celexpr.ExplainFaults(err)
	var faults celengine.CheckErrors
	if err != nil && !errors.As(err, &faults) {
		return leafPlan{malformed: err}
	}
	lp := leafPlan{leaves: flattenLeafPaths(decoded, base, keepLiterals), leafFor: map[string]inputLeaf{}, faults: faults}
	for _, lf := range lp.leaves {
		lp.leafFor[lf.property] = lf
	}
	if plan == nil || len(plan.Expressions()) == 0 {
		return lp
	}
	lp.plan = plan
	return lp
}

// fieldPath is where a fault at property sits, or base when it is not a leaf.
func (lp leafPlan) fieldPath(property string, base *field.Path) *field.Path {
	if lf, ok := lp.leafFor[property]; ok {
		return lf.fieldPath
	}
	return base
}

// leaf is the leaf at property.
func (lp leafPlan) leaf(property string) (inputLeaf, bool) {
	lf, ok := lp.leafFor[property]
	return lf, ok
}

// leafText is the leaf's value as written, for an error beside it.
func (lp leafPlan) leafText(property string) interface{} {
	if lf, ok := lp.leafFor[property]; ok {
		return lf.literal
	}
	return property
}
