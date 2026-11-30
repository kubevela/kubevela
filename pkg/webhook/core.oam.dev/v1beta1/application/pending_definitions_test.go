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
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/oam"
	common2 "github.com/oam-dev/kubevela/pkg/utils/common"
)

// A definition an addon added is its own until the addon's workflow succeeds.
func TestAPendingDefinitionIsOnlyForItsAddon(t *testing.T) {
	pending := &v1beta1.TraitDefinition{ObjectMeta: metav1.ObjectMeta{
		Name: "gateway-route", Namespace: oam.SystemDefinitionNamespace,
		Labels: map[string]string{oam.LabelAddonPending: "addon-envoy-gateway"},
	}}
	available := &v1beta1.TraitDefinition{ObjectMeta: metav1.ObjectMeta{Name: "scaler", Namespace: oam.SystemDefinitionNamespace}}
	h := &ValidatingHandler{Client: fake.NewClientBuilder().WithScheme(common2.Scheme).WithObjects(pending, available).Build()}
	app := func(name, namespace string, traits ...string) *v1beta1.Application {
		a := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace}}
		c := common.ApplicationComponent{Name: "web", Type: "webservice"}
		for _, t := range traits {
			c.Traits = append(c.Traits, common.ApplicationTrait{Type: t})
		}
		a.Spec.Components = []common.ApplicationComponent{c}
		return a
	}

	errs := h.ValidatePendingDefinitions(context.Background(), app("shop", "team-a", "scaler", "gateway-route"))
	require.Len(t, errs, 1)
	require.Equal(t, "spec.components[0].traits[1].type", errs[0].Field)
	require.Equal(t, "trait gateway-route comes with addon envoy-gateway, which is still being enabled; it can be used once the addon's workflow succeeds", errs[0].Detail)

	require.Empty(t, h.ValidatePendingDefinitions(context.Background(), app("addon-envoy-gateway", oam.SystemDefinitionNamespace, "gateway-route")))
	require.Len(t, h.ValidatePendingDefinitions(context.Background(), app("addon-envoy-gateway", "team-a", "gateway-route")), 1,
		"an addon's Application lives in the system namespace")
	require.Empty(t, h.ValidatePendingDefinitions(context.Background(), app("shop", "team-a", "missing")),
		"a missing definition is reported elsewhere")
}
