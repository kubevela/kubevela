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

package addon

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

// The component wrapping an inline crate's Application is healthy only once
// that Application reports Ready, so the addon is not installed before the
// crate's definitions are.
func TestInlineCrateWrapperWaitsOnTheCrateApplication(t *testing.T) {
	comps, err := RenderInlineCrateComponents(inlineS3Package(t), nil, nil, "", nil, nil, nil, nil)
	require.NoError(t, err)
	require.Len(t, comps, 1)
	require.Equal(t, "k8s-objects", comps[0].Type)

	var props map[string]interface{}
	require.NoError(t, json.Unmarshal(comps[0].Properties.Raw, &props))
	require.Equal(t, map[string]interface{}{"enabled": true, "strict": true}, props["kstatus"])
}
