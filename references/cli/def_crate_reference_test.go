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

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	commontypes "github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/crate/naming"
	common2 "github.com/oam-dev/kubevela/pkg/utils/common"
	cmdutil "github.com/oam-dev/kubevela/pkg/utils/util"
)

const crateTestTemplate = "output: {}\nparameter: {\n\t// +usage=Message the ConfigMap holds.\n\tmessage: *\"hello\" | string\n}\n"

func crateTestMeta(crate, apiVersion, name string) metav1.ObjectMeta {
	return metav1.ObjectMeta{
		Name:        naming.DefinitionName(crate, apiVersion, name),
		Namespace:   types.DefaultKubeVelaNS,
		Labels:      naming.IdentityLabels(crate, apiVersion, name),
		Annotations: map[string]string{naming.AnnoFullNameKey: naming.FullName(crate, apiVersion, name)},
	}
}

// crateTestClient holds a crate-backed component and trait, kit/v1/web and
// kit/v1/label, beside a definition outside any crate, plain.
func crateTestClient(t *testing.T) client.Client {
	t.Helper()
	return fake.NewClientBuilder().WithScheme(common2.Scheme).WithObjects(crateTestObjects()...).Build()
}

func crateTestObjects() []client.Object {
	schematic := &commontypes.Schematic{CUE: &commontypes.CUE{Template: crateTestTemplate}}
	comp := &v1beta1.ComponentDefinition{TypeMeta: metav1.TypeMeta{Kind: "ComponentDefinition", APIVersion: "core.oam.dev/v1beta1"}, ObjectMeta: crateTestMeta("kit", "v1", "web"), Spec: v1beta1.ComponentDefinitionSpec{
		Crate: "kit", APIVersion: "v1", Schematic: schematic,
		Workload: commontypes.WorkloadTypeDescriptor{Type: types.AutoDetectWorkloadDefinition},
	}}
	trait := &v1beta1.TraitDefinition{TypeMeta: metav1.TypeMeta{Kind: "TraitDefinition", APIVersion: "core.oam.dev/v1beta1"}, ObjectMeta: crateTestMeta("kit", "v1", "label"), Spec: v1beta1.TraitDefinitionSpec{
		Crate: "kit", APIVersion: "v1", Schematic: schematic,
	}}
	plain := &v1beta1.ComponentDefinition{
		TypeMeta:   metav1.TypeMeta{Kind: "ComponentDefinition", APIVersion: "core.oam.dev/v1beta1"},
		ObjectMeta: metav1.ObjectMeta{Name: "plain", Namespace: types.DefaultKubeVelaNS},
		Spec: v1beta1.ComponentDefinitionSpec{
			Schematic: schematic,
			Workload:  commontypes.WorkloadTypeDescriptor{Type: types.AutoDetectWorkloadDefinition},
		},
	}
	return []client.Object{comp, trait, plain}
}

// A definition is found by the Form 3 reference an Application names it by,
// and by its object name; a bare name that only a crate ships is answered with
// the Form 3 reference.
func TestGetSingleDefinitionResolvesACrateReference(t *testing.T) {
	cli := crateTestClient(t)
	cmd := &cobra.Command{}
	for _, tc := range []struct{ name, defType, want string }{
		{name: "kit/v1/web", want: "kit-v1-web"},
		{name: "kit/v1/web", defType: "component", want: "kit-v1-web"},
		{name: "kit/v1/label", defType: "trait", want: "kit-v1-label"},
		{name: "kit-v1-web", want: "kit-v1-web"},
		{name: "plain", want: "plain"},
	} {
		def, err := getSingleDefinition(cmd, tc.name, cli, tc.defType, "")
		require.NoError(t, err, tc.name)
		assert.Equal(t, tc.want, def.GetName())
	}

	for name, want := range map[string]string{
		"kit/v2/web": "definition not found",
		"web":        `no definition named "web"; crate-backed definitions of that name: kit/v1/web; use {crate}/{apiVersion}/{name} (Form 3)`,
		"label":      `no definition named "label"; crate-backed definitions of that name: kit/v1/label; use {crate}/{apiVersion}/{name} (Form 3)`,
		"missing":    "definition not found",
	} {
		_, err := getSingleDefinition(cmd, name, cli, "", "")
		require.Error(t, err, name)
		assert.Contains(t, err.Error(), want)
	}
	_, err := getSingleDefinition(cmd, "label", cli, "component", "")
	require.Error(t, err)
	assert.Equal(t, "definition not found", err.Error(), "a crate trait is no hint for a component")
}

// The listings name a crate-backed definition by the Form 3 reference an
// Application names it by, never by its object name, which Applications refuse.
func TestListingsNameACrateDefinitionByItsReference(t *testing.T) {
	args := common2.Args{}
	args.SetClient(crateTestClient(t))

	cmd := NewDefinitionListCommand(args)
	initCommand(cmd)
	out := &bytes.Buffer{}
	cmd.SetOut(out)
	require.NoError(t, cmd.Execute())
	assert.Regexp(t, `kit/v1/web\s+ComponentDefinition`, out.String())
	assert.Regexp(t, `kit/v1/label\s+TraitDefinition`, out.String())
	assert.Regexp(t, `plain\s+ComponentDefinition`, out.String())
	assert.NotContains(t, out.String(), "kit-v1-")

	objs := crateTestObjects()
	args, out = listingArgs(t, objs[0], objs[1], objs[2])
	require.NoError(t, PrintInstalledCompDef(args, cmdutil.IOStreams{Out: out, ErrOut: out}, nil))
	assert.Contains(t, out.String(), "kit/v1/web")
	assert.Contains(t, out.String(), "plain")
	assert.NotContains(t, out.String(), "kit-v1-")

	out.Reset()
	require.NoError(t, PrintInstalledTraitDef(args, cmdutil.IOStreams{Out: out, ErrOut: out}, nil))
	assert.Contains(t, out.String(), "kit/v1/label")
	assert.NotContains(t, out.String(), "kit-v1-")
}
