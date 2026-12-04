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

package appkeeper

import (
	"testing"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/oam"
)

func TestTakesOverReleasedCopy(t *testing.T) {
	marks := func() map[string]string {
		return map[string]string{
			oam.LabelAppComponent:    "distribute-db",
			types.LabelConfigCatalog: types.CatalogConfigDistribution,
			types.LabelConfigType:    "db",
		}
	}
	distribution := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{
		Name: "distribute-db", Namespace: "default",
		Labels: map[string]string{types.LabelConfigCatalog: types.CatalogConfigDistribution},
	}}
	manifest := &unstructured.Unstructured{}
	manifest.SetAPIVersion("v1")
	manifest.SetKind("Secret")
	manifest.SetName("db")
	manifest.SetLabels(marks())

	takeOver := takesOverReleasedCopy(distribution)
	require.NotNil(t, takeOver)
	require.Nil(t, takesOverReleasedCopy(&v1beta1.Application{}), "only a distribution takes over")

	for name, tc := range map[string]struct {
		edit func(labels map[string]string)
		want bool
	}{
		"a released copy":              {func(map[string]string) {}, true},
		"owned":                        {func(l map[string]string) { l[oam.LabelOwnerName] = "distribute-db" }, false},
		"owned the old way":            {func(l map[string]string) { l[oam.LabelAppName] = "distribute-db" }, false},
		"another component":            {func(l map[string]string) { l[oam.LabelAppComponent] = "web" }, false},
		"no component":                 {func(l map[string]string) { delete(l, oam.LabelAppComponent) }, false},
		"another config type":          {func(l map[string]string) { l[types.LabelConfigType] = "cache" }, false},
		"not a distribution's catalog": {func(l map[string]string) { l[types.LabelConfigCatalog] = types.VelaCoreConfig }, false},
	} {
		t.Run(name, func(t *testing.T) {
			labels := marks()
			tc.edit(labels)
			existing := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "db", Labels: labels}}
			require.Equal(t, tc.want, takeOver(manifest, existing))
		})
	}
}
