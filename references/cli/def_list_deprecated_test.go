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
	"bytes"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/oam"
)

func plainTraitDef(name, namespace string, labels map[string]string) *v1beta1.TraitDefinition {
	return &v1beta1.TraitDefinition{
		TypeMeta:   metav1.TypeMeta{APIVersion: v1beta1.SchemeGroupVersion.String(), Kind: v1beta1.TraitDefinitionKind},
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace, Labels: labels},
	}
}

func TestDefListDeprecated(t *testing.T) {
	cli := installedCratesClient(append(s3Installed(),
		plainTraitDef("old-scaler", "vela-system", map[string]string{oam.LabelDefinitionDeprecated: "true", oam.LabelDefinitionPermitDeprecatedUsage: "true"}),
		plainTraitDef("older-scaler", "team-a", map[string]string{oam.LabelDefinitionDeprecatedCustom: "true"}),
		plainTraitDef("gone", "vela-system", map[string]string{oam.LabelDefinitionRetired: "true"}),
		plainTraitDef("scaler", "vela-system", nil),
	)...)
	var out bytes.Buffer
	require.NoError(t, listDeprecatedDefinitions(cli, "", "", &out))
	assert.Equal(t, "NAME\tTYPE\tNAMESPACE\tSTATE\tDEPRECATED-BY\tNEW-USES\n"+
		"gone\tTraitDefinition\tvela-system\tretired\t\trefused\n"+
		"old-scaler\tTraitDefinition\tvela-system\tdeprecated\t\tallowed\n"+
		"older-scaler\tTraitDefinition\tteam-a\tdeprecated\t\tallowed\n"+
		"s3/v1/bucket\tComponentDefinition\tvela-system\tdeprecated\taddon aws@2.0.0\topt-in\n", cells(out.String()))
}

func TestDefListDeprecatedInOneNamespaceAndType(t *testing.T) {
	cli := installedCratesClient(append(s3Installed(),
		plainTraitDef("older-scaler", "team-a", map[string]string{oam.LabelDefinitionDeprecated: "true"}),
		plainTraitDef("gone", "vela-system", map[string]string{oam.LabelDefinitionRetired: "true"}),
	)...)
	var out bytes.Buffer
	require.NoError(t, listDeprecatedDefinitions(cli, "trait", "vela-system", &out))
	assert.Equal(t, "NAME\tTYPE\tNAMESPACE\tSTATE\tDEPRECATED-BY\tNEW-USES\n"+
		"gone\tTraitDefinition\tvela-system\tretired\t\trefused\n", cells(out.String()))
}

func TestDefListDeprecatedWithNone(t *testing.T) {
	var out bytes.Buffer
	require.NoError(t, listDeprecatedDefinitions(installedCratesClient(plainTraitDef("scaler", "vela-system", nil)), "", "", &out))
	assert.Equal(t, "No deprecated or retired definition found.\n", out.String())
}

// Definitions of one name in one namespace are listed by kind.
func TestDefListDeprecatedOrdersOneNameByKind(t *testing.T) {
	retired := map[string]string{oam.LabelDefinitionRetired: "true"}
	cli := installedCratesClient(
		plainTraitDef("gone", "vela-system", retired),
		&v1beta1.PolicyDefinition{
			TypeMeta:   metav1.TypeMeta{APIVersion: v1beta1.SchemeGroupVersion.String(), Kind: v1beta1.PolicyDefinitionKind},
			ObjectMeta: metav1.ObjectMeta{Name: "gone", Namespace: "vela-system", Labels: retired},
		},
	)
	var out bytes.Buffer
	require.NoError(t, listDeprecatedDefinitions(cli, "", "", &out))
	assert.Equal(t, "NAME\tTYPE\tNAMESPACE\tSTATE\tDEPRECATED-BY\tNEW-USES\n"+
		"gone\tPolicyDefinition\tvela-system\tretired\t\trefused\n"+
		"gone\tTraitDefinition\tvela-system\tretired\t\trefused\n", cells(out.String()))
}
