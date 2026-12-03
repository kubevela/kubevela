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

package definition

import (
	"testing"

	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/oam-dev/kubevela/pkg/oam"
)

// A definition's lifecycle labels survive a round trip through CUE.
func TestLifecycleLabelsRoundTrip(t *testing.T) {
	def := &Definition{Unstructured: unstructured.Unstructured{}}
	def.SetGVK("TraitDefinition")
	def.SetName("pvc")
	def.SetLabels(map[string]string{
		oam.LabelDefinitionDeprecated:            "true",
		oam.LabelDefinitionPermitDeprecatedUsage: "true",
		oam.LabelDefinitionRetired:               "false",
		"app.oam.dev/name":                       "addon-x",
	})
	def.Object["spec"] = GetDefinitionDefaultSpec("TraitDefinition")
	_ = unstructured.SetNestedField(def.Object, "patch: {}\nparameter: {}\n", "spec", "schematic", "cue", "template")
	src, err := def.ToCUEString()
	require.NoError(t, err)

	back := &Definition{Unstructured: unstructured.Unstructured{}}
	require.NoError(t, back.FromCUEString(src, nil))
	require.Equal(t, map[string]string{
		oam.LabelDefinitionDeprecated:            "true",
		oam.LabelDefinitionPermitDeprecatedUsage: "true",
		oam.LabelDefinitionRetired:               "false",
	}, back.GetLabels())
}
