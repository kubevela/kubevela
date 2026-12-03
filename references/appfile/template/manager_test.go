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

package template

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	commontypes "github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/crate/naming"
	"github.com/oam-dev/kubevela/pkg/utils/common"
)

func crateTrait(crate, apiVersion, name string) *v1beta1.TraitDefinition {
	return &v1beta1.TraitDefinition{
		ObjectMeta: metav1.ObjectMeta{
			Name:        naming.DefinitionName(crate, apiVersion, name),
			Namespace:   types.DefaultKubeVelaNS,
			Labels:      naming.IdentityLabels(crate, apiVersion, name),
			Annotations: map[string]string{naming.AnnoFullNameKey: naming.FullName(crate, apiVersion, name)},
		},
		Spec: v1beta1.TraitDefinitionSpec{
			Crate: crate, APIVersion: apiVersion,
			Schematic: &commontypes.Schematic{CUE: &commontypes.CUE{Template: "patch: {}\nparameter: value: *\"x\" | string\n"}},
		},
	}
}

// An appfile names a crate's trait by its Form 3 reference, as an
// Application does, and the key is taken as that trait.
func TestLoadResolvesAFormThreeTraitKey(t *testing.T) {
	long := "a-trait-name-long-enough-that-its-name-label-is-truncated-with-a-hash"
	c := common.Args{}
	c.SetClient(fake.NewClientBuilder().WithScheme(common.Scheme).
		WithObjects(crateTrait("kit", "v1alpha1", "label"), crateTrait("kit", "v1alpha1", long)).Build())
	m, err := Load("default", c)
	require.NoError(t, err)

	assert.True(t, m.IsTrait("kit/v1alpha1/label"))
	assert.NotEmpty(t, m.LoadTemplate("kit/v1alpha1/label"))
	assert.True(t, m.IsTrait("kit/v1alpha1/"+long))
	assert.False(t, m.IsTrait("kit/v1/label"), "another line is another definition")
	assert.False(t, m.IsTrait("other/v1alpha1/label"))
}
