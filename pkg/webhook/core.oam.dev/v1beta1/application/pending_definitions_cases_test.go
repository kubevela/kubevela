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
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/crate"
	cratesvc "github.com/oam-dev/kubevela/pkg/crate/service"
	"github.com/oam-dev/kubevela/pkg/oam"
	common2 "github.com/oam-dev/kubevela/pkg/utils/common"
)

func cdPolicyAndSourceApp(name, namespace string) *v1beta1.Application {
	return &v1beta1.Application{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
		Spec: v1beta1.ApplicationSpec{
			Policies: []v1beta1.AppPolicy{{Name: "p", Type: "quota"}},
			Sources:  []v1beta1.ApplicationSource{{Name: "s", Type: "inventory"}},
		},
	}
}

func TestAPendingPolicyOrSourceIsOnlyForItsAddon(t *testing.T) {
	pending := map[string]string{oam.LabelAddonPending: "addon-guard"}
	h := &ValidatingHandler{Client: fake.NewClientBuilder().WithScheme(common2.Scheme).WithObjects(
		&v1beta1.PolicyDefinition{ObjectMeta: metav1.ObjectMeta{Name: "quota", Namespace: oam.SystemDefinitionNamespace, Labels: pending}},
		&v1beta1.SourceDefinition{ObjectMeta: metav1.ObjectMeta{Name: "inventory", Namespace: oam.SystemDefinitionNamespace, Labels: pending}},
	).Build()}

	errs := h.ValidatePendingDefinitions(context.Background(), cdPolicyAndSourceApp("shop", "team-a"))
	require.Len(t, errs, 2)
	require.Equal(t, "spec.policies[0].type", errs[0].Field)
	require.Equal(t, "policy quota comes with addon guard, which is still being enabled; it can be used once the addon's workflow succeeds", errs[0].Detail)
	require.Equal(t, "spec.sources[0].type", errs[1].Field)
	require.Equal(t, "source inventory comes with addon guard, which is still being enabled; it can be used once the addon's workflow succeeds", errs[1].Detail)

	require.Empty(t, h.ValidatePendingDefinitions(context.Background(), cdPolicyAndSourceApp("addon-guard", oam.SystemDefinitionNamespace)))
}

func TestADeprecatedPolicyOrSourceTakesAnOptIn(t *testing.T) {
	deprecated := map[string]string{oam.LabelDefinitionDeprecated: "true"}
	h := &ValidatingHandler{Client: fake.NewClientBuilder().WithScheme(common2.Scheme).WithObjects(
		&v1beta1.PolicyDefinition{ObjectMeta: metav1.ObjectMeta{Name: "quota", Namespace: oam.SystemDefinitionNamespace, Labels: deprecated}},
		&v1beta1.SourceDefinition{ObjectMeta: metav1.ObjectMeta{Name: "inventory", Namespace: oam.SystemDefinitionNamespace, Labels: deprecated}},
	).Build()}

	errs, warnings := h.ValidateDeprecatedDefinitions(context.Background(), cdPolicyAndSourceApp("shop", "team-a"), nil)
	require.Len(t, errs, 2)
	require.Equal(t, "spec.policies[0].type", errs[0].Field)
	require.Equal(t, "spec.sources[0].type", errs[1].Field)
	require.Empty(t, warnings)

	errs, warnings = h.ValidateDeprecatedDefinitions(context.Background(), cdPolicyAndSourceApp("shop", "team-a"), cdPolicyAndSourceApp("shop", "team-a"))
	require.Empty(t, errs, "an Application already using them keeps them")
	require.Equal(t, []string{"spec.policies[0].type: policy quota is deprecated", "spec.sources[0].type: source inventory is deprecated"}, warnings)
}

// A crate line an addon upgrade keeps for the Applications using it is
// deprecated as the crate Application installs it: a new use through its
// crate reference takes the opt-in, and a use already there is warned of.
func TestAKeptCrateLineIsDeprecated(t *testing.T) {
	def := []byte("apiVersion: core.oam.dev/v1beta1\nkind: ComponentDefinition\nmetadata:\n  name: bucket\n")
	parsed, err := crate.ParseCrate(cratesvc.MapFS{
		"_crate.cue":                 []byte("crate: \"kit\"\nversion: \"0.1.0\"\n"),
		"v1/_version.cue":            []byte(`apiVersion: "v1"`),
		"v1/definitions/bucket.yaml": def,
	})
	require.NoError(t, err)
	decided, err := crate.Decide(context.Background(), parsed, crate.Install{Lines: map[string]bool{"v1": false}, Deprecated: map[string]string{"v1": "addon:kit@2.0.0"}}, nil)
	require.NoError(t, err)
	owned, err := cratesvc.RenderApplication(decided, "", nil)
	require.NoError(t, err)
	tier := owned["spec"].(map[string]interface{})["components"].([]interface{})[0].(map[string]interface{})
	installed := &unstructured.Unstructured{Object: tier["properties"].(map[string]interface{})["objects"].([]interface{})[0].(map[string]interface{})}
	h := &ValidatingHandler{Client: fake.NewClientBuilder().WithScheme(common2.Scheme).WithObjects(installed).Build()}
	app := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "shop", Namespace: "team-a"}, Spec: v1beta1.ApplicationSpec{
		Components: []common.ApplicationComponent{{Name: "c", Type: "kit/v1/bucket"}}}}

	errs, warnings := h.ValidateDeprecatedDefinitions(context.Background(), app, nil)
	require.Len(t, errs, 1)
	require.Contains(t, errs[0].Detail, "component type kit/v1/bucket is deprecated: addon kit@2.0.0, as it is enabled now, no longer installs it")
	require.Empty(t, warnings)

	errs, warnings = h.ValidateDeprecatedDefinitions(context.Background(), app, app)
	require.Empty(t, errs)
	require.Len(t, warnings, 1)
}
