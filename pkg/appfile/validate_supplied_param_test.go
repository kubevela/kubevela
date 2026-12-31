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
	"encoding/json"
	"fmt"
	"runtime"
	"sort"
	"strings"
	"testing"

	"cuelang.org/go/cue/cuecontext"
	"github.com/stretchr/testify/require"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/cue/nesting"
)

// A key an override policy or a workflow step supplies is the Application's data: a key nested
// too deeply for CUE's parser is refused, not parsed, while ordinary keys are looked up as before.
func TestASuppliedParameterKeyIsRefusedBeforeItIsParsed(t *testing.T) {
	params := cuecontext.New().CompileString(`env: host: string, image: string`)

	v, err := suppliedParam(params, "env.host")
	require.NoError(t, err)
	require.True(t, v.Exists())
	v, err = suppliedParam(params, "image")
	require.NoError(t, err)
	require.True(t, v.Exists())
	v, err = suppliedParam(params, "env.missing")
	require.NoError(t, err)
	require.False(t, v.Exists())

	_, err = suppliedParam(params, strings.Repeat("[", nesting.MaxDepth+1))
	require.ErrorContains(t, err, "parameter key: CUE is nested deeper than 1000 levels")
	_, err = suppliedParam(params, "env."+strings.Repeat("[", 200_000))
	require.ErrorContains(t, err, "parameter key: CUE is nested deeper than 1000 levels")
}

// The keys an override policy supplies are its components' properties flattened with dots; a
// policy of another type, or one whose properties are missing or do not decode, supplies none.
func TestOverridePolicyParamKeys(t *testing.T) {
	override := func(raw string) v1beta1.AppPolicy {
		return v1beta1.AppPolicy{Type: "override", Properties: &k8sruntime.RawExtension{Raw: []byte(raw)}}
	}
	keys := OverridePolicyParamKeys(override(`{"components":[{"name":"c","properties":{"env":{"host":"x"},"image":"y"}}]}`))
	sort.Strings(keys)
	require.Equal(t, []string{"env.host", "image"}, keys)
	require.Empty(t, OverridePolicyParamKeys(override(`not json`)))
	require.Empty(t, OverridePolicyParamKeys(v1beta1.AppPolicy{Type: "override"}))
	require.Empty(t, OverridePolicyParamKeys(v1beta1.AppPolicy{Type: "topology",
		Properties: &k8sruntime.RawExtension{Raw: []byte(`{"components":[{"properties":{"a":1}}]}`)}}))
}

// Keys of any spelling are flattened as before: only dots separate them.
func TestOverridePolicyParamKeysKeepEverySpelling(t *testing.T) {
	raw := `{"components":[{"name":"c","properties":{"labels":{"app.kubernetes.io/name":"x","a-b":"y"},` +
		`"list":[{"k":1},2,[]],"empty":{},"n":null}},{"name":"d","properties":{"z":true}}]}`
	keys := OverridePolicyParamKeys(v1beta1.AppPolicy{Type: "override", Properties: &k8sruntime.RawExtension{Raw: []byte(raw)}})
	sort.Strings(keys)
	require.Equal(t, []string{"labels.a-b", "labels.app.kubernetes.io/name", "list.0.k", "list.1", "n", "z"}, keys)
}

// nestedOverride is an override policy of about size bytes whose properties nest one map per
// level, each with a leaf beside it.
func nestedOverride(t testing.TB, size int, segment string) v1beta1.AppPolicy {
	level := fmt.Sprintf(`{"leaf":1,%q:`, segment)
	n := size / len(level)
	if n > 9000 {
		n = 9000 // encoding/json refuses deeper documents
	}
	raw := `{"components":[{"name":"c","properties":` + strings.Repeat(level, n) + "1" + strings.Repeat("}", n) + `}]}`
	require.True(t, json.Valid([]byte(raw)))
	return v1beta1.AppPolicy{Type: "override", Properties: &k8sruntime.RawExtension{Raw: []byte(raw)}}
}

func allocated(f func()) uint64 {
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	f()
	runtime.ReadMemStats(&after)
	return after.TotalAlloc - before.TotalAlloc
}

// Flattening a deeply nested policy does not build every prefix of every key: a 180KB policy
// costs a few megabytes, not gigabytes, and still yields its short keys.
func TestOverridePolicyParamKeysOfADeepPolicyAreCheap(t *testing.T) {
	policy := nestedOverride(t, 180_000, "segment")
	var keys []string
	bytes := allocated(func() { keys = OverridePolicyParamKeys(policy) })
	t.Logf("%d bytes allocated for %d keys", bytes, len(keys))
	require.Less(t, bytes, uint64(16<<20))
	require.Contains(t, keys, "leaf")
	require.Contains(t, keys, "segment.leaf")
}

// The required-parameter check takes the keys a policy supplies from the same bounded walk: a
// policy of about 600 levels of 1KB segments costs its size, not every prefix of every key, and a
// policy key still satisfies a required parameter.
func TestRequiredParamsReadADeepOverridePolicyCheaply(t *testing.T) {
	root := cuecontext.New().CompileString(`parameter: {image: string, env: host: string}`)
	require.NoError(t, root.Err())
	deep := nestedOverride(t, 600*1024, strings.Repeat("a", 1000))
	app := &Appfile{Policies: []v1beta1.AppPolicy{deep}}

	var err error
	bytes := allocated(func() { err = enforceRequiredParams(root, map[string]any{}, app, "c") })
	t.Logf("%d bytes allocated", bytes)
	require.Less(t, bytes, uint64(16<<20))
	require.ErrorContains(t, err, "image")

	supplied := v1beta1.AppPolicy{Type: "override", Properties: &k8sruntime.RawExtension{
		Raw: []byte(`{"components":[{"name":"c","properties":{"image":"x","env":{"host":"h"}}}]}`)}}
	app.Policies = append(app.Policies, supplied, v1beta1.AppPolicy{Type: "override"})
	require.NoError(t, enforceRequiredParams(root, map[string]any{}, app, "c"))
}

// A long key within the nesting bound is kept; what is capped is the bytes of all the keys one
// policy supplies, so many leaves below one long prefix cost the budget, not their product.
func TestOverridePolicyParamKeysCapTheirTotalNotEachKey(t *testing.T) {
	override := func(raw string) v1beta1.AppPolicy {
		return v1beta1.AppPolicy{Type: "override", Properties: &k8sruntime.RawExtension{Raw: []byte(raw)}}
	}
	long := strings.Repeat("a", 1500)
	keys := OverridePolicyParamKeys(override(`{"components":[{"name":"c","properties":{"short":1,"` + long + `":1}}]}`))
	sort.Strings(keys)
	require.Equal(t, []string{long, "short"}, keys)

	// 200 levels of 990-byte segments, then 20000 leaves: every leaf key is ~200KB long.
	var b strings.Builder
	b.WriteString(`{"components":[{"name":"c","properties":{"top":1,`)
	segment := strings.Repeat("s", 990)
	for i := 0; i < 200; i++ {
		fmt.Fprintf(&b, "%q:{", segment)
	}
	for i := 0; i < 20000; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `"k%d":1`, i)
	}
	b.WriteString(strings.Repeat("}", 200) + `}}]}`)
	policy := override(b.String())
	require.True(t, json.Valid(policy.Properties.Raw))
	bytes := allocated(func() { keys = OverridePolicyParamKeys(policy) })
	t.Logf("%d bytes allocated for %d keys", bytes, len(keys))
	require.Less(t, bytes, uint64(16<<20))
	require.Contains(t, keys, "top")
	total := 0
	for _, k := range keys {
		total += len(k)
	}
	require.LessOrEqual(t, total, maxCollectedKeyBytes)
}

// Once a policy's keys pass maxCollectedKeyBytes, which of them are kept does not depend on Go's
// map order: within the scalars, and within the composites, of every level the keys are walked
// in sorted order, so the same policy always supplies the same keys. The budget runs out below
// the top level here, so the nested walk's order decides what is kept.
func TestOverridePolicyParamKeysPastTheBudgetAreDeterministic(t *testing.T) {
	const top, below = 1000, 3000
	var b strings.Builder
	b.WriteString(`{"components":[{"name":"c","properties":{`)
	pad := strings.Repeat("k", 500)
	// About 0.5MB of top-level scalar keys, within the budget, then about 1.5MB below a map,
	// which passes it.
	for i := 0; i < top; i++ {
		fmt.Fprintf(&b, `"%s%04d":1,`, pad, i)
	}
	b.WriteString(`"nested":{`)
	for i := 0; i < below; i++ {
		if i > 0 {
			b.WriteString(",")
		}
		fmt.Fprintf(&b, `"%s%04d":1`, pad, i)
	}
	b.WriteString(`}}}]}`)
	policy := v1beta1.AppPolicy{Type: "override", Properties: &k8sruntime.RawExtension{Raw: []byte(b.String())}}

	first := OverridePolicyParamKeys(policy)
	require.Greater(t, len(first), top, "no nested key was kept")
	require.Less(t, len(first), top+below, "the policy did not pass the key budget")
	for i := 0; i < top; i++ {
		require.Equal(t, fmt.Sprintf("%s%04d", pad, i), first[i], "every top-level key is kept, in sorted order")
	}
	// The nested keys kept are the first ones in sorted order, not whichever map order gave.
	for i, k := range first[top:] {
		require.Equal(t, fmt.Sprintf("nested.%s%04d", pad, i), k, "nested key %d", i)
	}
	for i := 0; i < 20; i++ {
		require.Equal(t, first, OverridePolicyParamKeys(policy), "run %d kept other keys", i)
	}
}
