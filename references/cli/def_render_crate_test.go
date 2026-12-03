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

package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/yaml"

	"github.com/oam-dev/kubevela/pkg/crate/naming"
)

const crateLabelTrait = `"label": {
	type:        "trait"
	description: "Adds a label to the component's workload."
	attributes: appliesToWorkloads: ["*"]
}
template: {
	patch: metadata: labels: "kit.example.com/label": parameter.value
	parameter: value: string
}
`

// writeCrate lays out crate kit with line v1alpha1 under root and returns the
// path of its label trait.
func writeCrate(t *testing.T, root string) string {
	t.Helper()
	files := map[string]string{
		"_crate.cue":                         "crate:   \"kit\"\nversion: \"1.0.0\"\n",
		"v1alpha1/_version.cue":              "apiVersion: \"v1alpha1\"\n",
		"v1alpha1/definitions/label.cue":     crateLabelTrait,
		"v1alpha1/definitions/unrelated.cue": strings.ReplaceAll(crateLabelTrait, `"label"`, `"other"`),
	}
	for rel, content := range files {
		p := filepath.Join(root, rel)
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
		require.NoError(t, os.WriteFile(p, []byte(content), 0o600))
	}
	return filepath.Join(root, "v1alpha1", "definitions", "label.cue")
}

func renderDefinitionFile(t *testing.T, file string) *unstructured.Unstructured {
	t.Helper()
	cmd := NewDefinitionRenderCommand(initArgs())
	initCommand(cmd)
	out := &bytes.Buffer{}
	cmd.SetOut(out)
	cmd.SetArgs([]string{file})
	require.NoError(t, cmd.Execute())
	_, body, _ := strings.Cut(out.String(), "---\n")
	obj := &unstructured.Unstructured{}
	require.NoError(t, yaml.Unmarshal([]byte(body), &obj.Object), out.String())
	return obj
}

// A definition in a crate renders as the crate installs it: under its derived
// name, carrying the crate identity, whether the crate sits in an addon's
// crates/ folder or stands alone.
func TestDefinitionRenderStampsACrateDefinition(t *testing.T) {
	for name, root := range map[string]string{
		"addon crate":      filepath.Join(t.TempDir(), "my-addon", "crates", "kit"),
		"crate on its own": filepath.Join(t.TempDir(), "kit"),
	} {
		t.Run(name, func(t *testing.T) {
			obj := renderDefinitionFile(t, writeCrate(t, root))
			assert.Equal(t, "TraitDefinition", obj.GetKind())
			assert.Equal(t, naming.DefinitionName("kit", "v1alpha1", "label"), obj.GetName())
			for k, v := range naming.IdentityLabels("kit", "v1alpha1", "label") {
				assert.Equal(t, v, obj.GetLabels()[k], k)
			}
			assert.Equal(t, naming.FullName("kit", "v1alpha1", "label"), obj.GetAnnotations()[naming.AnnoFullNameKey])
			crate, _, _ := unstructured.NestedString(obj.Object, "spec", "crate")
			apiVersion, _, _ := unstructured.NestedString(obj.Object, "spec", "apiVersion")
			assert.Equal(t, "kit", crate)
			assert.Equal(t, "v1alpha1", apiVersion)
		})
	}
}

// A definition file outside any crate renders under its own name, as before.
func TestDefinitionRenderLeavesADefinitionOutsideACrate(t *testing.T) {
	file := filepath.Join(t.TempDir(), "label.cue")
	require.NoError(t, os.WriteFile(file, []byte(crateLabelTrait), 0o600))
	obj := renderDefinitionFile(t, file)
	assert.Equal(t, "label", obj.GetName())
	assert.NotContains(t, obj.GetLabels(), naming.LabelCrateKey)
}

const crateLabelTraitYAML = `apiVersion: core.oam.dev/v1beta1
kind: TraitDefinition
metadata:
  name: label
spec:
  appliesToWorkloads: ["*"]
  schematic:
    cue:
      template: |
        patch: metadata: labels: "kit.example.com/label": parameter.value
        parameter: value: string
`

// A YAML definition in a crate renders as the crate installs it, as a CUE one does.
func TestDefinitionRenderStampsACrateYAMLDefinition(t *testing.T) {
	root := filepath.Join(t.TempDir(), "kit")
	writeCrate(t, root)
	file := filepath.Join(root, "v1alpha1", "definitions", "label.yaml")
	require.NoError(t, os.Remove(filepath.Join(root, "v1alpha1", "definitions", "label.cue")))
	require.NoError(t, os.WriteFile(file, []byte(crateLabelTraitYAML), 0o600))

	obj := renderDefinitionFile(t, file)
	assert.Equal(t, "TraitDefinition", obj.GetKind())
	assert.Equal(t, naming.DefinitionName("kit", "v1alpha1", "label"), obj.GetName())
	crate, _, _ := unstructured.NestedString(obj.Object, "spec", "crate")
	assert.Equal(t, "kit", crate)
}

// A YAML definition outside a crate is already what installs, so there is
// nothing to render.
func TestDefinitionRenderRefusesAYAMLDefinitionOutsideACrate(t *testing.T) {
	file := filepath.Join(t.TempDir(), "label.yaml")
	require.NoError(t, os.WriteFile(file, []byte(crateLabelTraitYAML), 0o600))
	cmd := NewDefinitionRenderCommand(initArgs())
	initCommand(cmd)
	stderr := &bytes.Buffer{}
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetErr(stderr)
	cmd.SetArgs([]string{file})
	require.Error(t, cmd.Execute())
	assert.Contains(t, stderr.String(), "is not in a crate: a YAML definition outside a crate is already what installs")
}
