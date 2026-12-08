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
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/utils/common"
	cmdutil "github.com/oam-dev/kubevela/pkg/utils/util"
)

func TestDryRunPinFlags(t *testing.T) {
	orig, origLegacy := oam.AllowCrateRevisionPins, oam.LegacyDefinitionRevisionPins
	t.Cleanup(func() { oam.AllowCrateRevisionPins, oam.LegacyDefinitionRevisionPins = orig, origLegacy })

	cmd := NewDryRunCommand(common.Args{}, "", cmdutil.IOStreams{})
	require.False(t, oam.AllowCrateRevisionPins, "a crate type takes no revision pin unless asked")
	require.NoError(t, cmd.Flags().Parse([]string{"--allow-crate-revision-pins", "--legacy-definition-revision-pins"}))
	require.True(t, oam.AllowCrateRevisionPins)
	require.True(t, oam.LegacyDefinitionRevisionPins, "the render reads @v as the controller does with the flag on")
}
