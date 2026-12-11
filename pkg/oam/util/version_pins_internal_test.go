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

package util

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/oam"
)

func TestVersionParts(t *testing.T) {
	for written, want := range map[string][]int64{
		"v1":              {1},
		"v1.2":            {1, 2},
		"v1.2.3":          {1, 2, 3},
		"v1.2.3-beta.1":   {1, 2, 3},
		"v1.2.3+build.7":  {1, 2, 3},
		"v1.2.3-rc.1+b.2": {1, 2, 3},
	} {
		got, ok := versionParts(written)
		require.True(t, ok, written)
		assert.Equal(t, want, got, written)
	}
	for _, written := range []string{"1.2.3", "v", "vx", "v1.x", "v1..0", "v1.2.3.4", "v1-beta.1", "v1.2+build"} {
		_, ok := versionParts(written)
		assert.False(t, ok, written)
	}
}

func TestDefinitionSpecVersion(t *testing.T) {
	for _, def := range []client.Object{
		&v1beta1.ComponentDefinition{Spec: v1beta1.ComponentDefinitionSpec{Version: "1.0.0"}},
		&v1beta1.TraitDefinition{Spec: v1beta1.TraitDefinitionSpec{Version: "1.0.0"}},
		&v1beta1.PolicyDefinition{Spec: v1beta1.PolicyDefinitionSpec{Version: "1.0.0"}},
		&v1beta1.WorkflowStepDefinition{Spec: v1beta1.WorkflowStepDefinitionSpec{Version: "1.0.0"}},
		&v1beta1.SourceDefinition{Spec: v1beta1.SourceDefinitionSpec{Version: "1.0.0"}},
	} {
		assert.Equal(t, "1.0.0", definitionSpecVersion(def), "%T", def)
	}
	assert.Equal(t, "", definitionSpecVersion(&v1beta1.Application{}), "not a definition")
}

func TestVersionRevisionName(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, v1beta1.AddToScheme(scheme))
	live := &v1beta1.TraitDefinition{
		ObjectMeta: metav1.ObjectMeta{Name: "scaler", Namespace: oam.SystemDefinitionNamespace},
		Spec:       v1beta1.TraitDefinitionSpec{Version: "1.2.0"},
	}
	rev := func(name string, kind common.DefinitionType) *v1beta1.DefinitionRevision {
		return &v1beta1.DefinitionRevision{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: oam.SystemDefinitionNamespace,
				Labels: map[string]string{oam.LabelTraitDefinitionName: "scaler"}},
			Spec: v1beta1.DefinitionRevisionSpec{DefinitionType: kind},
		}
	}
	ctx := context.Background()
	resolve := func(cli client.Reader, written string) (string, bool, error) {
		return versionRevisionName(ctx, cli, new(v1beta1.TraitDefinition), "scaler", "scaler@"+written, common.TraitType)
	}

	t.Run("a release of the same kind", func(t *testing.T) {
		cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(live,
			rev("scaler-v1.2.0", common.TraitType), rev("scaler-v1.9.0", common.ComponentType),
			rev("scaler-vnext.0.0", common.TraitType)).Build()
		name, versioned, err := resolve(cli, "v1")
		require.NoError(t, err)
		assert.True(t, versioned)
		assert.Equal(t, "scaler-v1.2.0", name, "a revision of another kind or not a version is skipped")
	})

	t.Run("an invalid pre-release", func(t *testing.T) {
		cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(live).Build()
		_, _, err := resolve(cli, "v1.2.3-be_ta")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "is not a version")
	})

	t.Run("a definition that is not found reads @v as a revision", func(t *testing.T) {
		cli := fake.NewClientBuilder().WithScheme(scheme).Build()
		_, versioned, err := resolve(cli, "v1")
		require.NoError(t, err)
		assert.False(t, versioned)
	})

	boom := errors.New("boom")
	t.Run("a failed read of the definition", func(t *testing.T) {
		cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(live).WithInterceptorFuncs(interceptor.Funcs{
			Get: func(context.Context, client.WithWatch, client.ObjectKey, client.Object, ...client.GetOption) error {
				return boom
			},
		}).Build()
		_, _, err := resolve(cli, "v1")
		assert.ErrorIs(t, err, boom)
	})

	t.Run("a failed list of the revisions", func(t *testing.T) {
		cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(live).WithInterceptorFuncs(interceptor.Funcs{
			List: func(context.Context, client.WithWatch, client.ObjectList, ...client.ListOption) error {
				return boom
			},
		}).Build()
		_, _, err := resolve(cli, "v1.2")
		assert.ErrorIs(t, err, boom)
	})
}
