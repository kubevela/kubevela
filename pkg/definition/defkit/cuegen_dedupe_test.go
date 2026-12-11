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

package defkit_test

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/cuecontext"
	"github.com/stretchr/testify/require"

	"github.com/oam-dev/kubevela/pkg/definition/defkit"
)

// Dedupe("key") and DedupeHelper used to render an all-pairs comprehension (each item compared
// with every earlier one), so a definition written with defkit let a tenant's list of a few
// thousand entries keep the controller and webhook busy for minutes. These tests
// render each code path that emits a dedupe, check the output keeps the first item of each key
// in order (what the all-pairs form did), and render a large list under a time bound, under both
// CUE evaluators the controller may run.

var dedupeEvaluators = map[string]cuecontext.EvalVersion{"evalv2": cuecontext.EvalV2, "evalv3": cuecontext.EvalV3}

// dedupeScaleBudget bounds rendering dedupeScaleEntries entries. The all-pairs form takes far
// longer than this at that size; the keyed form takes seconds even on a loaded machine.
const (
	dedupeScaleEntries = 20000
	dedupeScaleBudget  = 2 * time.Minute
)

type dedupeCase struct {
	name string
	// cue is the generated definition.
	cue string
	// input adds the list the dedupe reads to the generated definition.
	input func(cue string, items []map[string]any) string
	// path is the deduped field.
	path string
	// want is the expected result: the all-pairs semantics, written in Go.
	want func(items []map[string]any) []map[string]any
}

// keepFirst keeps the first item of each key, in order, among the items keep accepts.
func keepFirst(items []map[string]any, key string, keep func(map[string]any) bool, mapItem func(map[string]any) map[string]any) []map[string]any {
	seen := map[any]bool{}
	out := []map[string]any{}
	for _, it := range items {
		if keep != nil && !keep(it) {
			continue
		}
		if seen[it[key]] {
			continue
		}
		seen[it[key]] = true
		if mapItem != nil {
			it = mapItem(it)
		}
		out = append(out, it)
	}
	return out
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	require.NoError(t, err)
	return string(b)
}

func dedupeCases(t *testing.T) []dedupeCase {
	t.Helper()
	// The generated template reads volumesList by a bare reference, so it is declared inside
	// the generated template block.
	templateList := func(cue string, items []map[string]any) string {
		require.Contains(t, cue, "\ntemplate: {\n")
		return strings.Replace(cue, "\ntemplate: {\n", "\ntemplate: {\n\tvolumesList: "+mustJSON(t, items)+"\n", 1)
	}
	plain := func(items []map[string]any) []map[string]any { return keepFirst(items, "name", nil, nil) }

	// collectionOpToCUE: From(...).Dedupe(...) set as a value.
	fromRef := defkit.NewWorkflowStep("from-ref").
		Template(func(tpl *defkit.WorkflowStepTemplate) {
			tpl.Set("deduped", defkit.From(defkit.Reference("volumesList")).Dedupe("name"))
		}).ToCue()

	// collectionOpToCUE with Filter and Map threaded through the dedupe.
	env := defkit.Array("env").WithFields(defkit.String("name"), defkit.Bool("required").Default(false)).Optional()
	filterMap := defkit.NewComponent("filter-map").
		Workload("apps/v1", "Deployment").
		Params(env).
		Template(func(tpl *defkit.Template) {
			chain := defkit.From(env).
				Filter(defkit.FieldEquals("required", true)).
				Map(defkit.FieldMap{"secretName": defkit.FieldRef("name")}).
				Dedupe("name")
			tpl.Output(defkit.NewResource("apps/v1", "Deployment").
				SetIf(env.IsSet(), "spec.template.spec.containers[0].envFrom", chain))
		}).ToCue()

	// writeCollectionOpHelper: a named helper built with Dedupe.
	var helperCue string
	{
		c := defkit.NewComponent("helper").
			Workload("apps/v1", "Deployment").
			Template(func(tpl *defkit.Template) {
				h := tpl.Helper("uniq").From(defkit.Reference("volumesList")).Dedupe("name").Build()
				tpl.Output(defkit.NewResource("apps/v1", "Deployment").Set("spec.x", h))
			})
		helperCue = c.ToCue()
	}

	// writeDedupeHelper: DedupeHelper(...).ByKey(...).
	dedupeHelper := defkit.NewComponent("dedupe-helper").
		Workload("apps/v1", "Deployment").
		Template(func(tpl *defkit.Template) {
			tpl.DedupeHelper("uniqueVolumes", defkit.Reference("volumesList")).ByKey("name").Build()
			tpl.Output(defkit.NewResource("apps/v1", "Deployment").Set("spec.x", defkit.Reference("uniqueVolumes")))
		}).ToCue()

	return []dedupeCase{
		{name: "From.Dedupe", cue: fromRef, input: templateList, path: "template.deduped", want: plain},
		{
			name: "From.Filter.Map.Dedupe", cue: filterMap,
			input: func(cue string, items []map[string]any) string {
				return cue + "\ntemplate: parameter: env: " + mustJSON(t, items) + "\n"
			},
			path: "template.output.spec.template.spec.containers[0].envFrom",
			want: func(items []map[string]any) []map[string]any {
				return keepFirst(items, "name",
					func(it map[string]any) bool { return it["required"] == true },
					func(it map[string]any) map[string]any { return map[string]any{"secretName": it["name"]} })
			},
		},
		{name: "Helper.Dedupe", cue: helperCue, input: templateList, path: "template.uniq", want: plain},
		{name: "DedupeHelper", cue: dedupeHelper, input: templateList, path: "template.uniqueVolumes", want: plain},
	}
}

func renderDedupe(t *testing.T, version cuecontext.EvalVersion, src, path string) (string, error) {
	t.Helper()
	v := cuecontext.New(cuecontext.EvaluatorVersion(version)).CompileString(src)
	out := v.LookupPath(cue.ParsePath(path))
	if err := out.Err(); err != nil {
		return "", err
	}
	b, err := out.MarshalJSON()
	return string(b), err
}

func randomDedupeItems(r *rand.Rand, n int, names []string) []map[string]any {
	out := make([]map[string]any, n)
	for i := range out {
		out[i] = map[string]any{"name": names[r.Intn(len(names))], "required": r.Intn(2) == 0, "pos": i}
	}
	return out
}

// No dedupe defkit emits compares every pair of items.
func TestDedupeIsNotAllPairs(t *testing.T) {
	for _, c := range dedupeCases(t) {
		require.NotContains(t, c.cue, "vj in", "%s renders an all-pairs dedupe:\n%s", c.name, c.cue)
		require.NotContains(t, c.cue, "_ignore", "%s renders an all-pairs dedupe:\n%s", c.name, c.cue)
	}
}

// Every dedupe keeps the first item of each key, in order, after the filter and before the map,
// as the all-pairs form did.
func TestDedupeKeepsFirstOfEachKey(t *testing.T) {
	r := rand.New(rand.NewSource(30))
	names := []string{"data", "cache", "logs", "0", "_hidden", "#def", "a.b", "with space", "x"}
	inputs := [][]map[string]any{{}, {{"name": "only", "required": true, "pos": 0}}}
	for i := 0; i < 30; i++ {
		inputs = append(inputs, randomDedupeItems(r, r.Intn(25), names))
	}
	for _, c := range dedupeCases(t) {
		for evalName, version := range dedupeEvaluators {
			t.Run(c.name+"/"+evalName, func(t *testing.T) {
				for _, in := range inputs {
					got, err := renderDedupe(t, version, c.input(c.cue, in), c.path)
					require.NoError(t, err, "input %s\n%s", mustJSON(t, in), c.cue)
					want := mustJSON(t, c.want(in))
					require.JSONEq(t, want, got, "input %s", mustJSON(t, in))
				}
			})
		}
	}
}

// Keys of different types stay apart, as they did with ==: the number 1 and the string "1" are
// two keys, and so are true and "true".
func TestDedupeKeepsKeysOfDifferentTypesApart(t *testing.T) {
	in := []map[string]any{
		{"name": 1, "required": true, "pos": 0}, {"name": "1", "required": true, "pos": 1},
		{"name": 1, "required": true, "pos": 2}, {"name": true, "required": true, "pos": 3},
		{"name": "true", "required": true, "pos": 4}, {"name": "1", "required": true, "pos": 5},
	}
	for _, c := range dedupeCases(t) {
		if c.name == "From.Filter.Map.Dedupe" {
			continue // its parameter declares name a string
		}
		for evalName, version := range dedupeEvaluators {
			t.Run(c.name+"/"+evalName, func(t *testing.T) {
				got, err := renderDedupe(t, version, c.input(c.cue, in), c.path)
				require.NoError(t, err)
				require.JSONEq(t, mustJSON(t, c.want(in)), got)
				require.Len(t, c.want(in), 4)
			})
		}
	}
}

// dedupeScaleOverran is set once a scale render has overrun its budget. CUE evaluation cannot be
// cancelled, so that render runs on in the background; later cases are skipped rather than
// stacked on it.
var dedupeScaleOverran atomic.Bool

// Every dedupe of tens of thousands of items finishes within the budget.
func TestDedupeScales(t *testing.T) {
	if testing.Short() {
		t.Skip("renders large lists")
	}
	r := rand.New(rand.NewSource(30))
	names := make([]string, dedupeScaleEntries/2)
	for i := range names {
		names[i] = fmt.Sprintf("v%d", i)
	}
	items := randomDedupeItems(r, dedupeScaleEntries, names)
	for _, c := range dedupeCases(t) {
		src := c.input(c.cue, items)
		for evalName, version := range dedupeEvaluators {
			t.Run(c.name+"/"+evalName, func(t *testing.T) {
				if dedupeScaleOverran.Load() {
					t.Skip("an earlier scale render overran its budget and may still be running")
				}
				done := make(chan error, 1)
				start := time.Now()
				go func() {
					got, err := renderDedupe(t, version, src, c.path)
					if err == nil && !strings.HasPrefix(got, "[") {
						err = fmt.Errorf("not a list: %.100s", got)
					}
					done <- err
				}()
				select {
				case err := <-done:
					require.NoError(t, err)
					t.Logf("rendered %d items in %v", dedupeScaleEntries, time.Since(start))
				case <-time.After(dedupeScaleBudget):
					dedupeScaleOverran.Store(true)
					t.Fatalf("deduping %d items took longer than %v", dedupeScaleEntries, dedupeScaleBudget)
				}
			})
		}
	}
}
