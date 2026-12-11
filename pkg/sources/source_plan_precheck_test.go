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
	gocontext "context"
	"fmt"
	"testing"

	celengine "github.com/kubevela/pkg/cel"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/runtime"
)

// planCounts counts the engine's planner calls by entry point while a test runs.
type planCounts struct{ trees, jsonDocs, evals int }

func countPlans(t *testing.T) *planCounts {
	t.Helper()
	c := &planCounts{}
	prevTree, prevJSON, prevEval := planTree, planJSON, evalTree
	t.Cleanup(func() { planTree, planJSON, evalTree = prevTree, prevJSON, prevEval })
	planTree = func(tree interface{}) (*celengine.Plan, error) {
		c.trees++
		return prevTree(tree)
	}
	planJSON = func(doc []byte) (*celengine.Plan, error) {
		c.jsonDocs++
		return prevJSON(doc)
	}
	evalTree = func(ctx gocontext.Context, tree interface{}, resolvers map[string]celengine.Resolver, opts celengine.TreeOptions) (interface{}, error) {
		c.evals++
		return prevEval(ctx, tree, resolvers, opts)
	}
	return c
}

// plainProperties is a properties blob of n string leaves, none holding an expression.
func plainProperties(n int) map[string]interface{} {
	items := make([]interface{}, n)
	for i := range items {
		items[i] = map[string]interface{}{"name": fmt.Sprintf("item-%d", i), "value": "plain text, a $ sign and (parens)", "port": i}
	}
	return map[string]interface{}{"image": "nginx", "items": items}
}

// A blob that holds no expression is not planned at any entry point: there is nothing in it for
// the planner to find, and planning it walks and copies every leaf.
func TestPlainPropertiesAreNotPlanned(t *testing.T) {
	plain := plainProperties(200)

	t.Run("Check", func(t *testing.T) {
		c := countPlans(t)
		e, err := NewSourceEngine(SourceEngineOptions{Surface: SurfaceComponent})
		require.NoError(t, err)
		assert.Empty(t, e.Check(plain))
		assert.Zero(t, c.trees, "Check planned a blob with no expression")
	})

	t.Run("independentBindings", func(t *testing.T) {
		c := countPlans(t)
		pCtx := prefetchContext(t, 2)
		r := newSourceResolver(pCtx.GetCtx(), contextValuesFor(pCtx), SurfaceComponent, sourceInputsFromContext(pCtx))
		assert.Empty(t, r.independentBindings(plain))
		assert.Zero(t, c.trees, "prefetch planned a blob with no expression")
	})

	t.Run("resolveSourceNode", func(t *testing.T) {
		c := countPlans(t)
		pCtx := prefetchContext(t, 2)
		r := newSourceResolver(pCtx.GetCtx(), contextValuesFor(pCtx), SurfaceComponent, sourceInputsFromContext(pCtx))
		out, err := resolveSourceNode(plain, r)
		require.NoError(t, err)
		assert.Equal(t, plain, out)
		assert.Zero(t, c.evals, "resolution planned a blob with no expression")
		// The result is a copy, as the engine's is: changing it leaves the input alone.
		out.(map[string]interface{})["items"].([]interface{})[0].(map[string]interface{})["name"] = "changed"
		assert.Equal(t, "item-0", plain["items"].([]interface{})[0].(map[string]interface{})["name"])
	})

	t.Run("readsIn", func(t *testing.T) {
		c := countPlans(t)
		raw := []byte(`{"image":"nginx","env":[{"name":"a","value":"b"}]}`)
		reads, err := readsIn(&runtime.RawExtension{Raw: raw}, -1)
		require.NoError(t, err)
		assert.Nil(t, reads)
		assert.Zero(t, c.jsonDocs, "component reads planned a blob with no expression")
	})

	t.Run("readsIn does not plan a blob whose only escapes are the API server's", func(t *testing.T) {
		// encoding/json escapes &, < and > as \u0026, \u003c and \u003e, so a URL or a
		// comparison in a property arrives escaped; none of those can spell $(.
		c := countPlans(t)
		raw := []byte(`{"url":"http://h/?a=1\u0026b=2","cmd":"x \u003e y \u003c z"}`)
		reads, err := readsIn(&runtime.RawExtension{Raw: raw}, -1)
		require.NoError(t, err)
		assert.Nil(t, reads)
		assert.Zero(t, c.jsonDocs, "component reads planned a blob with no expression")
	})

	t.Run("readsIn still reads an escaped expression", func(t *testing.T) {
		for name, raw := range map[string]string{
			"plain":          `{"host":"$(component.db.output.status.endpoint)"}`,
			"dollar escaped": `{"host":"\u0024(component.db.output.status.endpoint)"}`,
			"paren escaped":  `{"host":"$\u0028component.db.output.status.endpoint)"}`,
		} {
			c := countPlans(t)
			reads, err := readsIn(&runtime.RawExtension{Raw: []byte(raw)}, -1)
			require.NoError(t, err, name)
			require.Len(t, reads, 1, name)
			assert.Equal(t, "db", reads[0].Producer, name)
			assert.Equal(t, 1, c.jsonDocs, name)
		}
	})
}

// When one expression in a blob is malformed, the blob is planned leaf by leaf, but only the
// leaves that can hold an expression: the plain ones cost no plan.
func TestPerLeafPlanningSkipsPlainLeaves(t *testing.T) {
	props := plainProperties(200)
	props["bad"] = "$(source.leaf0.v +)"
	props["good"] = "$(source.leaf1.v)"

	c := countPlans(t)
	pCtx := prefetchContext(t, 2)
	r := newSourceResolver(pCtx.GetCtx(), contextValuesFor(pCtx), SurfaceComponent, sourceInputsFromContext(pCtx))
	assert.Equal(t, []string{"leaf1"}, r.independentBindings(props))
	// One plan of the whole blob, which fails, then one for each of the two expression leaves.
	assert.Equal(t, 3, c.trees)

	c.trees = 0
	e, err := NewSourceEngine(SourceEngineOptions{Surface: SurfaceComponent})
	require.NoError(t, err)
	var reported []string
	for _, b := range e.Check(props) {
		reported = append(reported, b.Property)
	}
	assert.Contains(t, reported, "bad")
	assert.Equal(t, 3, c.trees)
}

// mayHoldExpression is the pre-check: it is never false for a blob with an expression anywhere.
func TestMayHoldExpression(t *testing.T) {
	for _, tc := range []struct {
		node interface{}
		want bool
	}{
		{nil, false},
		{42, false},
		{"plain", false},
		{"$(x)", true},
		{"a $$(literal)", true}, // an escaped delimiter is the planner's to unescape
		{"$(unterminated", true},
		{map[string]interface{}{"a": []interface{}{1, "x", map[string]interface{}{"b": "$(c)"}}}, true},
		{map[string]interface{}{"a": []interface{}{1, "x", map[string]interface{}{"$(key)": "c"}}}, false}, // keys are never expressions
		{plainProperties(50), false},
	} {
		assert.Equal(t, tc.want, mayHoldExpression(tc.node), "%v", tc.node)
	}
}
