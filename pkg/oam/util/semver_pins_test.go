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

package util_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/oam/util"
)

// pinsClient holds cm-comp, which sets spec.version and has revisions from before it did, and
// webservice, which never set one. Each revision carries its own name in an annotation.
func pinsClient(t *testing.T) client.Client {
	t.Helper()
	scheme := runtime.NewScheme()
	require.NoError(t, v1beta1.AddToScheme(scheme))
	def := func(name, version string) *v1beta1.ComponentDefinition {
		return &v1beta1.ComponentDefinition{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: oam.SystemDefinitionNamespace},
			Spec:       v1beta1.ComponentDefinitionSpec{Version: version},
		}
	}
	rev := func(defName, version, revName string, number int64) *v1beta1.DefinitionRevision {
		embedded := def(defName, version)
		embedded.Annotations = map[string]string{"revision": revName}
		return &v1beta1.DefinitionRevision{
			ObjectMeta: metav1.ObjectMeta{Name: revName, Namespace: oam.SystemDefinitionNamespace,
				Labels: map[string]string{oam.LabelComponentDefinitionName: defName}},
			Spec: v1beta1.DefinitionRevisionSpec{Revision: number, DefinitionType: common.ComponentType,
				ComponentDefinition: *embedded},
		}
	}
	return fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		def("cm-comp", "2.0.0"),
		rev("cm-comp", "", "cm-comp-v1", 1),
		rev("cm-comp", "1.0.0", "cm-comp-v1.0.0", 2),
		rev("cm-comp", "1.0.1", "cm-comp-v1.0.1", 3),
		rev("cm-comp", "1.2.0", "cm-comp-v1.2.0", 4),
		rev("cm-comp", "1.3.0-beta.1", "cm-comp-v1.3.0-beta.1", 5),
		rev("cm-comp", "2.0.0", "cm-comp-v2.0.0", 6),
		def("webservice", ""),
		rev("webservice", "", "webservice-v1", 1),
		rev("webservice", "", "webservice-v2", 2),
	).Build()
}

// readerOnly hides everything of a client but its reads, as an API reader does.
type readerOnly struct{ client.Reader }

func setSemverPins(t *testing.T, on bool) {
	t.Helper()
	orig := oam.SemverDefinitionPins
	oam.SemverDefinitionPins = on
	t.Cleanup(func() { oam.SemverDefinitionPins = orig })
}

// resolve returns the revision a type loads, by the name the fixture stamped on it.
func resolve(t *testing.T, cli client.Client, typ string, annotations map[string]string) (string, error) {
	t.Helper()
	def := new(v1beta1.ComponentDefinition)
	if err := util.GetCapabilityDefinition(context.Background(), cli, def, typ, annotations); err != nil {
		return "", err
	}
	return def.Annotations["revision"], nil
}

func TestSemverDefinitionPins(t *testing.T) {
	cli := pinsClient(t)
	autoUpdate := map[string]string{oam.AnnotationAutoUpdate: "true"}

	t.Run("on, a definition with spec.version reads @v as a version", func(t *testing.T) {
		setSemverPins(t, true)
		for typ, want := range map[string]string{
			"cm-comp@v1":            "cm-comp-v1.2.0",
			"cm-comp@v1.0":          "cm-comp-v1.0.1",
			"cm-comp@v1.0.0":        "cm-comp-v1.0.0",
			"cm-comp@v2":            "cm-comp-v2.0.0",
			"cm-comp@v1.3.0-beta.1": "cm-comp-v1.3.0-beta.1",
		} {
			got, err := resolve(t, cli, typ, nil)
			require.NoError(t, err, typ)
			assert.Equal(t, want, got, typ)
			got, err = resolve(t, cli, typ, autoUpdate)
			require.NoError(t, err, typ)
			assert.Equal(t, want, got, "%s with auto-update", typ)
		}
	})

	t.Run("on, a version that matches nothing is an error naming it", func(t *testing.T) {
		setSemverPins(t, true)
		for _, typ := range []string{"cm-comp@v3", "cm-comp@v1.1", "cm-comp@v1.0.9"} {
			_, err := resolve(t, cli, typ, nil)
			require.Error(t, err, typ)
			assert.Contains(t, err.Error(), "cm-comp", typ)
		}
	})

	t.Run("on, an @v that is not a version is an error", func(t *testing.T) {
		setSemverPins(t, true)
		for _, typ := range []string{"cm-comp@vx", "cm-comp@v1.x", "cm-comp@v1..0"} {
			_, err := resolve(t, cli, typ, nil)
			require.Error(t, err, typ)
			assert.Contains(t, err.Error(), "version", typ)
		}
	})

	t.Run("on, a definition without spec.version reads @v as a revision", func(t *testing.T) {
		setSemverPins(t, true)
		got, err := resolve(t, cli, "webservice@v1", nil)
		require.NoError(t, err)
		assert.Equal(t, "webservice-v1", got)
	})

	t.Run("on, a numbered revision from before spec.version is not a version", func(t *testing.T) {
		setSemverPins(t, true)
		scheme := runtime.NewScheme()
		require.NoError(t, v1beta1.AddToScheme(scheme))
		labels := map[string]string{oam.LabelComponentDefinitionName: "late"}
		rev := func(name, version string) *v1beta1.DefinitionRevision {
			return &v1beta1.DefinitionRevision{
				ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: oam.SystemDefinitionNamespace, Labels: labels},
				Spec: v1beta1.DefinitionRevisionSpec{DefinitionType: common.ComponentType,
					ComponentDefinition: v1beta1.ComponentDefinition{
						ObjectMeta: metav1.ObjectMeta{Name: "late", Annotations: map[string]string{"revision": name}},
						Spec:       v1beta1.ComponentDefinitionSpec{Version: version}}},
			}
		}
		late := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
			&v1beta1.ComponentDefinition{ObjectMeta: metav1.ObjectMeta{Name: "late", Namespace: oam.SystemDefinitionNamespace},
				Spec: v1beta1.ComponentDefinitionSpec{Version: "2.0.0"}},
			rev("late-v1", ""), rev("late-v2.0.0", "2.0.0"),
		).Build()
		_, err := resolve(t, late, "late@v1", nil)
		require.Error(t, err, "late-v1 is revision 1, not release 1.0.0")
		got, err := resolve(t, late, "late@v2", nil)
		require.NoError(t, err)
		assert.Equal(t, "late-v2.0.0", got)
	})

	t.Run("a reader that is not a full client", func(t *testing.T) {
		setSemverPins(t, false)
		def := new(v1beta1.ComponentDefinition)
		err := util.GetCapabilityDefinition(context.Background(), readerOnly{cli}, def, "cm-comp@v1.0", autoUpdate)
		require.NoError(t, err)
		assert.Equal(t, "cm-comp-v1.0.1", def.Annotations["revision"])
	})

	t.Run("off, resolution is as before", func(t *testing.T) {
		setSemverPins(t, false)
		got, err := resolve(t, cli, "cm-comp@v1", nil)
		require.NoError(t, err)
		assert.Equal(t, "cm-comp-v1", got, "the numbered revision")
		got, err = resolve(t, cli, "cm-comp@v1", autoUpdate)
		require.NoError(t, err)
		assert.Equal(t, "cm-comp-v1", got, "an exact name wins over the range")
		_, err = resolve(t, cli, "cm-comp@v1.0", nil)
		assert.Error(t, err, "a partial version needs auto-update")
		got, err = resolve(t, cli, "cm-comp@v1.0", autoUpdate)
		require.NoError(t, err)
		assert.Equal(t, "cm-comp-v1.0.1", got)
	})
}
