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
	"testing"

	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/definition/inherit"
)

// patches reports whether tmpl patches anything.
func patches(tmpl string) bool {
	patch, patchOutputs := templatePatchTargets(tmpl)
	return patch || patchOutputs
}

// A trait patches the component's objects only through its top-level patch or patchOutputs
// field; the word in a comment, a string or another field's name is not a patch. A template
// that does not parse counts as patching, which errs on the strict side.
func TestTemplatePatches(t *testing.T) {
	require.True(t, patches(`patch: metadata: labels: a: "b"`))
	require.True(t, patches(`patchOutputs: svc: metadata: labels: a: "b"`))
	require.True(t, patches(`// +patchStrategy=retainKeys
patch: spec: {}`))
	require.False(t, patches(`// we never patch anything
outputs: cm: {apiVersion: "v1", kind: "ConfigMap", metadata: name: "dispatch-patcher"}`))
	require.False(t, patches(`parameter: {patchLevel: int}`))
	require.True(t, patches(`patch: {`), "unparseable")
}

// patch reaches the workload and patchOutputs the outputs; a template that cannot be decided
// reaches both.
func TestTemplatePatchTargets(t *testing.T) {
	patch, patchOutputs := templatePatchTargets(`patch: metadata: labels: a: "b"`)
	require.Equal(t, []bool{true, false}, []bool{patch, patchOutputs})
	patch, patchOutputs = templatePatchTargets(`patchOutputs: svc: metadata: labels: a: "b"`)
	require.Equal(t, []bool{false, true}, []bool{patch, patchOutputs})
	patch, patchOutputs = templatePatchTargets(`{patch: {}}`)
	require.Equal(t, []bool{true, true}, []bool{patch, patchOutputs})
	patch, patchOutputs = templatePatchTargets(`patch: {`)
	require.Equal(t, []bool{true, true}, []bool{patch, patchOutputs})
}

// A field whose label is decided at evaluation, an embedding or a comprehension can produce
// patch or patchOutputs without naming them, so each counts as patching. A comment or a
// string that mentions patch still does not.
func TestTemplatePatchesUndecidable(t *testing.T) {
	require.True(t, patches(`"patch": metadata: labels: a: "b"`), "quoted label")
	require.True(t, patches(`x: "patch"
"\(x)": metadata: labels: a: "b"`), "interpolated label")
	require.True(t, patches(`(x): metadata: labels: a: "b"
x: "patch"`), "computed label")
	require.True(t, patches(`{patch: metadata: labels: a: "b"}`), "embedded struct")
	require.True(t, patches(`parameter: {on: bool}
if parameter.on {patch: metadata: labels: a: "b"}`), "if clause")
	require.True(t, patches(`for k, v in {patch: {}} {(k): v}`), "for clause")
	require.False(t, patches(`// patch: metadata: labels: a: "b"
note: "patch"`))
}

// A trait inherits patch and patchOutputs from the definitions it extends, so a parent that
// patches makes the trait a patcher of what the parent reaches.
func TestInheritedPatchMakesATraitAPatcher(t *testing.T) {
	trait := func(parent string) *Trait {
		return &Trait{Name: "labels", Template: `parameter: {}`, FullTemplate: &Template{
			TraitDefinition: &v1beta1.TraitDefinition{ObjectMeta: metav1.ObjectMeta{Name: "labels", Namespace: "team-a"}},
			Ancestors:       []inherit.Level{{Name: "base-labels", Template: parent}},
		}}
	}
	comp := &Component{Traits: []*Trait{trait(`patch: metadata: labels: a: "b"`)}}
	require.Len(t, comp.patchers(true, nil), 1, "the parent's patch reaches the workload")
	require.Empty(t, comp.patchers(false, nil))

	comp = &Component{Traits: []*Trait{trait(`patchOutputs: svc: metadata: labels: a: "b"`)}}
	require.Empty(t, comp.patchers(true, nil))
	require.Len(t, comp.patchers(false, nil), 1, "the parent's patchOutputs reaches the outputs")
}
