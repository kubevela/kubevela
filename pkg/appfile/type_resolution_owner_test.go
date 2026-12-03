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
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/oam"
)

// crateApplication is the crate Application of crate, recording lines.
func crateApplication(crate, lines string) *v1beta1.Application {
	return &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{
		Name: "crate-" + crate, Namespace: types.DefaultKubeVelaNS,
		Annotations: map[string]string{types.AnnoCrateLines: lines},
	}}
}

// appliedBy labels obj as applied by the Application name in vela-system.
func appliedBy(obj client.Object, name string) client.Object {
	labels := obj.GetLabels()
	labels[oam.LabelAppName], labels[oam.LabelAppNamespace] = name, types.DefaultKubeVelaNS
	obj.SetLabels(labels)
	return obj
}

func TestResolveCrateTypeForm3TrustsAStampOnlyFromTheCrateApplication(t *testing.T) {
	comp := types.TypeComponentDefinition
	const derived = "demo-store-v1-bucket"

	t.Run("applied by the crate Application in a line it records", func(t *testing.T) {
		cli := resolutionClient(t, crateApplication("demo-store", `{"v1":true}`),
			appliedBy(crateDefinitionOf(comp, appNS, "demo-store", "v1", "bucket"), "crate-demo-store"))
		got, err := ResolveCrateType(appCtx(), cli, "demo-store/v1/bucket", comp)
		require.NoError(t, err)
		assert.Equal(t, derived, got)
	})

	t.Run("written by hand beside a crate Application", func(t *testing.T) {
		cli := resolutionClient(t, crateApplication("demo-store", `{"v1":true}`),
			crateDefinitionOf(comp, appNS, "demo-store", "v9", "bucket"))
		_, err := ResolveCrateType(appCtx(), cli, "demo-store/v9/bucket", comp)
		require.Error(t, err)
		assert.Contains(t, err.Error(), `crate Application "crate-demo-store" did not apply it`)
	})

	t.Run("applied by another Application", func(t *testing.T) {
		cli := resolutionClient(t, crateApplication("demo-store", `{"v1":true}`),
			appliedBy(crateDefinitionOf(comp, appNS, "demo-store", "v1", "bucket"), "someone-else"))
		_, err := ResolveCrateType(appCtx(), cli, "demo-store/v1/bucket", comp)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "did not apply it")
	})

	t.Run("in a line the crate Application does not record", func(t *testing.T) {
		cli := resolutionClient(t, crateApplication("demo-store", `{"v1":true}`),
			appliedBy(crateDefinitionOf(comp, appNS, "demo-store", "v9", "bucket"), "crate-demo-store"))
		_, err := ResolveCrateType(appCtx(), cli, "demo-store/v9/bucket", comp)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "did not apply it")
	})

	t.Run("a crate Application from 1.12.0-alpha.3, which records no lines", func(t *testing.T) {
		alpha3 := crateApplication("demo-store", "")
		delete(alpha3.Annotations, types.AnnoCrateLines)
		cli := resolutionClient(t, alpha3, appliedBy(crateDefinitionOf(comp, appNS, "demo-store", "v1", "bucket"), "crate-demo-store"))
		got, err := ResolveCrateType(appCtx(), cli, "demo-store/v1/bucket", comp)
		require.NoError(t, err)
		assert.Equal(t, derived, got)

		cli = resolutionClient(t, alpha3, crateDefinitionOf(comp, appNS, "demo-store", "v9", "bucket"))
		_, err = ResolveCrateType(appCtx(), cli, "demo-store/v9/bucket", comp)
		require.Error(t, err, "it still has to have applied the definition")
	})

	t.Run("a crate with no crate Application keeps its stamp", func(t *testing.T) {
		cli := resolutionClient(t, crateDefinitionOf(comp, appNS, "demo-store", "v1", "bucket"))
		got, err := ResolveCrateType(appCtx(), cli, "demo-store/v1/bucket", comp)
		require.NoError(t, err)
		assert.Equal(t, derived, got)
	})
}
