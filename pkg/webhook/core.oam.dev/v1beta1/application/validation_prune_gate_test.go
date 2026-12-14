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
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/cue/definition"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/utils/subproc"
)

// A validation that typed nothing hands its rendered resources on unpruned,
// where it used to prune each one. That changes what a trait reading a
// defaulted field sees, so it must not change whether any Application is
// admitted, or with which errors. These Applications are the shipped
// component and trait definitions' documented examples, rendered against the
// shipped definitions both ways.
func TestPruneGateKeepsAdmissionOfTheShippedExamples(t *testing.T) {
	prev := subproc.SetEnabled(false)
	t.Cleanup(func() { subproc.SetEnabled(prev) })

	var objs []client.Object
	shipped := map[string]bool{}
	files, err := filepath.Glob("../../../../../charts/vela-core/definitions/*.yaml")
	require.NoError(t, err)
	for _, f := range files {
		raw, err := os.ReadFile(f)
		require.NoError(t, err)
		src := strings.ReplaceAll(string(raw), `'{{ include "systemDefinitionNamespace" . }}'`, oam.SystemDefinitionNamespace)
		var head struct {
			Kind     string `json:"kind"`
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
		}
		require.NoError(t, yaml.Unmarshal([]byte(src), &head), f)
		var obj client.Object
		switch head.Kind {
		case "ComponentDefinition":
			obj = &v1beta1.ComponentDefinition{}
		case "TraitDefinition":
			obj = &v1beta1.TraitDefinition{}
		default:
			continue
		}
		require.NoError(t, yaml.Unmarshal([]byte(src), obj), f)
		objs = append(objs, obj)
		shipped[head.Metadata.Name] = true
	}
	h := ctxHandler(objs...)

	block := regexp.MustCompile("(?s)```yaml\n(.*?)```")
	var examples, refused []string
	for _, kind := range []string{"component", "trait"} {
		docs, err := filepath.Glob("../../../../../references/docgen/def-doc/" + kind + "/*.eg.md")
		require.NoError(t, err)
		for _, doc := range docs {
			raw, err := os.ReadFile(doc)
			require.NoError(t, err)
			for i, m := range block.FindAllStringSubmatch(string(raw), -1) {
				for j, part := range strings.Split(m[1], "\n---") {
					app := &v1beta1.Application{}
					if yaml.Unmarshal([]byte(part), app) != nil || app.Kind != "Application" || !usesOnly(app, shipped) {
						continue
					}
					app.Namespace = tenantNS
					name := filepath.Base(doc) + "/" + app.Name
					examples = append(examples, name)
					t.Run(name, func(t *testing.T) {
						gated := componentErrors(h, app.DeepCopy())
						restore := definition.ForcePruneForTest()
						pruned := componentErrors(h, app.DeepCopy())
						restore()
						require.Equal(t, pruned, gated, "block %d part %d: admission differs with every resource pruned", i, j)
						if gated != "" {
							refused = append(refused, name+": "+gated)
						}
					})
				}
			}
		}
	}
	// Enough of them to mean something, and mostly admitted, so that what is
	// compared is the render, not an early refusal.
	require.GreaterOrEqual(t, len(examples), 30, "examples found: %v", examples)
	t.Logf("%d examples, %d refused both ways:\n%s", len(examples), len(refused), strings.Join(refused, "\n"))
	require.Less(t, len(refused), len(examples)/4)
}

func TestPruneGateUnderChartCUEExperiment(t *testing.T) {
	runTestsUnderChartCUEExperiment(t, []string{"TestPruneGateKeepsAdmissionOfTheShippedExamples"})
}

// usesOnly reports whether every component and trait of app has a shipped
// definition.
func usesOnly(app *v1beta1.Application, shipped map[string]bool) bool {
	if len(app.Spec.Components) == 0 {
		return false
	}
	for _, c := range app.Spec.Components {
		if !shipped[c.Type] {
			return false
		}
		for _, tr := range c.Traits {
			if !shipped[tr.Type] {
				return false
			}
		}
	}
	return true
}
