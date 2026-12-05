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

package cuetest

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/cuecontext"
	"cuelang.org/go/cue/format"
	"cuelang.org/go/cue/parser"
	"github.com/stretchr/testify/require"
)

// The built-in templates remove duplicate volumes by name from lists a tenant writes. They used
// to compare every pair of entries, which let one Application keep the controller and webhook
// busy for minutes. These tests render the rewritten templates against the old
// ones, under both CUE evaluators this CUE version has (the controller runs the default, evalv2),
// and render each with a large list under a time bound.

// shippedDefinitions is where the built-in definitions' CUE sources live.
const shippedDefinitions = "../../../vela-templates/definitions/internal"

// volumeDedupTemplates carry deDupVolumesArray, the volumes of volumesList with each name kept once.
var volumeDedupTemplates = []string{
	"component/webservice",
	"component/worker",
	"component/statefulset",
	"component/daemon",
	"component/cron-task",
	"trait/storage",
	"workflowstep/vela-cli",
}

var evaluators = map[string]cuecontext.EvalVersion{"evalv2": cuecontext.EvalV2, "evalv3": cuecontext.EvalV3}

// dedupScaleBudget bounds rendering one template with dedupScaleEntries entries. The old
// templates take hours at that size; the rewritten ones take seconds even on a loaded machine.
const (
	dedupScaleEntries = 20000
	dedupScaleBudget  = 2 * time.Minute
)

// volumeDedupSource is the part of a shipped template that removes duplicate volumes: the
// deDupVolumesArray field and the hidden _volumes fields it reads, evaluated on its own against
// a volumesList the test supplies. vela-cli is a workflow step whose template reads the
// cluster, so the whole template cannot be rendered offline.
func volumeDedupSource(t *testing.T, definition string) string {
	t.Helper()
	file := filepath.Join(shippedDefinitions, definition+".cue")
	f, err := parser.ParseFile(file, nil, parser.ParseComments)
	require.NoError(t, err)
	var parts []string
	for _, decl := range f.Decls {
		field, ok := decl.(*ast.Field)
		if !ok || labelName(field.Label) != "template" {
			continue
		}
		for _, elt := range field.Value.(*ast.StructLit).Elts {
			inner, ok := elt.(*ast.Field)
			if !ok {
				continue
			}
			if name := labelName(inner.Label); name == "deDupVolumesArray" || strings.HasPrefix(name, "_volumes") {
				b, err := format.Node(inner)
				require.NoError(t, err)
				parts = append(parts, string(b))
			}
		}
	}
	require.NotEmpty(t, parts, "%s has no deDupVolumesArray", file)
	return strings.Join(parts, "\n")
}

func labelName(l ast.Label) string {
	name, _, _ := ast.LabelName(l)
	return name
}

func evalJSON(t *testing.T, version cuecontext.EvalVersion, src, path string) (string, error) {
	t.Helper()
	v := cuecontext.New(cuecontext.EvaluatorVersion(version)).CompileString(src)
	out := v.LookupPath(cue.ParsePath(path))
	if err := out.Err(); err != nil {
		return "", err
	}
	b, err := out.MarshalJSON()
	return string(b), err
}

func toJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	require.NoError(t, err)
	return string(b)
}

// volumes builds n volumes whose names are drawn from names, each carrying its position so the
// test sees which entry of a name was kept.
func volumes(r *rand.Rand, n int, names []string) []map[string]any {
	out := make([]map[string]any, n)
	for i := range out {
		out[i] = map[string]any{"name": names[r.Intn(len(names))], "emptyDir": map[string]any{"medium": fmt.Sprintf("m%d", i)}}
	}
	return out
}

// Removing duplicate volumes keeps the first volume of each name, in order, exactly as the old
// all-pairs comprehension did.
func TestVolumeDedupMatchesOldTemplate(t *testing.T) {
	old, err := os.ReadFile("testdata/dedup/deDupVolumesArray.old.cue")
	require.NoError(t, err)
	r := rand.New(rand.NewSource(30))
	names := []string{"data", "cache", "logs", "0", "_hidden", "#def", "a.b", "with space", "x"}
	var inputs [][]map[string]any
	inputs = append(inputs, nil, []map[string]any{{"name": "only", "configMap": map[string]any{"name": "cm", "defaultMode": 420}}})
	for i := 0; i < 40; i++ {
		inputs = append(inputs, volumes(r, r.Intn(30), names))
	}
	for _, def := range volumeDedupTemplates {
		src := volumeDedupSource(t, def)
		for evalName, version := range evaluators {
			t.Run(def+"/"+evalName, func(t *testing.T) {
				for _, in := range inputs {
					list := "volumesList: " + toJSON(t, in) + "\n"
					if in == nil {
						list = "volumesList: []\n"
					}
					want, err := evalJSON(t, version, list+string(old), "deDupVolumesArray")
					require.NoError(t, err)
					got, err := evalJSON(t, version, list+src, "deDupVolumesArray")
					require.NoError(t, err)
					require.JSONEq(t, want, got, "input %s", list)
					require.Equal(t, want, got, "order differs for input %s", list)
				}
			})
		}
	}
}

// Removing duplicates from tens of thousands of volumes finishes within the budget.
func TestVolumeDedupScales(t *testing.T) {
	if testing.Short() {
		t.Skip("renders large lists")
	}
	r := rand.New(rand.NewSource(30))
	names := make([]string, dedupScaleEntries/2)
	for i := range names {
		names[i] = fmt.Sprintf("v%d", i)
	}
	in := volumes(r, dedupScaleEntries, names)
	distinct := map[any]bool{}
	for _, v := range in {
		distinct[v["name"]] = true
	}
	list := "volumesList: " + toJSON(t, in) + "\n"
	for _, def := range volumeDedupTemplates {
		src := volumeDedupSource(t, def)
		for evalName, version := range evaluators {
			t.Run(def+"/"+evalName, func(t *testing.T) {
				var got string
				withinBudget(t, func() error {
					var err error
					got, err = evalJSON(t, version, list+src, "deDupVolumesArray")
					return err
				})
				// One volume per distinct name comes back.
				var kept []map[string]any
				require.NoError(t, json.Unmarshal([]byte(got), &kept))
				require.Len(t, kept, len(distinct))
			})
		}
	}
}

// scaleRenderOverran is set once a render has overrun its budget. CUE evaluation cannot be
// cancelled, so that render runs on in the background; later scale cases are skipped rather
// than stacked on it.
var scaleRenderOverran atomic.Bool

// withinBudget runs render, failing the test if it errs or takes longer than dedupScaleBudget.
// A render that overruns is left to finish in the background (the test binary exits after), and
// every later withinBudget is skipped.
func withinBudget(t *testing.T, render func() error) {
	t.Helper()
	if scaleRenderOverran.Load() {
		t.Skip("an earlier scale render overran its budget and may still be running")
	}
	done := make(chan error, 1)
	start := time.Now()
	go func() { done <- render() }()
	select {
	case err := <-done:
		require.NoError(t, err)
		t.Logf("rendered %d entries in %v", dedupScaleEntries, time.Since(start))
	case <-time.After(dedupScaleBudget):
		scaleRenderOverran.Store(true)
		t.Fatalf("rendering %d entries took longer than %v", dedupScaleEntries, dedupScaleBudget)
	}
}
