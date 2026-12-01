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
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseCrateImportsRefusesAnAddress(t *testing.T) {
	for name, src := range map[string]string{
		"an oci reference":          `{oci: {ref: "ghcr.io/org/aws-s3-crate", version: "~1.0.0"}}`,
		"a git repository":          `{git: {url: "https://github.com/org/aws-s3", version: "~1.0.0"}}`,
		"an oci module line":        `{oci: {ref: "ghcr.io/org/kit-defs", version: "1.0.0"}, apiLine: "v1"}`,
		"a registry as a URL":       `{registry: "oci://ghcr.io/org", version: "1.0.0"}`,
		"a module registry as host": `{name: "kit-defs", registry: "ghcr.io/org", version: "1.0.0", apiLine: "v1"}`,
	} {
		t.Run(name, func(t *testing.T) {
			_, err := parseCrateImports(`imports: [{crate: "aws-s3", sources: [` + src + `]}]`)
			require.Error(t, err)
			assert.Contains(t, err.Error(), "vela crate registry add")
			assert.Contains(t, err.Error(), "_imports.cue")
		})
	}
}

func TestParseCrateImportsTakesAVersionRange(t *testing.T) {
	imports, err := parseCrateImports(`imports: [{crate: "aws-s3", sources: [{registry: "catalog", version: "~1.0.0"}]}]`)
	require.NoError(t, err)
	require.Len(t, imports, 1)
	assert.Equal(t, "~1.0.0", imports[0].Version)

	imports, err = parseCrateImports(`imports: [{crate: "kit", sources: [{name: "kit-defs", version: ">=2.3.0 <3.0.0", apiLine: "v2"}]}]`)
	require.NoError(t, err)
	assert.Equal(t, ">=2.3.0 <3.0.0", imports[0].Lines["v2"].Version)

	_, err = parseCrateImports(`imports: [{crate: "aws-s3", sources: [{version: "latest"}]}]`)
	require.ErrorContains(t, err, "exact version or a range")
}
