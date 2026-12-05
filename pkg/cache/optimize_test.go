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

package cache

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1alpha1"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
)

func TestIndexDefinitionUsage(t *testing.T) {
	testCases := map[string]struct {
		optimize bool
		gate     bool
		expected bool
	}{
		"both on, so the quota check has its index": {true, true, true},
		"the feature is off, so nothing reads it":   {true, false, false},
		"no informer indexes at all":                {false, true, false},
		"neither":                                   {false, false, false},
	}
	for name, tc := range testCases {
		t.Run(name, func(t *testing.T) {
			withFlags(t, tc.optimize, tc.gate)
			assert.Equal(t, tc.expected, indexDefinitionUsage())
		})
	}
}

func TestBaseTypeName(t *testing.T) {
	testCases := map[string]string{
		"webservice":     "webservice",
		"webservice@v1":  "webservice",
		"webservice@v10": "webservice",
		"":               "",
		"@v1":            "",
		"a@b@c":          "a",
	}
	for in, want := range testCases {
		assert.Equal(t, want, BaseTypeName(in), "input %q", in)
	}
}

func TestDefinitionUsageOf(t *testing.T) {
	comp := func(t string, traits ...string) common.ApplicationComponent {
		c := common.ApplicationComponent{Type: t}
		for _, tr := range traits {
			c.Traits = append(c.Traits, common.ApplicationTrait{Type: tr})
		}
		return c
	}
	appWith := func(comps ...common.ApplicationComponent) *v1beta1.Application {
		return &v1beta1.Application{Spec: v1beta1.ApplicationSpec{Components: comps}}
	}

	testCases := map[string]struct {
		app      *v1beta1.Application
		expected []string
	}{
		"each type once": {appWith(comp("webservice"), comp("worker")),
			[]string{"component/webservice", "component/worker"}},
		"repeats collapse": {appWith(comp("webservice"), comp("webservice")),
			[]string{"component/webservice"}},
		"a pin buckets with its base": {appWith(comp("webservice@v1"), comp("webservice")),
			[]string{"component/webservice"}},
		"traits index beside their components": {appWith(comp("webservice", "gateway", "scaler")),
			[]string{"component/webservice", "trait/gateway", "trait/scaler"}},
		"a trait on two components collapses": {appWith(comp("webservice", "gateway"), comp("worker", "gateway")),
			[]string{"component/webservice", "component/worker", "trait/gateway"}},
		"a pinned trait buckets with its base": {appWith(comp("webservice", "gateway@v1"), comp("worker", "gateway")),
			[]string{"component/webservice", "component/worker", "trait/gateway"}},
		"a name shared by both kinds stays apart": {appWith(comp("gateway", "gateway")),
			[]string{"component/gateway", "trait/gateway"}},
		"nothing indexes under none": {appWith(), []string{}},
		"an override policy's types and traits count as uses": {func() *v1beta1.Application {
			app := appWith(comp("webservice"))
			app.Spec.Policies = []v1beta1.AppPolicy{{Name: "o", Type: v1alpha1.OverridePolicyType, Properties: &runtime.RawExtension{
				Raw: []byte(`{"components":[{"name":"web","type":"worker","traits":[{"type":"gateway@v1"}]}]}`)}}}
			return app
		}(), []string{"component/webservice", "component/worker", "trait/gateway"}},
		"a field given as an expression does not hide the types beside it": {func() *v1beta1.Application {
			app := appWith(comp("webservice"))
			app.Spec.Policies = []v1beta1.AppPolicy{{Name: "o", Type: v1alpha1.OverridePolicyType, Properties: &runtime.RawExtension{
				Raw: []byte(`{"components":[{"name":"web","type":"worker","traits":[{"type":"gateway","disable":"$(false)"}]}]}`)}}}
			return app
		}(), []string{"component/webservice", "component/worker", "trait/gateway"}},
		"an env-binding policy's patched types and traits count as uses": {func() *v1beta1.Application {
			app := appWith(comp("webservice"))
			app.Spec.Policies = []v1beta1.AppPolicy{{Name: "e", Type: v1alpha1.EnvBindingPolicyType, Properties: &runtime.RawExtension{
				Raw: []byte(`{"envs":[{"name":"prod","patch":{"components":[{"name":"web","type":"worker","traits":[{"type":"gateway"}]}]}}]}`)}}}
			return app
		}(), []string{"component/webservice", "component/worker", "trait/gateway"}},
		"keys in another case, as the render reads them": {func() *v1beta1.Application {
			app := appWith(comp("webservice"))
			app.Spec.Policies = []v1beta1.AppPolicy{{Name: "o", Type: v1alpha1.OverridePolicyType, Properties: &runtime.RawExtension{
				Raw: []byte(`{"Components":[{"name":"web","Type":"worker","Traits":[{"Type":"gateway"}]}]}`)}}}
			return app
		}(), []string{"component/webservice", "component/worker", "trait/gateway"}},
		"a trait a policy disables is not a use": {func() *v1beta1.Application {
			app := appWith(comp("webservice"))
			app.Spec.Policies = []v1beta1.AppPolicy{{Name: "o", Type: v1alpha1.OverridePolicyType, Properties: &runtime.RawExtension{
				Raw: []byte(`{"components":[{"name":"web","traits":[{"type":"gateway","disable":true}]}]}`)}}}
			return app
		}(), []string{"component/webservice"}},
	}
	for name, tc := range testCases {
		t.Run(name, func(t *testing.T) {
			assert.ElementsMatch(t, tc.expected, DefinitionUsageOf(tc.app))
		})
	}
}

func TestFieldsNamed(t *testing.T) {
	obj := map[string]interface{}{"type": "a", "TYPE": "b", "Type": "c", "traits": nil}
	assert.Equal(t, []NamedField{{"TYPE", "b"}, {"Type", "c"}, {"type", "a"}}, FieldsNamed(obj, "type"))
	assert.Empty(t, FieldsNamed(obj, "name"))
	assert.Empty(t, FieldsNamed(nil, "type"))
}

func TestDisabled(t *testing.T) {
	for name, tc := range map[string]struct {
		trait    map[string]interface{}
		expected bool
	}{
		"no disable":                         {map[string]interface{}{"type": "scaler"}, false},
		"disable true":                       {map[string]interface{}{"disable": true}, true},
		"disable false":                      {map[string]interface{}{"disable": false}, false},
		"disable as an expression":           {map[string]interface{}{"disable": "$(true)"}, false},
		"true in one case, false in another": {map[string]interface{}{"disable": true, "Disable": false}, false},
		"true in every case":                 {map[string]interface{}{"disable": true, "DISABLE": true}, true},
	} {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, tc.expected, Disabled(tc.trait))
		})
	}
}
