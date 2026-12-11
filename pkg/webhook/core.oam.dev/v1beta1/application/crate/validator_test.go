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

package crate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	velatypes "github.com/oam-dev/kubevela/apis/types"
	pkgcrate "github.com/oam-dev/kubevela/pkg/crate"
	"github.com/oam-dev/kubevela/pkg/registry/component"
)

func rawProps(t *testing.T, m map[string]interface{}) *runtime.RawExtension {
	t.Helper()
	b, err := json.Marshal(m)
	require.NoError(t, err)
	return &runtime.RawExtension{Raw: b}
}

// registries returns a lister reporting configured as the full set of
// registry names a crate can name, plus a counter of how many times it was
// called, so a test can assert the ConfigMaps are read at most once per
// admission request.
func registries(calls *int, configured ...string) registryLister {
	return func(context.Context, client.Client) ([]string, error) {
		*calls++
		return configured, nil
	}
}

func failingRegistries(calls *int, err error) registryLister {
	return func(context.Context, client.Client) ([]string, error) {
		*calls++
		return nil, err
	}
}

func crateComponent(t *testing.T, name string, props map[string]interface{}) common.ApplicationComponent {
	t.Helper()
	return common.ApplicationComponent{Name: name, Type: ComponentType, Properties: rawProps(t, props)}
}

func TestValidateComponents(t *testing.T) {
	testCases := map[string]struct {
		components []common.ApplicationComponent
		lister     func(calls *int) registryLister
		wantFields []string
		wantReads  int
	}{
		"non-crate components are ignored": {
			components: []common.ApplicationComponent{
				{Name: "api", Type: "webservice"},
				{Name: "addon", Type: "addon", Properties: rawProps(t, map[string]interface{}{"registry": "my-git"})},
			},
			lister: func(calls *int) registryLister { return registries(calls, "my-git") },
		},
		"a crate component naming no registry needs no cluster read": {
			components: []common.ApplicationComponent{
				crateComponent(t, "kit", map[string]interface{}{"crate": "widget-kit", "version": "1.0.0"}),
			},
			lister: func(calls *int) registryLister { return registries(calls, "my-git") },
		},
		"a component with no properties at all is accepted": {
			components: []common.ApplicationComponent{{Name: "kit", Type: ComponentType}},
		},
		"empty properties are accepted": {
			components: []common.ApplicationComponent{{Name: "kit", Type: ComponentType, Properties: &runtime.RawExtension{}}},
		},
		"properties that do not decode are rejected": {
			components: []common.ApplicationComponent{
				crateComponent(t, "kit", map[string]interface{}{"crate": map[string]interface{}{"not": "a string"}}),
			},
			wantFields: []string{"spec.components[0].properties"},
		},
		"a numeric version does not decode into the version string": {
			components: []common.ApplicationComponent{
				crateComponent(t, "kit", map[string]interface{}{"crate": "widget-kit", "version": 2}),
			},
			wantFields: []string{"spec.components[0].properties"},
		},
		// The definition reads only the exact keys; encoding/json fills the struct
		// from the last key in any case, so these check the exact one.
		"a version is checked under its exact key": {
			components: []common.ApplicationComponent{{Name: "kit", Type: ComponentType, Properties: &runtime.RawExtension{
				Raw: []byte(`{"crate":"widget-kit","version":"bad","Version":"1.0.0"}`)}}},
			wantFields: []string{"spec.components[0].properties.version"},
		},
		"a registry is checked under its exact key": {
			components: []common.ApplicationComponent{{Name: "kit", Type: ComponentType, Properties: &runtime.RawExtension{
				Raw: []byte(`{"crate":"widget-kit","registry":"no-such-registry","Registry":"my-git"}`)}}},
			lister:     func(calls *int) registryLister { return registries(calls, "my-git") },
			wantFields: []string{"spec.components[0].properties.registry"},
			wantReads:  1,
		},
		"a differently-cased version or registry is not what the definition reads": {
			components: []common.ApplicationComponent{
				crateComponent(t, "kit", map[string]interface{}{"crate": "widget-kit", "Version": "bad", "Registry": "oci://example.com/x"}),
			},
		},
		"a namespace property is forbidden": {
			components: []common.ApplicationComponent{
				crateComponent(t, "kit", map[string]interface{}{"crate": "widget-kit", "namespace": "kit-tenant"}),
			},
			wantFields: []string{"spec.components[0].properties.namespace"},
		},
		"an empty namespace property is still forbidden": {
			components: []common.ApplicationComponent{
				crateComponent(t, "kit", map[string]interface{}{"crate": "widget-kit", "namespace": ""}),
			},
			wantFields: []string{"spec.components[0].properties.namespace"},
		},
		"a null namespace property is still forbidden": {
			components: []common.ApplicationComponent{
				crateComponent(t, "kit", map[string]interface{}{"crate": "widget-kit", "namespace": nil}),
			},
			wantFields: []string{"spec.components[0].properties.namespace"},
		},
		"an OCI registry is accepted": {
			components: []common.ApplicationComponent{
				crateComponent(t, "kit", map[string]interface{}{"crate": "widget-kit", "registry": "ecr-crates"}),
			},
			lister:    func(calls *int) registryLister { return registries(calls, "ecr-crates", "my-lab") },
			wantReads: 1,
		},
		"an unknown registry name is rejected": {
			components: []common.ApplicationComponent{
				crateComponent(t, "kit", map[string]interface{}{"crate": "widget-kit", "registry": "no-such-registry"}),
			},
			lister:     func(calls *int) registryLister { return registries(calls, "my-git") },
			wantFields: []string{"spec.components[0].properties.registry"},
			wantReads:  1,
		},
		"a git registry is accepted": {
			components: []common.ApplicationComponent{
				crateComponent(t, "kit", map[string]interface{}{"crate": "widget-kit", "registry": "my-git"}),
			},
			lister:    func(calls *int) registryLister { return registries(calls, "my-git") },
			wantReads: 1,
		},
		"the ConfigMap is read once for many components": {
			components: []common.ApplicationComponent{
				crateComponent(t, "a", map[string]interface{}{"crate": "a", "registry": "ecr"}),
				crateComponent(t, "b", map[string]interface{}{"crate": "b", "registry": "my-git"}),
				{Name: "api", Type: "webservice"},
				crateComponent(t, "c", map[string]interface{}{"crate": "c", "registry": "my-gitee"}),
				crateComponent(t, "d", map[string]interface{}{"crate": "d"}),
			},
			lister:     func(calls *int) registryLister { return registries(calls, "ecr", "my-git") },
			wantFields: []string{"spec.components[3].properties.registry"},
			wantReads:  1,
		},
		"a failed registry read fails open, once": {
			components: []common.ApplicationComponent{
				crateComponent(t, "a", map[string]interface{}{"crate": "a", "registry": "my-git"}),
				crateComponent(t, "b", map[string]interface{}{"crate": "b", "registry": "my-git"}),
			},
			lister:    func(calls *int) registryLister { return failingRegistries(calls, errors.New("configmap unreadable")) },
			wantReads: 1,
		},
		"a bad component does not hide a good one's registry check": {
			components: []common.ApplicationComponent{
				crateComponent(t, "broken", map[string]interface{}{"version": []string{"1", "2"}}),
				crateComponent(t, "kit", map[string]interface{}{"crate": "widget-kit", "registry": "my-git"}),
			},
			lister:     func(calls *int) registryLister { return registries(calls, "ecr") },
			wantFields: []string{"spec.components[0].properties", "spec.components[1].properties.registry"},
			wantReads:  1,
		},
	}

	for name, tc := range testCases {
		t.Run(name, func(t *testing.T) {
			calls := 0
			v := NewValidator(nil)
			if tc.lister != nil {
				v.listRegistries = tc.lister(&calls)
			} else {
				v.listRegistries = failingRegistries(&calls, errors.New("must not be read"))
			}
			app := &v1beta1.Application{Spec: v1beta1.ApplicationSpec{Components: tc.components}}

			errs := v.ValidateComponents(context.Background(), app)

			var fields []string
			for _, e := range errs {
				fields = append(fields, e.Field)
			}
			assert.Equal(t, tc.wantFields, fields)
			assert.Equal(t, tc.wantReads, calls, "registry ConfigMap reads")
		})
	}
}

func TestValidateComponentsExplainsTheRemovedNamespaceProperty(t *testing.T) {
	v := NewValidator(nil)
	app := &v1beta1.Application{Spec: v1beta1.ApplicationSpec{Components: []common.ApplicationComponent{
		crateComponent(t, "kit", map[string]interface{}{"crate": "widget-kit", "namespace": "kit-tenant"}),
	}}}

	errs := v.ValidateComponents(context.Background(), app)
	require.Len(t, errs, 1)
	assert.Equal(t, field.ErrorTypeForbidden, errs[0].Type)
	assert.Contains(t, errs[0].Detail, "namespace of the Application that installs it")
}

func TestValidateComponentsCatchesTheRemovedNamespacePropertyInAnyCase(t *testing.T) {
	v := NewValidator(nil)
	app := &v1beta1.Application{Spec: v1beta1.ApplicationSpec{Components: []common.ApplicationComponent{
		crateComponent(t, "kit", map[string]interface{}{"crate": "widget-kit", "Namespace": "kit-tenant"}),
	}}}

	errs := v.ValidateComponents(context.Background(), app)
	require.Len(t, errs, 1, "a differently-cased key must not bypass the removed-property check")
	assert.Equal(t, field.ErrorTypeForbidden, errs[0].Type)
	assert.Contains(t, errs[0].Detail, "namespace of the Application that installs it")
}

// TestValidateComponentsReportsTheConfiguredRegistries covers GWCP-110569: an
// unconfigured crate registry is rejected at admission, with a message
// listing the registries that are configured -- the same feedback the addon
// validator already gives for the same mistake.
func TestValidateComponentsReportsTheConfiguredRegistries(t *testing.T) {
	calls := 0
	v := NewValidator(nil)
	v.listRegistries = registries(&calls, "ecr-crates", "my-lab")
	app := &v1beta1.Application{Spec: v1beta1.ApplicationSpec{Components: []common.ApplicationComponent{
		{Name: "api", Type: "webservice"},
		crateComponent(t, "kit", map[string]interface{}{"crate": "widget-kit", "registry": "no-such-registry"}),
	}}}

	errs := v.ValidateComponents(context.Background(), app)

	require.Len(t, errs, 1)
	assert.Equal(t, "spec.components[1].properties.registry", errs[0].Field)
	assert.Equal(t, "no-such-registry", errs[0].BadValue)
	assert.Contains(t, errs[0].Detail, "ecr-crates")
	assert.Contains(t, errs[0].Detail, "my-lab")
}

func TestValidateComponentsRedactsUndecodableProperties(t *testing.T) {
	v := NewValidator(nil)
	app := &v1beta1.Application{Spec: v1beta1.ApplicationSpec{Components: []common.ApplicationComponent{
		{Name: "kit", Type: ComponentType, Properties: &runtime.RawExtension{Raw: []byte(`{"crate": "secret-token-abc"`)}},
	}}}

	errs := v.ValidateComponents(context.Background(), app)
	require.Len(t, errs, 1)
	assert.Equal(t, "<redacted>", errs[0].BadValue, "raw properties may carry credentials and are not echoed")
	assert.Contains(t, errs[0].Detail, "cannot be decoded as crate component properties")
}

// TestValidatorReadsBothRegistryLists runs the production lister against a
// fake API server: a crate names a crate registry or an addon registry, of
// any source kind.
func TestValidatorReadsBothRegistryLists(t *testing.T) {
	records := map[string]component.Registry{
		"my-lab": {Name: "my-lab", Gitlab: &component.GitlabAddonSource{URL: "https://gitlab.example.com", Repo: "team/crates"}},
		"ecr":    {Name: "ecr", Helm: &component.HelmSource{URL: "oci://123.dkr.ecr.us-west-2.amazonaws.com/crate"}},
	}
	raw, err := json.Marshal(records)
	require.NoError(t, err)
	crateCM := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: pkgcrate.CrateRegistryConfigMap, Namespace: velatypes.DefaultKubeVelaNS},
		Data:       map[string]string{"registries": string(raw)},
	}
	addonRaw, err := json.Marshal(map[string]component.Registry{
		"museum": {Name: "museum", Helm: &component.HelmSource{URL: "http://charts.example.com"}},
	})
	require.NoError(t, err)
	addonCM := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: "vela-addon-registry", Namespace: velatypes.DefaultKubeVelaNS},
		Data:       map[string]string{"registries": string(addonRaw)},
	}

	scheme := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(scheme))
	cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(crateCM, addonCM).Build()
	v := NewValidator(cli)

	app := &v1beta1.Application{Spec: v1beta1.ApplicationSpec{Components: []common.ApplicationComponent{
		crateComponent(t, "lab", map[string]interface{}{"crate": "widget-kit", "registry": "my-lab"}),
		crateComponent(t, "ecr", map[string]interface{}{"crate": "widget-kit", "registry": "ecr"}),
		crateComponent(t, "museum", map[string]interface{}{"crate": "widget-kit", "registry": "museum"}),
	}}}
	assert.Empty(t, v.ValidateComponents(context.Background(), app))

	t.Run("no registry ConfigMap at all rejects any named registry", func(t *testing.T) {
		empty := NewValidator(fake.NewClientBuilder().WithScheme(scheme).Build())
		errs := empty.ValidateComponents(context.Background(), app)
		require.Len(t, errs, 3, "nothing is configured, so every named registry is unknown")
	})
}

// TestValidatorRejectsAnUnconfiguredRegistryThroughTheRealConfigMap is
// TestValidatorReadsBothRegistryLists's sibling for GWCP-110569: the
// unknown-name rejection has to work through the real
// component.ListRegistryNames path, not just the stubbed seam the table
// test above exercises.
func TestValidatorRejectsAnUnconfiguredRegistryThroughTheRealConfigMap(t *testing.T) {
	records := map[string]component.Registry{
		"ecr-crates": {Name: "ecr-crates", Helm: &component.HelmSource{URL: "oci://123.dkr.ecr.us-west-2.amazonaws.com/crate"}},
	}
	raw, err := json.Marshal(records)
	require.NoError(t, err)
	crateCM := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: pkgcrate.CrateRegistryConfigMap, Namespace: velatypes.DefaultKubeVelaNS},
		Data:       map[string]string{"registries": string(raw)},
	}

	scheme := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(scheme))
	cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(crateCM).Build()
	v := NewValidator(cli)

	app := &v1beta1.Application{Spec: v1beta1.ApplicationSpec{Components: []common.ApplicationComponent{
		crateComponent(t, "kit", map[string]interface{}{"crate": "widget-kit", "registry": "no-such-registry"}),
	}}}
	errs := v.ValidateComponents(context.Background(), app)

	require.Len(t, errs, 1)
	assert.Equal(t, "spec.components[0].properties.registry", errs[0].Field)
	assert.Equal(t, "no-such-registry", errs[0].BadValue)
	assert.Contains(t, errs[0].Detail, "ecr-crates")
}

func TestValidateComponentsRefusesAnAddress(t *testing.T) {
	for name, tc := range map[string]struct {
		props map[string]interface{}
		field string
	}{
		"an oci property":      {map[string]interface{}{"crate": "kit", "oci": map[string]interface{}{"ref": "ghcr.io/org/kit"}}, "spec.components[0].properties.oci"},
		"a git property":       {map[string]interface{}{"crate": "kit", "git": map[string]interface{}{"url": "https://github.com/org/kit"}}, "spec.components[0].properties.git"},
		"a registry as a URL":  {map[string]interface{}{"crate": "kit", "registry": "oci://ghcr.io/org/crates"}, "spec.components[0].properties.registry"},
		"a registry as a host": {map[string]interface{}{"crate": "kit", "registry": "ghcr.io/org/crates"}, "spec.components[0].properties.registry"},
	} {
		t.Run(name, func(t *testing.T) {
			calls := 0
			v := NewValidator(nil)
			v.listRegistries = failingRegistries(&calls, errors.New("must not be read"))
			app := &v1beta1.Application{Spec: v1beta1.ApplicationSpec{Components: []common.ApplicationComponent{
				crateComponent(t, "kit", tc.props),
			}}}
			errs := v.ValidateComponents(context.Background(), app)
			require.Len(t, errs, 1)
			assert.Equal(t, tc.field, errs[0].Field)
			assert.Contains(t, errs[0].Detail, "vela crate registry add")
			assert.Zero(t, calls, "an address is refused without reading the registries")
		})
	}
}

func TestValidateComponentsChecksTheVersion(t *testing.T) {
	v := NewValidator(nil)
	app := &v1beta1.Application{Spec: v1beta1.ApplicationSpec{Components: []common.ApplicationComponent{
		crateComponent(t, "a", map[string]interface{}{"crate": "a", "version": "~1.2.0"}),
		crateComponent(t, "b", map[string]interface{}{"crate": "b", "version": "1.2.0"}),
		crateComponent(t, "c", map[string]interface{}{"crate": "c", "version": "v1.2.0"}),
	}}}
	errs := v.ValidateComponents(context.Background(), app)
	require.Len(t, errs, 1)
	assert.Equal(t, "spec.components[2].properties.version", errs[0].Field)
	assert.Contains(t, errs[0].Detail, "exact version or a range")
}

// The name a crate component installs must be a lowercase DNS label: crate
// when it is set, even to "", and otherwise the component's name. Each is
// refused once, on the field that sets it, with the name capped.
func TestValidateComponentsChecksTheCrateName(t *testing.T) {
	v := NewValidator(nil)
	long := strings.Repeat("y", 5000)
	app := &v1beta1.Application{Spec: v1beta1.ApplicationSpec{Components: []common.ApplicationComponent{
		crateComponent(t, "a", map[string]interface{}{"crate": "widget"}),
		crateComponent(t, "b", map[string]interface{}{"crate": "x too many requests"}),
		crateComponent(t, "c", map[string]interface{}{"version": "1.0.0"}),
		crateComponent(t, "d", map[string]interface{}{"crate": ""}),
		crateComponent(t, "My_App", map[string]interface{}{"version": "1.0.0"}),
		crateComponent(t, "My_Other", map[string]interface{}{"crate": "widget"}),
		crateComponent(t, "f", map[string]interface{}{"crate": long}),
		// The definition reads only "crate"; "Crate" leaves the default, the component's name.
		crateComponent(t, "g", map[string]interface{}{"Crate": "Bad_Name"}),
		crateComponent(t, "My_Third", map[string]interface{}{"Crate": "widget"}),
	}}}
	errs := v.ValidateComponents(context.Background(), app)
	fields := []string{}
	for _, e := range errs {
		fields = append(fields, e.Field)
		assert.Contains(t, e.Detail, "lowercase DNS label")
		assert.Less(t, len(fmt.Sprint(e.BadValue)), 100, "the name is capped")
		assert.NotContains(t, e.Detail, "yyyy", "the detail does not repeat the name")
	}
	assert.Equal(t, []string{
		"spec.components[1].properties.crate",
		"spec.components[3].properties.crate",
		"spec.components[4].name",
		"spec.components[6].properties.crate",
		"spec.components[8].name",
	}, fields)
}
