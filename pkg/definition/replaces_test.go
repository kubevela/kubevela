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
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/oam-dev/kubevela/pkg/crate/naming"
)

const replacingCUE = `
inference: {
	type: "component"
	replaces: ["kserve-inference", "kserve/v1alpha1/inference"]
	attributes: {
		crate:      "kserve"
		apiVersion: "v1"
		workload: type: "autodetects.core.oam.dev"
	}
}
template: output: {}
`

func TestFromCUEStampsWhatADefinitionReplaces(t *testing.T) {
	def := &Definition{}
	require.NoError(t, def.FromCUEString(replacingCUE, nil))

	assert.Equal(t, "kserve-inference,kserve/v1alpha1/inference", def.GetAnnotations()[naming.AnnoReplacesKey])
	assert.Equal(t, "true", def.GetLabels()[naming.LabelReplacesPrefix+"kserve-inference"])
	assert.Equal(t, "true", def.GetLabels()[naming.ReplacesLabel("kserve/v1alpha1/inference")])

	got, err := naming.ReplacesOf(def.GetLabels(), def.GetAnnotations())
	require.NoError(t, err, "what FromCUE writes must pass the webhook's replaces check")
	assert.Equal(t, []string{"kserve-inference", "kserve/v1alpha1/inference"}, got)
}

func TestFromCUEHashesALongReplacedName(t *testing.T) {
	long := strings.Repeat("a", 70)
	def := &Definition{}
	require.NoError(t, def.FromCUEString(`
web: {
	type: "trait"
	replaces: ["`+long+`"]
	attributes: appliesToWorkloads: ["*"]
}
template: patch: {}
`, nil))
	key := naming.ReplacesLabel(long)
	assert.NotEqual(t, naming.LabelReplacesPrefix+long, key)
	assert.Equal(t, "true", def.GetLabels()[key])
	assert.Equal(t, long, def.GetAnnotations()[naming.AnnoReplacesKey])
}

func TestFromCUERefusesABadReplaces(t *testing.T) {
	cases := map[string]string{
		`replaces: ["web@v2"]`:                            `"web@v2" is pinned to a revision`,
		`replaces: "web"`:                                 "replaces must be a list of definition names",
		`replaces: ["a", "a"]`:                            `"a" is listed twice`,
		`labels: "replaces.definition.oam.dev/x": "true"`: "replaces.definition.oam.dev/x is derived from replaces",
		`annotations: "definition.oam.dev/replaces": "x"`: "definition.oam.dev/replaces is derived from replaces",
	}
	for block, want := range cases {
		t.Run(block, func(t *testing.T) {
			def := &Definition{}
			err := def.FromCUEString(`
web: {
	type: "trait"
	`+block+`
	attributes: appliesToWorkloads: ["*"]
}
template: patch: {}
`, nil)
			require.Error(t, err)
			assert.Contains(t, err.Error(), want)
		})
	}
}

func TestFromCUERefusesACrateDefinitionReplacingItsOwnReference(t *testing.T) {
	def := &Definition{}
	err := def.FromCUEString(strings.Replace(replacingCUE, `"kserve-inference", `, `"kserve/v1/inference", `, 1), nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "kserve/v1/inference replaces itself")
}

// A definition with no crate of its own may be a crate member, whose
// reference is <crate>/<line>/web, so its own key is a name it may replace.
func TestFromCUEAcceptsItsKeyWithoutACrate(t *testing.T) {
	def := &Definition{}
	require.NoError(t, def.FromCUEString(`
web: {
	type: "trait"
	replaces: ["web"]
	attributes: appliesToWorkloads: ["*"]
}
template: patch: {}
`, nil))
	assert.Equal(t, "web", def.GetAnnotations()[naming.AnnoReplacesKey])
}

// Applying over an existing object drops what it replaced before.
func TestFromCUEReplacesThePreviousClaims(t *testing.T) {
	def := &Definition{}
	require.NoError(t, def.FromCUEString(replacingCUE, nil))
	require.NoError(t, def.FromCUEString(strings.Replace(replacingCUE, `"kserve-inference", `, "", 1), nil))
	assert.Equal(t, "kserve/v1alpha1/inference", def.GetAnnotations()[naming.AnnoReplacesKey])
	assert.NotContains(t, def.GetLabels(), naming.LabelReplacesPrefix+"kserve-inference")

	require.NoError(t, def.FromCUEString(strings.Replace(replacingCUE, `replaces: ["kserve-inference", "kserve/v1alpha1/inference"]`, "", 1), nil))
	assert.NotContains(t, def.GetAnnotations(), naming.AnnoReplacesKey)
	for k := range def.GetLabels() {
		assert.False(t, naming.IsReplacesKey(k), "label %s outlived its claim", k)
	}
}

func TestToCUEWritesReplacesBack(t *testing.T) {
	def := &Definition{}
	require.NoError(t, def.FromCUEString(replacingCUE, nil))
	s, err := def.ToCUEString()
	require.NoError(t, err)
	assert.Contains(t, s, `replaces: ["kserve-inference", "kserve/v1alpha1/inference"]`)
	assert.NotContains(t, s, naming.LabelReplacesPrefix)

	again := &Definition{}
	require.NoError(t, again.FromCUEString(s, nil))
	assert.Equal(t, def.GetLabels(), again.GetLabels())
	assert.Equal(t, def.GetAnnotations()[naming.AnnoReplacesKey], again.GetAnnotations()[naming.AnnoReplacesKey])
}
