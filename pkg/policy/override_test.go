/*
Copyright 2021 The KubeVela Authors.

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

package policy

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	v1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	oamutil "github.com/oam-dev/kubevela/pkg/oam/util"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/crate/naming"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/utils/common"
)

func TestParseOverridePolicyRelatedDefinitions(t *testing.T) {
	cli := fake.NewClientBuilder().WithScheme(common.Scheme).WithObjects(&v1beta1.ComponentDefinition{
		ObjectMeta: v1.ObjectMeta{Name: "comp", Namespace: oam.SystemDefinitionNamespace},
	}, &v1beta1.TraitDefinition{
		ObjectMeta: v1.ObjectMeta{Name: "trait", Namespace: "test"},
	}, &v1beta1.ComponentDefinition{
		ObjectMeta: v1.ObjectMeta{Name: "kit-v1-box", Namespace: oam.SystemDefinitionNamespace},
	}, &v1beta1.TraitDefinition{
		ObjectMeta: v1.ObjectMeta{Name: "kit-v1-tag", Namespace: oam.SystemDefinitionNamespace},
	}).Build()
	r := require.New(t)
	getDef := func(ctx context.Context, cli client.Reader, obj client.Object, typeName string, _ types.CapType, _ map[string]string) error {
		return oamutil.GetDefinition(ctx, cli, obj, naming.DefinitionNameOf(typeName))
	}
	ctx := oamutil.SetNamespaceInCtx(context.Background(), "test")
	testCases := map[string]struct {
		Policy        v1beta1.AppPolicy
		ComponentDefs []*v1beta1.ComponentDefinition
		TraitDefs     []*v1beta1.TraitDefinition
		Error         string
	}{
		"normal": {
			Policy:        v1beta1.AppPolicy{Properties: &runtime.RawExtension{Raw: []byte(`{"components":[{"type":"comp","traits":[{"type":"trait"}]}]}`)}},
			ComponentDefs: []*v1beta1.ComponentDefinition{{ObjectMeta: v1.ObjectMeta{Name: "comp", Namespace: oam.SystemDefinitionNamespace}}},
			TraitDefs:     []*v1beta1.TraitDefinition{{ObjectMeta: v1.ObjectMeta{Name: "trait", Namespace: "test"}}},
		},
		"crate-references": {
			Policy:        v1beta1.AppPolicy{Properties: &runtime.RawExtension{Raw: []byte(`{"components":[{"type":"kit/v1/box","traits":[{"type":"kit/v1/tag"}]}]}`)}},
			ComponentDefs: []*v1beta1.ComponentDefinition{{ObjectMeta: v1.ObjectMeta{Name: "kit-v1-box", Namespace: oam.SystemDefinitionNamespace}}},
			TraitDefs:     []*v1beta1.TraitDefinition{{ObjectMeta: v1.ObjectMeta{Name: "kit-v1-tag", Namespace: oam.SystemDefinitionNamespace}}},
		},
		"invalid-override-policy": {
			Policy: v1beta1.AppPolicy{Properties: &runtime.RawExtension{Raw: []byte(`{bad value}`)}},
			Error:  "invalid override policy spec",
		},
		"comp-def-not-found": {
			Policy: v1beta1.AppPolicy{Properties: &runtime.RawExtension{Raw: []byte(`{"components":[{"type":"comp-404","traits":[{"type":"trait"}]}]}`)}},
			Error:  "failed to get component definition",
		},
		"trait-def-not-found": {
			Policy: v1beta1.AppPolicy{Properties: &runtime.RawExtension{Raw: []byte(`{"components":[{"type":"comp","traits":[{"type":"trait-404"}]}]}`)}},
			Error:  "failed to get trait definition",
		},
		"empty-policy": {
			Policy:        v1beta1.AppPolicy{Properties: nil},
			ComponentDefs: nil,
			TraitDefs:     nil,
			Error:         "have empty properties",
		},
	}
	for name, tt := range testCases {
		t.Run(name, func(t *testing.T) {
			compDefs, traitDefs, err := ParseOverridePolicyRelatedDefinitions(ctx, cli, getDef, tt.Policy, nil)
			if tt.Error != "" {
				r.NotNil(err)
				r.Contains(err.Error(), tt.Error)
			} else {
				r.NoError(err)
				r.Equal(len(tt.ComponentDefs), len(compDefs))
				for i := range tt.ComponentDefs {
					r.Equal(tt.ComponentDefs[i].Name, compDefs[i].Name)
					r.Equal(tt.ComponentDefs[i].Namespace, compDefs[i].Namespace)
				}
				r.Equal(len(tt.TraitDefs), len(traitDefs))
				for i := range tt.TraitDefs {
					r.Equal(tt.TraitDefs[i].Name, traitDefs[i].Name)
					r.Equal(tt.TraitDefs[i].Namespace, traitDefs[i].Namespace)
				}
			}
		})
	}
}

// The override's definitions are read with the Application's annotations, so
// app.oam.dev/autoUpdate resolves a pinned type as it does for the component.
func TestParseOverridePolicyRelatedDefinitionsPassesTheAnnotations(t *testing.T) {
	var got []map[string]string
	getDef := func(_ context.Context, _ client.Reader, _ client.Object, _ string, _ types.CapType, annotations map[string]string) error {
		got = append(got, annotations)
		return nil
	}
	annotations := map[string]string{oam.AnnotationAutoUpdate: "true"}
	policy := v1beta1.AppPolicy{Properties: &runtime.RawExtension{Raw: []byte(`{"components":[{"type":"comp@v1","traits":[{"type":"trait@v1"}]}]}`)}}
	_, _, err := ParseOverridePolicyRelatedDefinitions(context.Background(), nil, getDef, policy, annotations)
	require.NoError(t, err)
	require.Equal(t, []map[string]string{annotations, annotations}, got)
}
