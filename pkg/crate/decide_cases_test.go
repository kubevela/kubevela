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
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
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
