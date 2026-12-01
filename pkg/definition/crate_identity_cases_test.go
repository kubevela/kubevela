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

	"github.com/oam-dev/kubevela/apis/types"
)

// A crate-backed definition whose stamp no longer agrees with its spec is written under its object name, not a short name it cannot vouch for.
func TestCueKeyFallsBackToTheObjectNameOnABrokenStamp(t *testing.T) {
	def := &Definition{}
	require.NoError(t, def.FromCUEString(crateQueueCUE, nil))
	require.Equal(t, "queue", def.cueKey())

	labels := def.GetLabels()
	labels[types.LabelDefinitionName] = "other"
	def.SetLabels(labels)
	assert.Equal(t, "kueue-v1alpha1-queue", def.cueKey())
}

// A definition outside any crate may carry the legacy name label, as the webhook allows; only a crate-backed one derives it.
func TestFromCUEKeepsTheNameLabelOnALegacyDefinition(t *testing.T) {
	def := &Definition{}
	require.NoError(t, def.FromCUEString(`
queue: {
	type: "component"
	labels: "definition.oam.dev/name": "queue"
	attributes: workload: type: "autodetects.core.oam.dev"
}
template: output: {}
`, nil))
	assert.Equal(t, "queue", def.GetLabels()[types.LabelDefinitionName])
}

// The crate keys the webhook refuses on a definition outside any crate are refused at FromCUE too.
func TestFromCUERefusesCrateKeysOnALegacyDefinition(t *testing.T) {
	for _, block := range []string{
		`labels: "definition.oam.dev/crate": "kueue"`,
		`labels: "definition.oam.dev/crate-api-version": "v1alpha1"`,
		`annotations: "definition.oam.dev/crate-full-name": "kueue-v1alpha1-queue"`,
	} {
		t.Run(block, func(t *testing.T) {
			def := &Definition{}
			err := def.FromCUEString(`
queue: {
	type: "component"
	`+block+`
	attributes: workload: type: "autodetects.core.oam.dev"
}
template: output: {}
`, nil)
			require.Error(t, err)
			assert.Contains(t, err.Error(), "spec.crate is empty")
		})
	}
}

// crate and apiVersion are set together or not at all, as the webhook requires.
func TestFromCUERefusesHalfACrateIdentity(t *testing.T) {
	for _, attrs := range []string{`crate: "kueue"`, `apiVersion: "v1alpha1"`} {
		t.Run(attrs, func(t *testing.T) {
			def := &Definition{}
			err := def.FromCUEString(`
queue: {
	type: "component"
	attributes: {`+attrs+`, workload: type: "autodetects.core.oam.dev"}
}
template: output: {}
`, nil)
			require.Error(t, err)
			assert.Contains(t, err.Error(), "set both or neither")
		})
	}
}

// A crate-backed definition keyed by its installed name is refused, not prefixed a second time.
func TestFromCUERefusesAKeyThatIsAlreadyTheInstalledName(t *testing.T) {
	def := &Definition{}
	err := def.FromCUEString(`
"kueue-v1alpha1-queue": {
	type: "component"
	attributes: {crate: "kueue", apiVersion: "v1alpha1", workload: type: "autodetects.core.oam.dev"}
}
template: output: {}
`, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "key the definition by its short name")
}

// A crate name or line admission would refuse is refused here, where it was written.
func TestFromCUERefusesAnInvalidCrateIdentity(t *testing.T) {
	for attrs, want := range map[string]string{
		`crate: "Widget-Kit", apiVersion: "v1alpha1"`: "is not a valid DNS-1123 label",
		`crate: "kueue", apiVersion: "1.0"`:           "is not a valid crate apiVersion",
	} {
		t.Run(attrs, func(t *testing.T) {
			def := &Definition{}
			err := def.FromCUEString(`
queue: {
	type: "component"
	attributes: {`+attrs+`, workload: type: "autodetects.core.oam.dev"}
}
template: output: {}
`, nil)
			require.Error(t, err)
			assert.Contains(t, err.Error(), want)
		})
	}
}
