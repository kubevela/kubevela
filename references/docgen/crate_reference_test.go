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

package docgen

import (
	"context"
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

const crateTemplate = "output: {}\nparameter: {\n\t// +usage=Message the ConfigMap holds.\n\tmessage: *\"hello\" | string\n}\n"

func crateMeta(crate, apiVersion, name string) metav1.ObjectMeta {
	return metav1.ObjectMeta{
		Name:        naming.DefinitionName(crate, apiVersion, name),
		Namespace:   types.DefaultKubeVelaNS,
		Labels:      naming.IdentityLabels(crate, apiVersion, name),
		Annotations: map[string]string{naming.AnnoFullNameKey: naming.FullName(crate, apiVersion, name)},
	}
}

func crateArgs(t *testing.T) common.Args {
	t.Helper()
	schematic := &commontypes.Schematic{CUE: &commontypes.CUE{Template: crateTemplate}}
	comp := &v1beta1.ComponentDefinition{ObjectMeta: crateMeta("kit", "v1", "web"), Spec: v1beta1.ComponentDefinitionSpec{
		Crate: "kit", APIVersion: "v1", Schematic: schematic,
		Workload: commontypes.WorkloadTypeDescriptor{Type: types.AutoDetectWorkloadDefinition},
	}}
	trait := &v1beta1.TraitDefinition{ObjectMeta: crateMeta("kit", "v1", "label"), Spec: v1beta1.TraitDefinitionSpec{
		Crate: "kit", APIVersion: "v1", Schematic: schematic,
	}}
	c := common.Args{}
	c.SetClient(fake.NewClientBuilder().WithScheme(common.Scheme).WithObjects(comp, trait).Build())
	return c
}

// A crate-backed definition is shown by the Form 3 reference an Application
// names it by; a bare name that only a crate ships is answered with that
// reference.
func TestGetCapabilityByNameResolvesACrateReference(t *testing.T) {
	c := crateArgs(t)
	for ref, stored := range map[string]string{"kit/v1/web": "kit-v1-web", "kit/v1/label": "kit-v1-label"} {
		got, err := GetCapabilityByName(context.Background(), c, ref, "default")
		require.NoError(t, err, ref)
		assert.Equal(t, stored, got.Name)
		assert.NotEmpty(t, got.Parameters, ref)
	}

	_, err := GetCapabilityByName(context.Background(), c, "kit/v2/web", "default")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "could not find kit/v2/web")

	_, err = GetCapabilityByName(context.Background(), c, "web", "default")
	require.Error(t, err)
	assert.Contains(t, err.Error(), `no definition named "web"; crate-backed definitions of that name: kit/v1/web; use {crate}/{apiVersion}/{name} (Form 3)`)
}
