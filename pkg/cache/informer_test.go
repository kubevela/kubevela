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

package cache

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
)

func compDef(template string) *v1beta1.ComponentDefinition {
	return &v1beta1.ComponentDefinition{
		ObjectMeta: metav1.ObjectMeta{Name: "webservice", Namespace: "vela-system"},
		Spec: v1beta1.ComponentDefinitionSpec{
			Schematic: &common.Schematic{CUE: &common.CUE{Template: template}},
		},
	}
}

// decoded returns an independent copy of obj, as a separate informer event would carry it.
func decoded(t *testing.T, obj *v1beta1.ComponentDefinition) *v1beta1.ComponentDefinition {
	raw, err := json.Marshal(obj)
	require.NoError(t, err)
	out := &v1beta1.ComponentDefinition{}
	require.NoError(t, json.Unmarshal(raw, out))
	return out
}

func appRev(namespace string, def *v1beta1.ComponentDefinition) *v1beta1.ApplicationRevision {
	return &v1beta1.ApplicationRevision{
		ObjectMeta: metav1.ObjectMeta{Name: "app-v1", Namespace: namespace},
		Spec: v1beta1.ApplicationRevisionSpec{
			ApplicationRevisionCompressibleFields: v1beta1.ApplicationRevisionCompressibleFields{
				ComponentDefinitions: map[string]*v1beta1.ComponentDefinition{"webservice": def},
			},
		},
	}
}

func TestContentHash(t *testing.T) {
	def := compDef("output: {kind: \"Deployment\"}")
	key, err := contentHash(def)
	require.NoError(t, err)
	require.Len(t, key, 64)

	same, err := contentHash(decoded(t, def))
	require.NoError(t, err)
	require.Equal(t, key, same, "identical content shares a key")

	for name, change := range map[string]func(*v1beta1.ComponentDefinition){
		"template":  func(d *v1beta1.ComponentDefinition) { d.Spec.Schematic.CUE.Template = "output: {kind: \"Pod\"}" },
		"namespace": func(d *v1beta1.ComponentDefinition) { d.Namespace = "team-a" },
		"label":     func(d *v1beta1.ComponentDefinition) { d.Labels = map[string]string{"k": "v"} },
	} {
		t.Run(name, func(t *testing.T) {
			other := decoded(t, def)
			change(other)
			got, err := contentHash(other)
			require.NoError(t, err)
			require.NotEqual(t, key, got)
		})
	}
}

func TestRemapRevisionKeepsEachNamespaceTemplate(t *testing.T) {
	platform, other := compDef("output: {kind: \"Deployment\"}"), compDef("output: {kind: \"Pod\"}")
	for name, order := range map[string][2]string{
		"platform first": {"team-b", "team-a"},
		"other first":    {"team-a", "team-b"},
	} {
		t.Run(name, func(t *testing.T) {
			c := NewDefinitionCache()
			revs := map[string]*v1beta1.ApplicationRevision{
				"team-a": appRev("team-a", decoded(t, other)),
				"team-b": appRev("team-b", decoded(t, platform)),
			}
			for _, ns := range order {
				c.RemapRevision(revs[ns])
			}
			require.Equal(t, other.Spec.Schematic.CUE.Template,
				revs["team-a"].Spec.ComponentDefinitions["webservice"].Spec.Schematic.CUE.Template)
			require.Equal(t, platform.Spec.Schematic.CUE.Template,
				revs["team-b"].Spec.ComponentDefinitions["webservice"].Spec.Schematic.CUE.Template)
			require.Equal(t, 2, c.ComponentDefinitionCache.Size())
		})
	}
}

func TestRemapRevisionSharesIdenticalDefinitionsAcrossNamespaces(t *testing.T) {
	c := NewDefinitionCache()
	def := compDef("output: {kind: \"Deployment\"}")
	a, b := appRev("team-a", decoded(t, def)), appRev("team-b", decoded(t, def))
	c.RemapRevision(a)
	c.RemapRevision(b)
	require.Same(t, a.Spec.ComponentDefinitions["webservice"], b.Spec.ComponentDefinitions["webservice"])
	require.Equal(t, 1, c.ComponentDefinitionCache.Size())

	c.UnmapRevision(a)
	require.Equal(t, 1, c.ComponentDefinitionCache.Size())
	c.UnmapRevision(b)
	require.Equal(t, 0, c.ComponentDefinitionCache.Size())
}

func TestRemapRevisionKeysByContentDigest(t *testing.T) {
	c := NewDefinitionCache()
	def := compDef("output: {kind: \"Deployment\"}")
	c.RemapRevision(appRev("team-a", def))
	key, err := contentHash(def)
	require.NoError(t, err)
	require.Same(t, def, c.ComponentDefinitionCache.Get(key))
}

func TestObjectCacheAddKeepsDifferentContentUnderOneKey(t *testing.T) {
	platform, other := compDef("output: {kind: \"Deployment\"}"), compDef("output: {kind: \"Pod\"}")
	for name, order := range map[string][2]*v1beta1.ComponentDefinition{
		"platform first": {platform, other},
		"other first":    {other, platform},
	} {
		t.Run(name, func(t *testing.T) {
			// Every object gets one key, as a collision in the key function would give.
			c := NewObjectCache[v1beta1.ComponentDefinition]()
			c.hash = func(interface{}) (string, error) { return "same", nil }
			first, second := decoded(t, order[0]), decoded(t, order[1])
			m := map[string]*v1beta1.ComponentDefinition{"webservice": first}
			c.Remap(m, "team-a/rev")
			require.Same(t, first, m["webservice"])

			m = map[string]*v1beta1.ComponentDefinition{"webservice": second}
			c.Remap(m, "team-b/rev")
			require.Same(t, second, m["webservice"], "a different object keeps its own content")

			c.Unmap(m, "team-b/rev")
			require.Same(t, first, c.Get("same"), "unmapping the unshared object leaves the entry")
		})
	}
}
