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
