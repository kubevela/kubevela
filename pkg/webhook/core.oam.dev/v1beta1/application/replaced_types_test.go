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

	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/crate/naming"
	"github.com/oam-dev/kubevela/pkg/oam"
)

func replacingComponent(t *testing.T, name string, olds ...string) *v1beta1.ComponentDefinition {
	labels, value, err := naming.ReplacesStamp(olds)
	require.NoError(t, err)
	return &v1beta1.ComponentDefinition{ObjectMeta: metav1.ObjectMeta{
		Name: name, Namespace: oam.SystemDefinitionNamespace, Labels: labels,
		Annotations: map[string]string{naming.AnnoReplacesKey: value},
	}}
}

func TestValidateReplacedTypesWarnsOfEachReplacement(t *testing.T) {
	h := handlerWith(replacingComponent(t, "inference-next", "kserve-inference"), componentDef(oam.SystemDefinitionNamespace, "webservice", ""))
	app := appNaming("team-a", "kserve-inference")
	app.Spec.Components = append(app.Spec.Components,
		common.ApplicationComponent{Name: "d", Type: "kserve-inference"},
		common.ApplicationComponent{Name: "e", Type: "webservice"})

	warnings := h.ValidateReplacedTypes(context.Background(), app)
	require.Equal(t, []string{
		`spec.components[0].type: type "kserve-inference" is redirected to "inference-next"`,
		`spec.components[1].type: type "kserve-inference" is redirected to "inference-next"`,
	}, warnings)
}
