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

package cuetest

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/oam-dev/kubevela/pkg/addon"
	"github.com/oam-dev/kubevela/pkg/oam"
)

const kitDir = "testdata/addons/kit"

func kitUpgrade(t *testing.T, up AddonUpgrade, parameter map[string]any) (*RenderedAddon, error) {
	t.Helper()
	return RenderAddonWith(kitDir, AddonInput{Parameter: parameter, AddonUpgrade: up})
}

func migrationSteps(r *RenderedAddon) []string {
	steps, _, _ := unstructured.NestedSlice(r.Application, "spec", "workflow", "steps")
	var out []string
	for _, s := range steps {
		if name := s.(map[string]any)["name"]; name == "migrate-from-0" {
			out = append(out, name.(string))
		}
	}
	return out
}

func TestAddonRenderSeesThePreviousVersion(t *testing.T) {
	fresh, err := kitUpgrade(t, AddonUpgrade{}, nil)
	require.NoError(t, err)
	assert.NotContains(t, (&unstructured.Unstructured{Object: fresh.Application}).GetAnnotations(), oam.AnnotationAddonPreviousVersion)
	assert.Empty(t, migrationSteps(fresh), "a fresh install renders the nested guard without error")

	upgraded, err := kitUpgrade(t, AddonUpgrade{PreviousVersion: "0.9.0", Acknowledge: []string{"kit-1"}}, nil)
	require.NoError(t, err)
	assert.Equal(t, "0.9.0", (&unstructured.Unstructured{Object: upgraded.Application}).GetAnnotations()[oam.AnnotationAddonPreviousVersion])
	assert.Equal(t, []string{"migrate-from-0"}, migrationSteps(upgraded))
	assert.Equal(t, "1.0.0", upgraded.Plan["upgradeVersion"])

	downgraded, err := kitUpgrade(t, AddonUpgrade{PreviousVersion: "1.1.0"}, nil)
	require.NoError(t, err)
	assert.Empty(t, migrationSteps(downgraded))

	same, err := kitUpgrade(t, AddonUpgrade{PreviousVersion: "1.0.0"}, nil)
	require.NoError(t, err)
	assert.Equal(t, "1.0.0", (&unstructured.Unstructured{Object: same.Application}).GetAnnotations()[oam.AnnotationAddonPreviousVersion],
		"the render sees the version given, even the one it renders")
}

func TestAddonRenderAppliesTheUpgradeRules(t *testing.T) {
	_, err := kitUpgrade(t, AddonUpgrade{PreviousVersion: "0.4.0"}, nil)
	var refused *addon.UpgradeRefusedError
	require.True(t, errors.As(err, &refused), "%v", err)
	assert.Equal(t, "addon kit cannot upgrade from 0.4.0 to 1.0.0: upgrade to 0.9 first", err.Error())

	_, err = kitUpgrade(t, AddonUpgrade{PreviousVersion: "0.9.0"}, nil)
	var unacked *addon.UpgradeNeedsAcknowledgementError
	require.True(t, errors.As(err, &unacked), "%v", err)
	assert.Contains(t, err.Error(), "crosses kit-1: 1.0 renames the gadget parameters")

	_, err = kitUpgrade(t, AddonUpgrade{PreviousVersion: "0.9.0", Acknowledge: []string{"kit-1"}}, nil)
	require.NoError(t, err)
}

// ownedDefinitions are the definitions the crate Application in an inline
// crate component installs, by name, each with its deprecated label and
// deprecated-by annotation.
func ownedDefinitions(t *testing.T, comp map[string]any) map[string][2]string {
	t.Helper()
	crateApp := comp["properties"].(map[string]any)["objects"].([]any)[0].(map[string]any)
	components, _, _ := unstructured.NestedSlice(crateApp, "spec", "components")
	out := map[string][2]string{}
	for _, c := range components {
		objects, _, _ := unstructured.NestedSlice(c.(map[string]any), "properties", "objects")
		for _, o := range objects {
			u := &unstructured.Unstructured{Object: o.(map[string]any)}
			if u.GetKind() == "TraitDefinition" {
				out[u.GetName()] = [2]string{u.GetLabels()[oam.LabelDefinitionDeprecated], u.GetAnnotations()[oam.AnnotationDefinitionDeprecatedBy]}
			}
		}
	}
	return out
}

func TestAddonRenderKeepsCrateLinesInUse(t *testing.T) {
	kept, err := kitUpgrade(t, AddonUpgrade{PreviousVersion: "1.1.0", InUse: []string{"kit-inline/v2/gadget@v1", "widget-kit/v2/widget"}}, nil)
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"v2": "addon:kit@1.0.0"}, kept.Plan["crates"].(map[string]any)["kit-inline"].(map[string]any)["deprecatedLines"])
	assert.Equal(t, map[string]any{"v2": "addon:kit@1.0.0"}, kept.Components["crate-widget-kit"]["properties"].(map[string]any)["deprecatedLines"])
	assert.Equal(t, map[string][2]string{
		"kit-inline-v1-gadget": {"", ""},
		"kit-inline-v2-gadget": {"true", "addon:kit@1.0.0"},
	}, ownedDefinitions(t, kept.Components["crate-kit-inline"]))

	dropped, err := kitUpgrade(t, AddonUpgrade{PreviousVersion: "1.1.0", InUse: []string{"kit-inline/v1/gadget"}}, nil)
	require.NoError(t, err)
	assert.Equal(t, map[string][2]string{"kit-inline-v1-gadget": {"", ""}}, ownedDefinitions(t, dropped.Components["crate-kit-inline"]))

	_, err = kitUpgrade(t, AddonUpgrade{InUse: []string{"kit-inline/v2/gadget"}}, nil)
	require.EqualError(t, err, "inUse needs previousVersion: only an upgrade leaves out what is installed")
}

func TestAddonCaseReadsTheUpgradeInputs(t *testing.T) {
	suites, err := Load(kitDir + "/kit_test.cue")
	require.NoError(t, err)
	for _, c := range suites[0].Cases {
		if c.Name == "inUse: a line the plan leaves out stays, deprecated, while in use" {
			assert.Equal(t, AddonUpgrade{PreviousVersion: "1.1.0", InUse: []string{"kit-inline/v2/gadget", "widget-kit/v2/widget@v3"}}, c.AddonUpgrade)
		}
		if c.Name == "previousVersion: an upgrade from 0.x runs the migration" {
			assert.Equal(t, AddonUpgrade{PreviousVersion: "0.9.0", Acknowledge: []string{"kit-1"}}, c.AddonUpgrade)
		}
	}
}
