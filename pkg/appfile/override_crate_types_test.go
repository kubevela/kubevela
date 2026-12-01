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

package appfile

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/oam"
)

// An override policy names its component and trait types as an Application
// does: a crate-backed definition only by its Form 3 reference.
func TestParsePoliciesResolvesOverrideTypesAsApplicationsDo(t *testing.T) {
	cli := resolutionClient(t,
		crateDefinitionOf(types.TypeComponentDefinition, oam.SystemDefinitionNamespace, "kit", "v1", "box"),
		crateDefinitionOf(types.TypeTrait, oam.SystemDefinitionNamespace, "kit", "v1", "tag"),
	)
	cases := map[string]struct {
		props   string
		want    string
		related []string
	}{
		"form 3": {
			props:   `{"components":[{"type":"kit/v1/box","traits":[{"type":"kit/v1/tag"}]}]}`,
			related: []string{"kit-v1-box", "kit-v1-tag"},
		},
		"stored component name": {
			props: `{"components":[{"type":"kit-v1-box"}]}`,
			want:  `type "kit-v1-box" resolves to crate-backed definition "kit-v1-box" (spec.crate="kit"); use {crate}/{apiVersion}/{name} (Form 3)`,
		},
		"bare component name": {
			props: `{"components":[{"type":"box"}]}`,
			want:  `no definition named "box"; crate-backed definitions of that name: kit/v1/box; use {crate}/{apiVersion}/{name} (Form 3)`,
		},
		"stored trait name": {
			props: `{"components":[{"traits":[{"type":"kit-v1-tag"}]}]}`,
			want:  `type "kit-v1-tag" resolves to crate-backed definition "kit-v1-tag" (spec.crate="kit"); use {crate}/{apiVersion}/{name} (Form 3)`,
		},
		"bare trait name": {
			props: `{"components":[{"traits":[{"type":"tag"}]}]}`,
			want:  `no definition named "tag"; crate-backed definitions of that name: kit/v1/tag; use {crate}/{apiVersion}/{name} (Form 3)`,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			app := &v1beta1.Application{
				ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: appNS},
				Spec: v1beta1.ApplicationSpec{Policies: []v1beta1.AppPolicy{{
					Name: "ov", Type: "override", Properties: &runtime.RawExtension{Raw: []byte(tc.props)},
				}}},
			}
			af := &Appfile{
				Name: app.Name, Namespace: app.Namespace, app: app,
				RelatedComponentDefinitions: map[string]*v1beta1.ComponentDefinition{},
				RelatedTraitDefinitions:     map[string]*v1beta1.TraitDefinition{},
			}
			err := NewApplicationParser(cli).parsePolicies(appCtx(), af)
			if tc.want != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tc.want)
				return
			}
			require.NoError(t, err)
			var got []string
			for n := range af.RelatedComponentDefinitions {
				got = append(got, n)
			}
			for n := range af.RelatedTraitDefinitions {
				got = append(got, n)
			}
			assert.ElementsMatch(t, tc.related, got)
		})
	}
}
