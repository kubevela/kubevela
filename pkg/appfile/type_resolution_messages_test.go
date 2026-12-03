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

package appfile

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/oam"
)

// A Form 3 reference to a definition that is not installed is reported in the
// terms the user wrote it in: the crate, the line and the name.
func TestLoadTemplateNamesWhatAMissingForm3ReferenceLacks(t *testing.T) {
	comp, trait := types.TypeComponentDefinition, types.TypeTrait
	cases := map[string]struct {
		installed []client.Object
		typeName  string
		capType   types.CapType
		want      string
	}{
		"a line that is not installed lists the lines that are": {
			installed: []client.Object{
				crateDefinitionOf(comp, oam.SystemDefinitionNamespace, "crossplane", "v2", "xrd"),
				crateDefinitionOf(trait, appNS, "crossplane", "v3alpha1", "claim"),
			},
			typeName: "crossplane/v1/xrd",
			capType:  comp,
			want:     "no definition crossplane/v1/xrd: crate crossplane has no line v1 installed (installed: v2, v3alpha1)",
		},
		"a crate with nothing installed says so": {
			installed: []client.Object{crateDefinitionOf(comp, oam.SystemDefinitionNamespace, "s3", "v1", "bucket")},
			typeName:  "crossplane/v1/xrd",
			capType:   comp,
			want:      "no definition crossplane/v1/xrd: crate crossplane is not installed",
		},
		"an installed line without the name says which kind it lacks": {
			installed: []client.Object{
				crateDefinitionOf(comp, oam.SystemDefinitionNamespace, "crossplane", "v1", "composition"),
				crateDefinitionOf(trait, oam.SystemDefinitionNamespace, "crossplane", "v1", "xrd"),
			},
			typeName: "crossplane/v1/xrd",
			capType:  comp,
			want:     "no definition crossplane/v1/xrd: line v1 of crate crossplane has no component xrd",
		},
		"a trait reference is reported as a trait": {
			installed: []client.Object{crateDefinitionOf(trait, oam.SystemDefinitionNamespace, "gateway", "v1", "route")},
			typeName:  "gateway/v1/expose",
			capType:   trait,
			want:      "no definition gateway/v1/expose: line v1 of crate gateway has no trait expose",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := LoadTemplate(appCtx(), resolutionClient(t, tc.installed...), tc.typeName, tc.capType, nil)
			require.Error(t, err)
			assert.Equal(t, tc.want, err.Error())
			assert.True(t, IsTypeReferenceError(err))
		})
	}
}

// When the crate cannot be listed the caller's own not-found stands.
func TestLoadTemplateKeepsTheNotFoundWhenTheCrateCannotBeListed(t *testing.T) {
	boom := errors.New("apiserver unavailable")
	cli := faultyReader{Reader: resolutionClient(t), listErr: func([]client.ListOption) error { return boom }}
	err := missingCrateDefinition(appCtx(), cli, "crossplane/v1/xrd", types.TypeComponentDefinition)
	assert.NoError(t, err)
}

// A bare name and a definition that is there are not this check's to explain.
func TestMissingCrateDefinitionIsSilentOutsideAMissingForm3Reference(t *testing.T) {
	cli := resolutionClient(t, crateDefinitionOf(types.TypeComponentDefinition, appNS, "crossplane", "v1", "xrd"))
	assert.NoError(t, missingCrateDefinition(appCtx(), cli, "webservice", types.TypeComponentDefinition))
	assert.NoError(t, missingCrateDefinition(appCtx(), cli, "crossplane/v1/xrd", types.TypeComponentDefinition))
	assert.NoError(t, missingCrateDefinition(appCtx(), cli, "crossplane/v1/xrd@v3", types.TypeComponentDefinition),
		"a missing revision of an installed definition is the caller's to report")
}

// A reference that names no usable definition is told apart from a failed read.
func TestResolveCrateTypeMarksRefusalsAsTypeReferenceErrors(t *testing.T) {
	comp := types.TypeComponentDefinition
	cli := resolutionClient(t, crateDefinitionOf(comp, oam.SystemDefinitionNamespace, "cert-manager", "v1", "issuer"))

	_, err := ResolveCrateType(appCtx(), cli, "issuer", comp)
	require.Error(t, err)
	assert.True(t, IsTypeReferenceError(err), "a bare name for a crate-backed definition is a reference problem")

	_, err = ResolveCrateType(appCtx(), cli, "cert-manager/latest/issuer", comp)
	require.Error(t, err)
	assert.True(t, IsTypeReferenceError(err), "an unparsable reference is a reference problem")

	unavailable := kerrors.NewServiceUnavailable("apiserver unavailable")
	_, err = ResolveCrateType(appCtx(), faultyReader{Reader: cli, getErr: unavailable}, "issuer", comp)
	require.Error(t, err)
	assert.False(t, IsTypeReferenceError(err), "a failed read is not")
}
