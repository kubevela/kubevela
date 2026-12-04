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
		Labels:      map[string]string{types.LabelConfigCatalog: types.CatalogConfigDistribution},
		Annotations: map[string]string{"config.oam.dev/distributed-by": "default/distribute-db"},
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
		meta func(existing *corev1.Secret)
		want bool
	}{
		"an owner reference": {func(map[string]string) {}, func(s *corev1.Secret) {
			s.OwnerReferences = []metav1.OwnerReference{{APIVersion: "v1", Kind: "ConfigMap", Name: "holder", UID: "holder-uid"}}
		}, false},
		"another namespace's distribution": {func(map[string]string) {}, func(s *corev1.Secret) {
			s.Annotations["config.oam.dev/distributed-by"] = "team/distribute-db"
		}, false},
		"made before copies named their distribution": {func(map[string]string) {}, func(s *corev1.Secret) {
			delete(s.Annotations, "config.oam.dev/distributed-by")
		}, false},
		"a released copy":              {func(map[string]string) {}, nil, true},
		"owned":                        {func(l map[string]string) { l[oam.LabelOwnerName] = "distribute-db" }, nil, false},
		"owned the old way":            {func(l map[string]string) { l[oam.LabelAppName] = "distribute-db" }, nil, false},
		"another component":            {func(l map[string]string) { l[oam.LabelAppComponent] = "web" }, nil, false},
		"no component":                 {func(l map[string]string) { delete(l, oam.LabelAppComponent) }, nil, false},
		"another config type":          {func(l map[string]string) { l[types.LabelConfigType] = "cache" }, nil, false},
		"not a distribution's catalog": {func(l map[string]string) { l[types.LabelConfigCatalog] = types.VelaCoreConfig }, nil, false},
	} {
		t.Run(name, func(t *testing.T) {
			labels := marks()
			tc.edit(labels)
			existing := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "db", Labels: labels,
				Annotations: map[string]string{"config.oam.dev/distributed-by": "default/distribute-db"}}}
			if tc.meta != nil {
				tc.meta(existing)
			}
			require.Equal(t, tc.want, takeOver(manifest, existing))
		})
	}
}
