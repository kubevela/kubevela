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
	"unicode/utf8"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/stretchr/testify/require"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	pkgaddon "github.com/oam-dev/kubevela/pkg/addon"
	commonutil "github.com/oam-dev/kubevela/pkg/utils/common"
)

// A registry serves addon names, versions, descriptions, dependency names and
// parameter schemas; none of it may reach the terminal as control sequences.
func TestAddonPrintersEscapeRegistryStrings(t *testing.T) {
	r := require.New(t)

	versions := genAvailableVersionInfo([]string{"1.0.0" + evil, "0.9.0"}, "", 3)
	requireInert(t, versions)
	r.Contains(versions, `1.0.0x\u001b[2K`)

	schema := &openapi3.Schema{Properties: openapi3.Schemas{
		"image" + evil: &openapi3.SchemaRef{Value: &openapi3.Schema{
			Type:        &openapi3.Types{openapi3.TypeString},
			Description: "the image\nto run" + evil,
			Enum:        []interface{}{"a" + evil, "b"},
			Default:     "d" + evil,
		}},
	}}
	params := printSchema(schema, map[string]interface{}{}, 0)
	requireInert(t, params)
	r.Contains(params, `the image`+"\n"+`to runx\u001b[2K`, "a description keeps its lines")
	r.Contains(params, `"ax\u001b[2K`)

	cli := fake.NewClientBuilder().WithScheme(commonutil.Scheme).Build()
	deps, _ := generateDependencyString(cli, []*pkgaddon.Dependency{{Name: "fluxcd" + evil}})
	requireInert(t, deps)

	drift := formatRenderDrift("demo", pkgaddon.Status{RenderDriftError: "boom" + evil})
	requireInert(t, drift)
}

// The list table cuts a description at 60 bytes; a cut through a multi-byte
// character would leave an invalid byte for the terminal.
func TestLimitStringLengthCutsOnRuneBoundary(t *testing.T) {
	got := limitStringLength("ab"+"世界", 4)
	require.True(t, utf8.ValidString(got), "%q", got)
	require.Equal(t, "ab...", got)
}
