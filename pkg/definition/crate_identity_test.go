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

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/crate/naming"
	"github.com/oam-dev/kubevela/pkg/definition/cachekey"
)

const crateQueueCUE = `
queue: {
	type: "component"
	description: "A Kueue LocalQueue"
	attributes: {
		crate:      "kueue"
		apiVersion: "v1alpha1"
		workload: type: "autodetects.core.oam.dev"
	}
}
template: output: {
	apiVersion: "kueue.x-k8s.io/v1beta2"
	kind:       "LocalQueue"
}
`

func TestFromCUEDerivesTheCrateIdentityFromTheKey(t *testing.T) {
	def := &Definition{}
	require.NoError(t, def.FromCUEString(crateQueueCUE, nil))

	assert.Equal(t, "kueue-v1alpha1-queue", def.GetName())
	assert.Equal(t, map[string]string{
		types.LabelDefinitionCrate:           "kueue",
		types.LabelDefinitionCrateAPIVersion: "v1alpha1",
		types.LabelDefinitionName:            "queue",
	}, def.GetLabels())
	assert.Equal(t, "kueue-v1alpha1-queue", def.GetAnnotations()[types.AnnoDefinitionCrateFullName])

	_, err := naming.CheckStamp(stampOf(def))
	require.NoError(t, err, "what FromCUE writes must pass the webhook's identity check")
}

func TestFromCUELeavesALegacyKeyAlone(t *testing.T) {
	def := &Definition{}
	require.NoError(t, def.FromCUEString(`
queue: {
	type: "component"
	attributes: workload: type: "autodetects.core.oam.dev"
}
template: output: {}
`, nil))
	assert.Equal(t, "queue", def.GetName())
	assert.Empty(t, def.GetLabels())
}

func TestFromCUERefusesAuthoredIdentityKeys(t *testing.T) {
	for _, block := range []string{
		`labels: "definition.oam.dev/crate": "kueue"`,
		`labels: "definition.oam.dev/crate-api-version": "v1alpha1"`,
		`labels: "definition.oam.dev/name": "queue"`,
		`annotations: "definition.oam.dev/crate-full-name": "kueue-v1alpha1-queue"`,
	} {
		t.Run(block, func(t *testing.T) {
			def := &Definition{}
			err := def.FromCUEString(`
queue: {
	type: "component"
	`+block+`
	attributes: {crate: "kueue", apiVersion: "v1alpha1", workload: type: "autodetects.core.oam.dev"}
}
template: output: {}
`, nil)
			require.Error(t, err)
			assert.Contains(t, err.Error(), "derived from the key and attributes")
		})
	}
}

func TestToCUEWritesTheShortKeyBack(t *testing.T) {
	def := &Definition{}
	require.NoError(t, def.FromCUEString(crateQueueCUE, nil))

	out, err := def.ToCUEString()
	require.NoError(t, err)
	assert.Contains(t, out, "queue: {")
	assert.NotContains(t, out, "kueue-v1alpha1-queue")

	again := &Definition{}
	require.NoError(t, again.FromCUEString(out, nil))
	assert.Equal(t, def.GetName(), again.GetName())
	assert.Equal(t, def.GetLabels(), again.GetLabels())
}

const crateLookupSourceCUE = `
lookup: {
	type: "source"
	attributes: {
		crate:      "kit"
		apiVersion: "v1"
	}
}
template: {
	schema: value: string
	storage: storageTTL: "5m"
	parameter: name: string
	output: value: parameter.name
}
`

func TestFromCUEDerivesASourceCrateIdentityAndKeysTheCacheByIt(t *testing.T) {
	def := &Definition{}
	require.NoError(t, def.FromCUEString(crateLookupSourceCUE, nil))

	assert.Equal(t, "kit-v1-lookup", def.GetName())
	assert.Equal(t, "kit", def.GetLabels()[types.LabelDefinitionCrate])
	assert.Equal(t, "kit-v1-lookup", def.GetAnnotations()[types.AnnoDefinitionCrateFullName])
	spec, _ := def.Object["spec"].(map[string]interface{})
	assert.Equal(t, "kit", spec["crate"])
	assert.Equal(t, "v1", spec["apiVersion"])

	tmpl, _, _ := unstructured.NestedString(def.Object, DefinitionTemplateKeys...)
	require.NoError(t, cachekey.Verify(def.GetName(), tmpl, def.GetAnnotations()[cachekey.RulesAnnotation]),
		"the cache key is prefixed by the installed name the webhook verifies against")
}
