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

package helm

import (
	"os"
	"regexp"
	"testing"

	"github.com/stretchr/testify/require"
)

// The render checks the namespace a template names against the Application's, so the shipped
// helmchart passes the Application's namespace, not the one a topology places the component in.
func TestTheShippedHelmchartPassesTheApplicationsNamespace(t *testing.T) {
	field := regexp.MustCompile(`(?m)^\s*appNamespace:\s*(\S+)\s*$`)
	for _, path := range []string{
		"../../../../../vela-templates/definitions/internal/component/helmchart.cue",
		"../../../../../charts/vela-core/definitions/helmchart.yaml",
	} {
		raw, err := os.ReadFile(path)
		require.NoError(t, err)
		m := field.FindAllSubmatch(raw, -1)
		require.Len(t, m, 1, path)
		require.Equal(t, "context.appNamespace", string(m[0][1]), path)
	}
}
