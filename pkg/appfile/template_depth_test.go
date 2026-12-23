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
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/yaml"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/cue/nesting"
)

// revisionHolding is a revision of the given name with one component definition.
func revisionHolding(name, template string) *v1beta1.ApplicationRevision {
	rev := &v1beta1.ApplicationRevision{ObjectMeta: metav1.ObjectMeta{Name: name, UID: "uid", ResourceVersion: "1"}}
	def := &v1beta1.ComponentDefinition{ObjectMeta: metav1.ObjectMeta{Name: "web"}}
	def.Spec.Schematic = &common.Schematic{CUE: &common.CUE{Template: template}}
	rev.Spec.ComponentDefinitions = map[string]*v1beta1.ComponentDefinition{"web": def}
	return rev
}

func TestDepthCheckedReadsEachDefinitionOnce(t *testing.T) {
	read := 0
	c := newDepthChecked(2, func(raw []byte) error {
		read++
		if strings.Contains(string(raw), "deep") {
			return fmt.Errorf("too deep")
		}
		return nil
	})
	for _, step := range []struct {
		raw  string
		read int
		ok   bool
	}{
		{"a", 1, true}, {"a", 1, true}, // the same content is not read again
		{"deep", 2, false}, {"deep", 3, false}, // a refusal is never kept
		{"b", 4, true}, {"a", 4, true}, // room for two
		{"c", 5, true}, {"b", 6, true}, // the least recently used went
	} {
		require.Equal(t, step.ok, c.check([]byte(step.raw)) == nil, step.raw)
		require.Equal(t, step.read, read, step.raw)
	}
}

// A revision is edited by its namespace's users, and one built in memory can take
// the resourceVersion of a stored one, so neither says the content was checked.
func TestRevisionDefinitionDepthFollowsTheContent(t *testing.T) {
	deep := "x: " + strings.Repeat("[", nesting.MaxDepth+1)
	require.NoError(t, revisionDefinitionDepth("web", types.TypeComponentDefinition, revisionHolding("app-v1", "parameter: {}")))
	for i := 0; i < 2; i++ {
		err := revisionDefinitionDepth("web", types.TypeComponentDefinition, revisionHolding("app-v1", deep))
		require.ErrorContains(t, err, "definition [web] in app revision app-v1")
	}
	require.ErrorContains(t, revisionDefinitionDepth("web", types.TypeComponentDefinition, revisionHolding("app-v2", deep)), "app revision app-v2")
	require.NoError(t, revisionDefinitionDepth("web", types.TypeComponentDefinition, revisionHolding("app-v1", "parameter: {}")))
}

func TestRevisionDefinitionDepthConcurrently(t *testing.T) {
	deep := "x: " + strings.Repeat("[", nesting.MaxDepth+1)
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				if err := revisionDefinitionDepth("web", types.TypeComponentDefinition, revisionHolding("ok", fmt.Sprintf("n: %d", j))); err != nil {
					t.Error(err)
				}
				if err := revisionDefinitionDepth("web", types.TypeComponentDefinition, revisionHolding("deep", deep)); err == nil {
					t.Error("a definition over the limit passed")
				}
			}
		}()
	}
	wg.Wait()
}

func BenchmarkRevisionDefinitionDepth(b *testing.B) {
	raw, err := os.ReadFile("../../charts/vela-core/definitions/webservice.yaml")
	require.NoError(b, err)
	def := &v1beta1.ComponentDefinition{}
	require.NoError(b, yaml.Unmarshal([]byte(strings.ReplaceAll(string(raw), `{{ include "systemDefinitionNamespace" . }}`, "vela-system")), def))
	rev := revisionHolding("app-v1", "")
	rev.Spec.ComponentDefinitions["web"] = def
	b.ReportAllocs()
	for b.Loop() {
		require.NoError(b, revisionDefinitionDepth("web", types.TypeComponentDefinition, rev))
	}
}
