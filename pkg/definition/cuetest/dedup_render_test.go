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
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"testing"

	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/format"
	"cuelang.org/go/cue/parser"
	"github.com/stretchr/testify/require"
)

// The workload templates differ from their versions before the keyed volume dedup only in
// deDupVolumesArray. TestVolumeDedupMatchesOldTemplate compares that field alone; these render
// each whole template, old and current, and compare the workload it outputs.

// renderContext is the context a component template reads when rendered on its own.
const renderContext = `context: {
	name:      "comp"
	appName:   "app"
	namespace: "default"
	revision:  "comp-v1"
	clusterVersion: {major: 1, minor: 28}
}
`

var workloadTemplates = []string{"webservice", "worker", "statefulset", "daemon", "cron-task"}

// oldWorkloadTemplate is the shipped template with its keyed dedup replaced by the all-pairs
// deDupVolumesArray it carried before (testdata/dedup/deDupVolumesArray.old.cue).
func oldWorkloadTemplate(t *testing.T, shipped []byte) string {
	t.Helper()
	oldDedup, err := parser.ParseFile("testdata/dedup/deDupVolumesArray.old.cue", nil, parser.ParseComments)
	require.NoError(t, err)
	oldField := oldDedup.Decls[0].(*ast.Field)

	f, err := parser.ParseFile("shipped.cue", shipped, parser.ParseComments)
	require.NoError(t, err)
	replaced := false
	for _, decl := range f.Decls {
		field, ok := decl.(*ast.Field)
		if !ok || labelName(field.Label) != "template" {
			continue
		}
		body := field.Value.(*ast.StructLit)
		var elts []ast.Decl
		for _, elt := range body.Elts {
			if inner, ok := elt.(*ast.Field); ok {
				switch labelName(inner.Label) {
				case "_volumesAtByName":
					continue
				case "deDupVolumesArray":
					elt, replaced = oldField, true
				}
			}
			elts = append(elts, elt)
		}
		body.Elts = elts
	}
	require.True(t, replaced, "the shipped template has a deDupVolumesArray")
	out, err := format.Node(f)
	require.NoError(t, err)
	return string(out)
}

// randomVolumeMounts is a parameter's volumeMounts: a mix of every type, names repeated within
// and across types, and empty lists. nil leaves volumeMounts out; an empty map is `{}`.
func randomVolumeMounts(r *rand.Rand) map[string]any {
	switch r.Intn(8) {
	case 0:
		return nil
	case 1:
		return map[string]any{}
	}
	names := []string{"data", "cache", "logs", "x", "0"}
	entry := func(kind string, i int) map[string]any {
		e := map[string]any{"name": names[r.Intn(len(names))], "mountPath": fmt.Sprintf("/%s/%d", kind, i)}
		if r.Intn(3) == 0 {
			e["subPath"] = fmt.Sprintf("sub%d", i)
		}
		switch kind {
		case "pvc":
			e["claimName"] = fmt.Sprintf("claim%d", i)
		case "configMap":
			e["cmName"] = fmt.Sprintf("cm%d", i)
			if r.Intn(2) == 0 {
				e["items"] = []any{map[string]any{"key": "k", "path": "p"}}
			}
		case "secret":
			e["secretName"] = fmt.Sprintf("secret%d", i)
		case "emptyDir":
			if r.Intn(2) == 0 {
				e["medium"] = "Memory"
			}
		case "hostPath":
			e["path"] = fmt.Sprintf("/host/%d", i)
		}
		return e
	}
	out := map[string]any{}
	for _, kind := range []string{"pvc", "configMap", "secret", "emptyDir", "hostPath"} {
		switch r.Intn(4) {
		case 0:
			// absent
		case 1:
			out[kind] = []any{}
		default:
			list := []any{}
			for i := r.Intn(4); i >= 0; i-- {
				list = append(list, entry(kind, len(list)))
			}
			out[kind] = list
		}
	}
	return out
}

func workloadParameter(t *testing.T, definition string, mounts map[string]any) string {
	t.Helper()
	p := map[string]any{"image": "nginx:1.27"}
	if definition == "cron-task" {
		p["schedule"] = "*/5 * * * *"
	}
	if mounts != nil {
		p["volumeMounts"] = mounts
	}
	return "template: parameter: " + toJSON(t, p) + "\n"
}

// Each workload template renders the same workload as before the keyed dedup for random
// volumeMounts, under both evaluators.
func TestWorkloadTemplatesRenderAsBeforeTheKeyedDedup(t *testing.T) {
	r := rand.New(rand.NewSource(40))
	mixes := make([]map[string]any, 40)
	for i := range mixes {
		mixes[i] = randomVolumeMounts(r)
	}
	for _, def := range workloadTemplates {
		shipped, err := os.ReadFile(filepath.Join(shippedDefinitions, "component", def+".cue")) //nolint:gosec // a shipped definition
		require.NoError(t, err)
		old := oldWorkloadTemplate(t, shipped)
		for evalName, version := range evaluators {
			t.Run(def+"/"+evalName, func(t *testing.T) {
				deduped := 0
				for _, mounts := range mixes {
					in := renderContext + workloadParameter(t, def, mounts)
					want, err := evalJSON(t, version, old+in, "template.output")
					require.NoError(t, err, "old template, volumeMounts %v", mounts)
					got, err := evalJSON(t, version, string(shipped)+in, "template.output")
					require.NoError(t, err, "shipped template, volumeMounts %v", mounts)
					require.Equal(t, want, got, "volumeMounts %v", mounts)
					all, err := evalJSON(t, version, string(shipped)+in, "template.volumesList")
					require.NoError(t, err)
					kept, err := evalJSON(t, version, string(shipped)+in, "template.deDupVolumesArray")
					require.NoError(t, err)
					if all != kept {
						deduped++
						require.Contains(t, got, `"volumes":`, "the workload mounts the volumes")
					}
				}
				require.Greater(t, deduped, 0, "some mixes have duplicate volume names")
			})
		}
	}
}

// One IP's hostnames given twice in the trait's parameter merge into one alias, each hostname
// once, in the order they first appear.
func TestHostaliasMergesHostnamesOfOneIP(t *testing.T) {
	shipped := filepath.Join(shippedDefinitions, "trait/hostalias.cue")
	params := []hostAlias{{IP: "10.0.0.1", Hostnames: []string{"x", "y"}}, {IP: "10.0.0.1", Hostnames: []string{"z", "x"}}}
	want := `{"spec":{"template":{"spec":{"hostAliases":[{"ip":"10.0.0.1","hostnames":["x","y","z"]}]}}}}`
	for evalName, version := range evaluators {
		t.Run(evalName, func(t *testing.T) {
			for _, file := range []string{shipped, "testdata/dedup/hostalias.old.cue"} {
				got, err := evalJSON(t, version, hostaliasSource(t, file, nil, params), "template.patch")
				require.NoError(t, err, file)
				require.JSONEq(t, want, got, file)
			}
		})
	}
}
