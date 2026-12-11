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
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/validation/field"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
)

// longKeyBlob is properties with n leaves under one key of keyLen bytes, each
// leaf holding leaf: the shape whose per-leaf path copies grew with key length
// times leaf count.
func longKeyBlob(keyLen, n int, leaf string) []byte {
	var b strings.Builder
	b.WriteString(`{"`)
	b.WriteString(strings.Repeat("k", keyLen))
	b.WriteString(`":{`)
	for i := 0; i < n; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `"l%d":%q`, i, leaf)
	}
	b.WriteString(`}}`)
	return []byte(b.String())
}

// retainedPathBytes is what a plan keeps per leaf that grows with the leaf's
// path: its property, dotted path and segments.
func retainedPathBytes(lp leafPlan) int {
	n := 0
	for _, lf := range lp.leaves {
		n += len(lf.property) + len(lf.path())
		for _, s := range lf.segments() {
			n += len(s)
		}
	}
	return n
}

// A blob of long paths must not be flattened into path copies
// that grow with path length times leaf count.
func TestPlanLeavesBoundsPathMemory(t *testing.T) {
	base := field.NewPath("spec", "components").Index(0).Child("properties")

	t.Run("a blob with no expression is not flattened", func(t *testing.T) {
		raw := longKeyBlob(8<<10, 4000, "plain")
		lp := planLeaves(raw, base, false)
		require.NoError(t, lp.malformed)
		require.Nil(t, lp.plan)
		require.Empty(t, lp.leaves)
	})

	t.Run("a blob of long expression paths is refused before it is flattened", func(t *testing.T) {
		raw := longKeyBlob(8<<10, 4000, "$(context.name)")
		lp := planLeaves(raw, base, false)
		require.Error(t, lp.malformed)
		require.Contains(t, lp.malformed.Error(), fmt.Sprintf("more than the %d bytes", leafPathBudget(raw)))
		require.LessOrEqual(t, retainedPathBytes(lp), leafPathBudget(raw))
	})

	t.Run("a source blob of long literal paths is refused too", func(t *testing.T) {
		raw := longKeyBlob(8<<10, 4000, "plain")
		lp := planLeaves(raw, base, true)
		require.Error(t, lp.malformed)
	})

	t.Run("ordinary nesting stays within the budget", func(t *testing.T) {
		raw := []byte(`{"spec":{"template":{"spec":{"containers":[{"name":"$(context.name)",` +
			`"resources":{"limits":{"cpu":"1","memory":"1Gi"}}}]}}},"image":"nginx"}`)
		lp := planLeaves(raw, base, true)
		require.NoError(t, lp.malformed)
		require.NotNil(t, lp.plan)
		require.Len(t, lp.leaves, 4)
		lf, ok := lp.leaf("spec.template.spec.containers[0].name")
		require.True(t, ok)
		require.Equal(t, "spec.template.spec.containers.0.name", lf.path())
		require.Equal(t, []string{"spec", "template", "spec", "containers", "0", "name"}, lf.segments())
		require.Equal(t, base.Child("spec", "template", "spec", "containers").Index(0).Child("name").String(),
			lf.fieldPath.String())

		// Outside a source only the expression leaves are kept.
		lp = planLeaves(raw, base, false)
		require.Len(t, lp.leaves, 1)
	})

	t.Run("admission refuses the Application with the limit", func(t *testing.T) {
		raw := longKeyBlob(8<<10, 4000, "$(context.name)")
		app := &v1beta1.Application{
			ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: "default"},
			Spec: v1beta1.ApplicationSpec{Components: []common.ApplicationComponent{{
				Name: "c", Type: "webservice", Properties: &runtime.RawExtension{Raw: raw},
			}}},
		}
		errs := (&ValidatingHandler{}).ValidateSources(context.Background(), app)
		require.NotEmpty(t, errs)
		require.Contains(t, errs.ToAggregate().Error(), "field paths")
	})
}

// The API server escapes &, < and > in the JSON it sends as \u escapes, so URLs and PromQL
// carry escapes that cannot spell an expression: such a blob takes the fast path however its
// paths add up, while an escape that can spell $ or ( still has the blob planned.
func TestOnlyEscapesThatCanSpellAnExpressionArePlanned(t *testing.T) {
	base := field.NewPath("spec", "components").Index(0).Child("properties")
	// u spells a JSON \u escape: Go source would otherwise read it as the character.
	u := func(hex string) string { return `\u` + hex }
	ints := strings.TrimSuffix(strings.Repeat("0,", 2000), ",")
	raw := []byte(`{"url":"http://x/?a=1` + u("0026") + `b=2","query":"up ` + u("003e") + ` 0 ` + u("003C") + ` 1","` +
		strings.Repeat("k", 200) + `":[` + ints + `]}`)
	require.Greater(t, leafPathBudgetUsed(t, raw), 0, "the paths alone would be refused")
	lp := planLeaves(raw, base, false)
	require.NoError(t, lp.malformed)
	require.Nil(t, lp.plan)
	require.Empty(t, lp.leaves)

	for _, expr := range []string{`$(context.name)`, u("0024") + `(context.name)`, `$` + u("0028") + `context.name)`,
		u("0024") + u("0028") + `context.name)`} {
		lp := planLeaves([]byte(`{"name":"`+expr+`","url":"a`+u("0026")+`b"}`), base, false)
		require.NoError(t, lp.malformed, expr)
		require.NotNil(t, lp.plan, expr)
		require.Len(t, lp.leaves, 1, expr)
	}
	require.True(t, mayHoldExpression([]byte(`"`+u("0024")+`"`)))
	require.True(t, mayHoldExpression([]byte(`"`+u("0028")+`"`)))
	require.False(t, mayHoldExpression([]byte(`"`+u("0026")+u("003C")+u("003e")+u("00e9")+`$ ( \\u"`)))
}

// leafPathBudgetUsed is how far raw's field paths are past its budget: positive when refused.
func leafPathBudgetUsed(t *testing.T, raw []byte) int {
	var decoded interface{}
	require.NoError(t, json.Unmarshal(raw, &decoded))
	limit := leafPathBudget(raw)
	return leafPathBytes(decoded, 0, 1<<62) - limit
}

// A blob whose paths add up to exactly the budget is planned; one byte more is refused.
func TestTheLeafPathBudgetBoundary(t *testing.T) {
	base := field.NewPath("spec", "components").Index(0).Child("properties")
	// Under a key with 16 children, one more byte of key adds 17 path bytes and 16 of budget.
	blob := func(keyLen int) []byte {
		children := make([]string, 16)
		for i := range children {
			children[i] = fmt.Sprintf(`"%c":0`, 'a'+i)
		}
		return []byte(`{"e":"$(context.name)","` + strings.Repeat("k", keyLen) + `":{` + strings.Join(children, ",") + `}}`)
	}
	keyLen := 1 - leafPathBudgetUsed(t, blob(1))
	require.Equal(t, 0, leafPathBudgetUsed(t, blob(keyLen)))
	lp := planLeaves(blob(keyLen), base, false)
	require.NoError(t, lp.malformed)
	require.NotNil(t, lp.plan)

	require.Equal(t, 1, leafPathBudgetUsed(t, blob(keyLen+1)))
	lp = planLeaves(blob(keyLen+1), base, false)
	require.ErrorContains(t, lp.malformed, "field paths")
}

// The walk returns as soon as its budget is spent: a deep chain past the limit costs about the
// limit, not the paths of every level below it.
func TestLeafPathBytesStopsAtItsLimit(t *testing.T) {
	var deep interface{} = "v"
	for i := 0; i < 5000; i++ {
		if i%2 == 0 {
			deep = map[string]interface{}{"k": deep}
		} else {
			deep = []interface{}{deep}
		}
	}
	n := leafPathBytes(deep, 0, 100)
	require.Greater(t, n, 100)
	require.Less(t, n, 1000)
}
