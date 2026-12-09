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
)

// A trait patches the component's objects only through its top-level patch or patchOutputs
// field; the word in a comment, a string or another field's name is not a patch. A template
// that does not parse counts as patching, which errs on the strict side.
func TestTemplatePatches(t *testing.T) {
	require.True(t, templatePatches(`patch: metadata: labels: a: "b"`))
	require.True(t, templatePatches(`patchOutputs: svc: metadata: labels: a: "b"`))
	require.True(t, templatePatches(`// +patchStrategy=retainKeys
patch: spec: {}`))
	require.False(t, templatePatches(`// we never patch anything
outputs: cm: {apiVersion: "v1", kind: "ConfigMap", metadata: name: "dispatch-patcher"}`))
	require.False(t, templatePatches(`parameter: {patchLevel: int}`))
	require.True(t, templatePatches(`patch: {`), "unparseable")
}

// A field whose label is decided at evaluation, an embedding or a comprehension can produce
// patch or patchOutputs without naming them, so each counts as patching. A comment or a
// string that mentions patch still does not.
func TestTemplatePatchesUndecidable(t *testing.T) {
	require.True(t, templatePatches(`"patch": metadata: labels: a: "b"`), "quoted label")
	require.True(t, templatePatches(`x: "patch"
"\(x)": metadata: labels: a: "b"`), "interpolated label")
	require.True(t, templatePatches(`(x): metadata: labels: a: "b"
x: "patch"`), "computed label")
	require.True(t, templatePatches(`{patch: metadata: labels: a: "b"}`), "embedded struct")
	require.True(t, templatePatches(`parameter: {on: bool}
if parameter.on {patch: metadata: labels: a: "b"}`), "if clause")
	require.True(t, templatePatches(`for k, v in {patch: {}} {(k): v}`), "for clause")
	require.False(t, templatePatches(`// patch: metadata: labels: a: "b"
note: "patch"`))
}
