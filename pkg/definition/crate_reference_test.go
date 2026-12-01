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

package definition

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/crate/naming"
	"github.com/oam-dev/kubevela/pkg/oam"
	common2 "github.com/oam-dev/kubevela/pkg/utils/common"
)

// The revisions of a crate-backed definition are found by its Form 3
// reference as well as by its object name.
func TestSearchDefinitionRevisionsTakesACrateReference(t *testing.T) {
	rev := &v1beta1.DefinitionRevision{
		ObjectMeta: metav1.ObjectMeta{Name: "kit-v1-web-v1", Namespace: "vela-system",
			Labels: map[string]string{oam.LabelComponentDefinitionName: "kit-v1-web"}},
		Spec: v1beta1.DefinitionRevisionSpec{Revision: 1, DefinitionType: common.ComponentType},
	}
	cli := fake.NewClientBuilder().WithScheme(common2.Scheme).WithObjects(rev).Build()
	for _, name := range []string{"kit/v1/web", "kit-v1-web"} {
		got, err := SearchDefinitionRevisions(context.Background(), cli, "", name, "", 0)
		require.NoError(t, err, name)
		require.Len(t, got, 1, name)
		assert.Equal(t, "kit-v1-web-v1", got[0].Name)
	}
}

// A crate-backed definition's Form 3 reference is read from its identity, and
// only when every part of that identity agrees.
func TestCrateReference(t *testing.T) {
	stamped := func(crate, apiVersion, name string) *unstructured.Unstructured {
		u := &unstructured.Unstructured{Object: map[string]interface{}{
			"spec": map[string]interface{}{"crate": crate, "apiVersion": apiVersion},
		}}
		u.SetName(naming.DefinitionName(crate, apiVersion, name))
		u.SetLabels(naming.IdentityLabels(crate, apiVersion, name))
		u.SetAnnotations(map[string]string{naming.AnnoFullNameKey: naming.FullName(crate, apiVersion, name)})
		return u
	}
	ref, ok := CrateReference(stamped("kit", "v1alpha1", "web"))
	assert.True(t, ok)
	assert.Equal(t, "kit/v1alpha1/web", ref)

	plain := &unstructured.Unstructured{Object: map[string]interface{}{"spec": map[string]interface{}{}}}
	plain.SetName("web")
	_, ok = CrateReference(plain)
	assert.False(t, ok, "a definition outside any crate has no reference")

	broken := stamped("kit", "v1", "web")
	broken.SetName("other")
	_, ok = CrateReference(broken)
	assert.False(t, ok, "an inconsistent identity has no reference")
}
