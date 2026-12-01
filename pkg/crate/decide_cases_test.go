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

package crate

import (
	"context"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/oam-dev/kubevela/pkg/oam"
)

func TestDecideReportsACrateConditionThatCannotEvaluate(t *testing.T) {
	fsys := crossplaneFS("")
	fsys["_crate.cue"] = &fstest.MapFile{Data: []byte(`import "vela/kube"

crate: "crossplane"
version: "1.0.0"
parameter: major: *2 | 1 | 2
_crd: kube.#Get & {$params: resource: {apiVersion: "apiextensions.k8s.io/v1", kind: "CustomResourceDefinition", metadata: name: "x"}}
enabled: _crd.$returns != _|_
`)}
	parsed, err := ParseCrate(fsys)
	require.NoError(t, err)
	_, err = Decide(context.Background(), parsed, Install{Cluster: cluster(31)}, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no compiler was given")
}

func TestDecideRefusesParametersForACrateThatDeclaresNone(t *testing.T) {
	parsed, err := ParseCrate(requirementsCrateFS("", "", ""))
	require.NoError(t, err)
	_, err = Decide(context.Background(), parsed, Install{Parameters: map[string]any{"major": 1}}, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "crate kit parameters: the crate declares none")
}

func TestDecideRefusesAMemberOfAnUnknownLine(t *testing.T) {
	parsed, err := ParseCrate(crossplaneFS(""))
	require.NoError(t, err)
	_, err = Decide(context.Background(), parsed, Install{Cluster: cluster(31), Definitions: map[string]bool{"v9/xrd": false}}, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "crate crossplane has no line v9; it has [v1 v2]")
}

func TestMemberNameIsEmptyWithoutAName(t *testing.T) {
	assert.Equal(t, "", memberName(map[string]interface{}{}))
	assert.Equal(t, "", memberName(map[string]interface{}{"metadata": map[string]interface{}{"labels": map[string]interface{}{}}}))
	assert.Equal(t, "xrd", memberName(map[string]interface{}{"metadata": map[string]interface{}{"name": "xrd"}}))
}

func TestDecideKeepsADeprecatedLineAndMarksItsDefinitions(t *testing.T) {
	parsed, err := ParseCrate(crossplaneFS(""))
	require.NoError(t, err)
	decided, err := Decide(context.Background(), parsed, Install{
		Parameters: map[string]any{"major": 1},
		Cluster:    cluster(31),
		Lines:      map[string]bool{"v1": false, "v2": true},
		Deprecated: map[string]string{"v1": "crossplane@2.0.8"},
	}, nil)
	require.NoError(t, err)
	assert.Equal(t, []string{"v1"}, enabledLineNames(decided), "a deprecated line overrides the selection that leaves it out")
	def := decided.Lines["v1"].Definitions[0]
	meta := def["metadata"].(map[string]interface{})
	assert.Equal(t, "true", meta["labels"].(map[string]interface{})[oam.LabelDefinitionDeprecated])
	assert.Equal(t, "crossplane@2.0.8", meta["annotations"].(map[string]interface{})[oam.AnnotationDefinitionDeprecatedBy])
	_, marked := parsed.Lines["v1"].Definitions[0]["metadata"].(map[string]interface{})["labels"]
	assert.False(t, marked, "the parsed crate is left as it was")
	assert.Nil(t, decided.Lines["v2"].Definitions[0]["metadata"].(map[string]interface{})["labels"])
}

func TestDecideRefusesADeprecatedLineTheCrateDoesNotHave(t *testing.T) {
	parsed, err := ParseCrate(crossplaneFS(""))
	require.NoError(t, err)
	_, err = Decide(context.Background(), parsed, Install{Cluster: cluster(31), Deprecated: map[string]string{"v9": "x@1"}}, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "crate crossplane has no line v9")
}

func TestDecideKeepsADeprecatedMemberAndMarksIt(t *testing.T) {
	fsys := crossplaneFS("")
	fsys["v2/definitions/claim.yaml"] = &fstest.MapFile{Data: []byte(strings.Replace(lineDef, "name: xrd", "name: claim", 1))}
	parsed, err := ParseCrate(fsys)
	require.NoError(t, err)
	decided, err := Decide(context.Background(), parsed, Install{
		Cluster:               cluster(31),
		Definitions:           map[string]bool{"v2/xrd": false, "*/claim": false},
		DeprecatedDefinitions: map[string]string{"v2/xrd": "crossplane@2.0.8"},
	}, nil)
	require.NoError(t, err)
	defs := decided.Lines["v2"].Definitions
	require.Len(t, defs, 1, "the member in use stays; the unused one goes")
	meta := defs[0]["metadata"].(map[string]interface{})
	assert.Equal(t, "xrd", meta["name"])
	assert.Equal(t, "true", meta["labels"].(map[string]interface{})[oam.LabelDefinitionDeprecated])
	assert.Equal(t, "crossplane@2.0.8", meta["annotations"].(map[string]interface{})[oam.AnnotationDefinitionDeprecatedBy])
	for _, d := range parsed.Lines["v2"].Definitions {
		assert.Nil(t, d["metadata"].(map[string]interface{})["labels"], "the parsed crate is left as it was")
	}
}

func TestDecideRefusesADeprecatedMemberTheLineDoesNotHave(t *testing.T) {
	parsed, err := ParseCrate(crossplaneFS(""))
	require.NoError(t, err)
	_, err = Decide(context.Background(), parsed, Install{Cluster: cluster(31), DeprecatedDefinitions: map[string]string{"v2/claim": "a@1"}}, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "crate crossplane line v2 has no member claim; it has xrd")
}
