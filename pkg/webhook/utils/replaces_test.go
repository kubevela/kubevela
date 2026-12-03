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
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	velatypes "github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/crate/naming"
	"github.com/oam-dev/kubevela/pkg/oam"
)

func replacesTrait(t *testing.T, ns, name string, olds ...string) *v1beta1.TraitDefinition {
	t.Helper()
	td := &v1beta1.TraitDefinition{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns, Labels: map[string]string{}}}
	if len(olds) > 0 {
		labels, value, err := naming.ReplacesStamp(olds)
		require.NoError(t, err)
		for k, v := range labels {
			td.Labels[k] = v
		}
		td.Annotations = map[string]string{naming.AnnoReplacesKey: value}
	}
	return td
}

func crateTrait(t *testing.T, ns, crate, line, name string, olds ...string) *v1beta1.TraitDefinition {
	td := replacesTrait(t, ns, naming.DefinitionName(crate, line, name), olds...)
	for k, v := range naming.IdentityLabels(crate, line, name) {
		td.Labels[k] = v
	}
	if td.Annotations == nil {
		td.Annotations = map[string]string{}
	}
	td.Annotations[naming.AnnoFullNameKey] = naming.FullName(crate, line, name)
	td.Spec.Crate, td.Spec.APIVersion = crate, line
	return td
}

func installedBy(obj client.Object, app string) client.Object {
	l := obj.GetLabels()
	l[oam.LabelAppName], l[oam.LabelAppNamespace] = app, oam.SystemDefinitionNamespace
	obj.SetLabels(l)
	return obj
}

func replacesClient(t *testing.T, objs ...client.Object) client.Client {
	sc := runtime.NewScheme()
	require.NoError(t, v1beta1.AddToScheme(sc))
	return fake.NewClientBuilder().WithScheme(sc).WithObjects(objs...).Build()
}

func TestValidateReplaces(t *testing.T) {
	system := oam.SystemDefinitionNamespace
	cases := map[string]struct {
		obj     client.Object
		cluster []client.Object
		want    string
	}{
		"nothing replaced, nothing claimed": {obj: replacesTrait(t, system, "scaler")},
		"a claim on a name nobody has":      {obj: replacesTrait(t, system, "scaler-next", "scaler")},
		"labels and annotation disagree": {
			obj: func() client.Object {
				td := replacesTrait(t, system, "scaler-next", "scaler")
				td.Labels[naming.ReplacesLabel("sizer")] = "true"
				return td
			}(),
			want: "label replaces.definition.oam.dev/sizer matches no name in annotation definition.oam.dev/replaces",
		},
		"a label with no annotation": {
			obj: func() client.Object {
				td := replacesTrait(t, system, "scaler-next")
				td.Labels[naming.ReplacesLabel("sizer")] = "true"
				return td
			}(),
			want: "annotation definition.oam.dev/replaces is missing",
		},
		"a definition replacing its own name": {
			obj:  replacesTrait(t, system, "scaler", "scaler"),
			want: `TraitDefinition scaler replaces itself`,
		},
		"a crate definition replacing its own reference": {
			obj:  crateTrait(t, system, "kit", "v1", "scaler", "kit/v1/scaler"),
			want: `TraitDefinition kit/v1/scaler replaces itself`,
		},
		"a crate definition replacing its short name": {
			obj: crateTrait(t, system, "kit", "v1", "scaler", "scaler"),
		},
		"a claim on a name a definition has": {
			obj:     replacesTrait(t, system, "scaler-next", "scaler"),
			cluster: []client.Object{replacesTrait(t, system, "scaler")},
			want:    `TraitDefinition scaler-next replaces "scaler", which TraitDefinition vela-system/scaler is; one name names one definition`,
		},
		"a claim on a crate reference a definition has": {
			obj:     replacesTrait(t, system, "scaler-next", "kit/v1/scaler"),
			cluster: []client.Object{crateTrait(t, system, "kit", "v1", "scaler")},
			want:    `replaces "kit/v1/scaler", which TraitDefinition vela-system/kit-v1-scaler is`,
		},
		"a definition named what another replaces": {
			obj:     replacesTrait(t, system, "scaler"),
			cluster: []client.Object{replacesTrait(t, system, "scaler-next", "scaler")},
			want:    `TraitDefinition scaler is named "scaler", which TraitDefinition vela-system/scaler-next replaces; one name names one definition`,
		},
		"a crate definition whose reference another replaces": {
			obj:     crateTrait(t, system, "kit", "v1", "scaler"),
			cluster: []client.Object{replacesTrait(t, system, "scaler-next", "kit/v1/scaler")},
			want:    `TraitDefinition kit/v1/scaler is named "kit/v1/scaler", which TraitDefinition vela-system/scaler-next replaces`,
		},
		"another kind of the same name is no clash": {
			obj:     replacesTrait(t, system, "scaler-next", "scaler"),
			cluster: []client.Object{&v1beta1.ComponentDefinition{ObjectMeta: metav1.ObjectMeta{Name: "scaler", Namespace: system}}},
		},
		"another team's namespace is not visible to it": {
			obj:     replacesTrait(t, "team-a", "scaler-next", "scaler"),
			cluster: []client.Object{replacesTrait(t, "team-b", "scaler")},
		},
		"vela-system sees every namespace": {
			obj:     replacesTrait(t, system, "scaler-next", "scaler"),
			cluster: []client.Object{replacesTrait(t, "team-b", "scaler")},
			want:    "which TraitDefinition team-b/scaler is",
		},
		"a team definition sees vela-system": {
			obj:     replacesTrait(t, "team-a", "scaler"),
			cluster: []client.Object{replacesTrait(t, system, "scaler-next", "scaler")},
			want:    "which TraitDefinition vela-system/scaler-next replaces",
		},
		"an upgrade: the same Application installs both": {
			obj:     installedBy(replacesTrait(t, system, "scaler-next", "scaler"), "addon-kit"),
			cluster: []client.Object{installedBy(replacesTrait(t, system, "scaler"), "addon-kit")},
		},
		"a rollback: the same Application brings the old name back": {
			obj:     installedBy(replacesTrait(t, system, "scaler"), "crate-kit"),
			cluster: []client.Object{installedBy(replacesTrait(t, system, "scaler-next", "scaler"), "crate-kit")},
		},
		"another Application's definition still clashes": {
			obj:     installedBy(replacesTrait(t, system, "scaler-next", "scaler"), "addon-kit"),
			cluster: []client.Object{installedBy(replacesTrait(t, system, "scaler"), "addon-other")},
			want:    "which TraitDefinition vela-system/scaler is",
		},
		"the same owning Application": {
			obj: func() client.Object {
				td := replacesTrait(t, system, "scaler-next", "scaler")
				td.OwnerReferences = []metav1.OwnerReference{{APIVersion: "core.oam.dev/v1beta1", Kind: "Application", Name: "addon-kit", UID: "u1", Controller: ptr.To(true)}}
				return td
			}(),
			cluster: []client.Object{func() client.Object {
				td := replacesTrait(t, system, "scaler")
				td.OwnerReferences = []metav1.OwnerReference{{APIVersion: "core.oam.dev/v1beta1", Kind: "Application", Name: "addon-kit", UID: "u1", Controller: ptr.To(true)}}
				return td
			}()},
		},
		"pending for the Application that owns the other": {
			obj: func() client.Object {
				td := replacesTrait(t, system, "scaler-next", "scaler")
				td.Labels[oam.LabelAddonPending] = "addon-kit"
				return td
			}(),
			cluster: []client.Object{installedBy(replacesTrait(t, system, "scaler"), "addon-kit")},
		},
		"a name another definition already replaces": {
			obj:     replacesTrait(t, system, "kit-b", "kit-gone"),
			cluster: []client.Object{replacesTrait(t, system, "kit-a", "kit-gone")},
			want:    `TraitDefinition kit-b replaces "kit-gone", which TraitDefinition vela-system/kit-a already replaces; one name moves to one definition`,
		},
		"a name another team's definition replaces is no clash": {
			obj:     replacesTrait(t, "team-a", "kit-b", "kit-gone"),
			cluster: []client.Object{replacesTrait(t, "team-b", "kit-a", "kit-gone")},
		},
		"the same Application replacing a name twice across an upgrade": {
			obj:     installedBy(replacesTrait(t, system, "kit-b", "kit-gone"), "addon-kit"),
			cluster: []client.Object{installedBy(replacesTrait(t, system, "kit-a", "kit-gone"), "addon-kit")},
		},
		"an update of itself is no clash": {
			obj:     replacesTrait(t, system, "scaler-next", "scaler"),
			cluster: []client.Object{replacesTrait(t, system, "scaler-next", "scaler")},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			err := ValidateReplaces(context.Background(), replacesClient(t, tc.cluster...), tc.obj, velatypes.TypeTrait)
			if tc.want == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
		})
	}
}

// Without a client only the object itself is judged.
func TestValidateReplacesWithoutAClient(t *testing.T) {
	require.NoError(t, ValidateReplaces(context.Background(), nil, replacesTrait(t, "vela-system", "scaler-next", "scaler"), velatypes.TypeTrait))
	td := replacesTrait(t, "vela-system", "scaler-next", "scaler")
	delete(td.Annotations, naming.AnnoReplacesKey)
	require.Error(t, ValidateReplaces(context.Background(), nil, td, velatypes.TypeTrait))
}
