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

package application

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/oam"
)

// Admission checks a pinned type by the name before "@". The revision it renders must belong to
// that definition, so a pin naming another definition's revision is refused when it is written.
func TestPinnedTypeOfAnotherDefinitionsRevisionIsRefused(t *testing.T) {
	sys := oam.SystemDefinitionNamespace
	schematic := func(template string) *common.Schematic {
		return &common.Schematic{CUE: &common.CUE{Template: template}}
	}
	trait := func(name string) v1beta1.TraitDefinition {
		return v1beta1.TraitDefinition{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: sys},
			Spec: v1beta1.TraitDefinitionSpec{Schematic: schematic("parameter: {}\npatch: {}")}}
	}
	traitRev := func(name, owner string) *v1beta1.DefinitionRevision {
		return &v1beta1.DefinitionRevision{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: sys,
			Labels: map[string]string{oam.LabelTraitDefinitionName: owner}},
			Spec: v1beta1.DefinitionRevisionSpec{DefinitionType: common.TraitType, TraitDefinition: trait(owner)}}
	}
	sidecar, vault := trait("sidecar"), trait("sidecar-vault")
	h := nsRestrictHandler(t,
		&v1beta1.ComponentDefinition{ObjectMeta: metav1.ObjectMeta{Name: "kit-cm", Namespace: sys},
			Spec: v1beta1.ComponentDefinitionSpec{Schematic: schematic(`parameter: {}
output: {apiVersion: "v1", kind: "ConfigMap"}`)}},
		&sidecar, traitRev("sidecar-v1", "sidecar"),
		&vault, traitRev("sidecar-vault-v1", "sidecar-vault"))

	app := func(traitType string) *v1beta1.Application {
		return &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: "tenant-a"},
			Spec: v1beta1.ApplicationSpec{Components: []common.ApplicationComponent{{Name: "web", Type: "kit-cm",
				Properties: &runtime.RawExtension{Raw: []byte(`{}`)},
				Traits:     []common.ApplicationTrait{{Type: traitType, Properties: &runtime.RawExtension{Raw: []byte(`{}`)}}}}}}}
	}
	assert.Empty(t, h.ValidateComponents(context.Background(), app("sidecar@v1")))
	errs := h.ValidateComponents(context.Background(), app("sidecar@vault-v1"))
	require.NotEmpty(t, errs)
	assert.Contains(t, errs.ToAggregate().Error(), `belongs to "sidecar-vault", not "sidecar"`)
}
