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
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"testing"
	"time"

	"cuelang.org/go/cue"
	"github.com/stretchr/testify/require"
	"k8s.io/klog/v2"
)

// wideObjects is a list of n objects of k keys each, as decoded JSON.
func wideObjects(n, k int) []interface{} {
	out := make([]interface{}, n)
	for i := range out {
		obj := make(map[string]interface{}, k)
		for j := 0; j < k; j++ {
			obj[fmt.Sprintf("k%d", j)] = "v"
		}
		out[i] = obj
	}
	return out
}

// Merge intersected two objects' required keys with a nested
// loop, K^2 for K keys.
func TestLiteralSchemaMergesWideObjectsLinearly(t *testing.T) {
	start := time.Now()
	s := LiteralSchema(wideObjects(2, 100000))
	require.Less(t, time.Since(start), 5*time.Second)
	require.Len(t, s.Items.Value.Required, 100000)
}

// Literal items past maxLoopItemNodes are not inferred, and read
// as untyped, like a computed list.
func TestLoopItemsPastTheBudgetAreUntyped(t *testing.T) {
	raw, err := json.Marshal(wideObjects(2, maxLoopItemNodes))
	require.NoError(t, err)
	require.Nil(t, LoopItemKind(raw, nil))
	require.Nil(t, LoopItemMayBeAbsent(raw, nil))

	small, err := json.Marshal(wideObjects(2, 3))
	require.NoError(t, err)
	k, ok := LoopItemKind(small, nil)([]string{"k1"})
	require.True(t, ok)
	require.Equal(t, cue.StringKind, k)
}

// countNodes counts a list or object as one, each element as itself, and each
// object entry as one beside its value.
func TestCountNodes(t *testing.T) {
	require.Equal(t, 1, countNodes("v", maxLoopItemNodes))
	require.Equal(t, 3, countNodes([]interface{}{"a", "b"}, maxLoopItemNodes))
	require.Equal(t, 4, countNodes([]interface{}{map[string]interface{}{"k": "v"}}, maxLoopItemNodes))
	require.Equal(t, 6, countNodes([]interface{}{map[string]interface{}{"k": map[string]interface{}{"j": 1}}}, maxLoopItemNodes))
}

// strings is a list of n strings, n+1 nodes.
func stringsList(n int) []interface{} {
	out := make([]interface{}, n)
	for i := range out {
		out[i] = "v"
	}
	return out
}

func TestLoopItemsBudgetBoundary(t *testing.T) {
	keyed := func(keys, extra int) []interface{} {
		// One object of keys entries, 2 nodes each, beside extra strings.
		return append(wideObjects(1, keys), stringsList(extra)...)
	}
	cases := map[string]struct {
		items []interface{}
		typed bool
	}{
		"exactly the budget of elements":  {stringsList(maxLoopItemNodes - 1), true},
		"one element over":                {stringsList(maxLoopItemNodes), false},
		"exactly the budget with entries": {keyed((maxLoopItemNodes-4)/2, 2), true},
		"one entry node over":             {keyed((maxLoopItemNodes-4)/2, 3), false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			n := countNodes(tc.items, maxLoopItemNodes)
			if tc.typed {
				require.Equal(t, maxLoopItemNodes, n)
			} else {
				require.Equal(t, maxLoopItemNodes+1, n)
			}
			raw, err := json.Marshal(tc.items)
			require.NoError(t, err)
			require.Equal(t, tc.typed, ParseLoopItems(raw).ok)
		})
	}
}

// Items left untyped for their size say so at V(4).
func TestLoopItemsPastTheBudgetAreLogged(t *testing.T) {
	fs := flag.NewFlagSet("klog", flag.ContinueOnError)
	klog.InitFlags(fs)
	require.NoError(t, fs.Set("v", "4"))
	var logs bytes.Buffer
	klog.LogToStderr(false)
	klog.SetOutput(&logs)
	t.Cleanup(func() {
		_ = fs.Set("v", "0")
		klog.SetOutput(nil)
		klog.LogToStderr(true)
	})

	raw, err := json.Marshal(stringsList(maxLoopItemNodes - 1))
	require.NoError(t, err)
	ParseLoopItems(raw)
	klog.Flush()
	require.NotContains(t, logs.String(), "forEach items", "items within the budget are inferred quietly")

	raw, err = json.Marshal(stringsList(maxLoopItemNodes))
	require.NoError(t, err)
	ParseLoopItems(raw)
	klog.Flush()
	require.Contains(t, logs.String(), "forEach items")
	require.Contains(t, logs.String(), fmt.Sprint(maxLoopItemNodes))
}

// countNodes stops descending once its limit is spent, so a deep chain costs the limit, not its
// depth: it reads at most about the limit's levels, each counted with its key.
func TestCountNodesStopsAtItsLimit(t *testing.T) {
	var deep interface{} = "v"
	for i := 0; i < 5000; i++ {
		if i%2 == 0 {
			deep = []interface{}{deep}
		} else {
			deep = map[string]interface{}{"k": deep}
		}
	}
	n := countNodes(deep, 10)
	require.Greater(t, n, 10)
	require.LessOrEqual(t, n, 2*10+2)
}
