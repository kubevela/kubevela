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

package utils

import (
	"testing"

	"github.com/stretchr/testify/assert"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/oam"
)

// An addon applies its definitions before its Application exists, so a
// pending one has no owner reference yet.
func TestAPendingDefinitionIsAnAddonDefinition(t *testing.T) {
	td := &v1beta1.TraitDefinition{ObjectMeta: metav1.ObjectMeta{Name: "x"}}
	assert.False(t, IsAddonDefinition(td))
	td.Labels = map[string]string{oam.LabelAddonPending: "addon-crossplane"}
	assert.True(t, IsAddonDefinition(td))
}

// A crate's definitions may name kinds only its auxiliary tiers or the
// spokes serve, so they are not checked against the hub either: those its
// crate Application applies. The crate stamp alone is anyone's to write.
func TestACrateDefinitionIsExemptFromTheResourceCheck(t *testing.T) {
	td := &v1beta1.TraitDefinition{ObjectMeta: metav1.ObjectMeta{Name: "kserve-v1-scaler"}}
	assert.False(t, IsAddonDefinition(td))
	td.Labels = map[string]string{types.LabelDefinitionCrate: "kserve"}
	assert.False(t, IsAddonDefinition(td), "stamped by hand")
	td.Labels[oam.LabelAppName], td.Labels[oam.LabelAppNamespace] = "crate-other", types.DefaultKubeVelaNS
	assert.False(t, IsAddonDefinition(td), "applied by another crate's Application")
	td.Labels[oam.LabelAppName], td.Labels[oam.LabelAppNamespace] = "crate-kserve", "team-a"
	assert.False(t, IsAddonDefinition(td), "applied by an Application of that name outside the system namespace")
	td.Labels[oam.LabelAppNamespace] = types.DefaultKubeVelaNS
	assert.True(t, IsAddonDefinition(td))
}
