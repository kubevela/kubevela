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

package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	velatypes "github.com/oam-dev/kubevela/apis/types"
	pkgaddon "github.com/oam-dev/kubevela/pkg/addon"
	"github.com/oam-dev/kubevela/pkg/addon/service/api"
	"github.com/oam-dev/kubevela/pkg/crate"
	"github.com/oam-dev/kubevela/pkg/oam"
	velacommon "github.com/oam-dev/kubevela/pkg/utils/common"
)

// droppedKitRenderer renders kit 2.0.0, which no longer imports the crate
// kit that the installed addon Application installs at 0.1.0.
func droppedKitRenderer(t *testing.T, objs ...client.Object) *rendererImpl {
	t.Helper()
	pkg := &pkgaddon.InstallPackage{Meta: pkgaddon.Meta{Name: "kit", Version: "2.0.0"}, AppTemplate: &v1beta1.Application{}}
	installed := &v1beta1.Application{
		ObjectMeta: metav1.ObjectMeta{Name: "addon-kit", Namespace: velatypes.DefaultKubeVelaNS, Labels: map[string]string{oam.LabelAddonName: "kit"}},
		Spec: v1beta1.ApplicationSpec{Components: []common.ApplicationComponent{{Name: "crate-kit", Type: "crate",
			Properties: &runtime.RawExtension{Raw: []byte(`{"crate":"kit","version":"~0.1.0"}`)}}}},
	}
	crateApp := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "crate-kit", Namespace: velatypes.DefaultKubeVelaNS,
		Labels: map[string]string{velatypes.LabelDefinitionCrate: "kit"}, Annotations: map[string]string{velatypes.AnnoCrateVersion: "0.1.0"}}}
	return &rendererImpl{
		cli:       fake.NewClientBuilder().WithScheme(velacommon.Scheme).WithObjects(append(objs, installed, crateApp)...).Build(),
		clusterFn: func() (crate.Cluster, error) { return crate.Cluster{VelaVersion: "v1.12.0"}, nil },
		fetchFn: func(context.Context, api.AddonRequest) (*pkgaddon.InstallPackage, string, error) {
			return pkg, "fixture", nil
		},
		findPackagesFn: func(context.Context, client.Client, []string, []string) ([]*pkgaddon.WholeAddonPackage, error) {
			return []*pkgaddon.WholeAddonPackage{{InstallPackage: *pkg, RegistryName: "fixture"}}, nil
		},
	}
}

// appliedKitV1 is installedKitV1 as crate-kit applied it, which is what a
// Form 3 reference to it is checked against while crate-kit exists.
func appliedKitV1(t *testing.T) client.Object {
	t.Helper()
	def := installedKitV1(t).(*unstructured.Unstructured)
	labels := def.GetLabels()
	labels[oam.LabelAppName], labels[oam.LabelAppNamespace] = "crate-kit", velatypes.DefaultKubeVelaNS
	def.SetLabels(labels)
	return def
}

func renderedComponentNames(res *api.AddonResult) []string {
	var out []string
	for _, c := range res.Application["spec"].(map[string]interface{})["components"].([]interface{}) {
		out = append(out, c.(map[string]interface{})["name"].(string))
	}
	return out
}

// The addon component keeps a crate an upgrade no longer imports while an
// Application uses it, through the installed crate component, and leaves it
// out, to be collected, once none does.
func TestTheAddonComponentKeepsADroppedCrateInUse(t *testing.T) {
	req := api.AddonRequest{Name: "kit", SkipVersionValidate: true}
	res, err := droppedKitRenderer(t, appliedKitV1(t), kitUser()).resolveAndRender(context.Background(), req)
	require.NoError(t, err)
	c := crateComponentOf(t, res)
	assert.Equal(t, "crate-kit", c["name"])
	assert.Equal(t, "crate", c["type"])
	assert.Equal(t, map[string]interface{}{"crate": "kit", "version": "0.1.0", "onlyLines": []interface{}{},
		"deprecatedLines": map[string]interface{}{"v1": "addon:kit@2.0.0"}}, c["properties"])

	res, err = droppedKitRenderer(t, appliedKitV1(t)).resolveAndRender(context.Background(), req)
	require.NoError(t, err)
	assert.NotContains(t, renderedComponentNames(res), "crate-kit", "unused: collected")
}

// Whether a dropped crate is still used is read from the cluster, so a
// cached render follows it.
func TestACachedRenderFollowsDroppedCrateUse(t *testing.T) {
	shop := kitUser()
	r := droppedKitRenderer(t, appliedKitV1(t), shop)
	req := api.AddonRequest{Name: "kit", Version: "2.0.0", SkipVersionValidate: true}
	first, err := r.RenderAddon(context.Background(), req)
	require.NoError(t, err)
	assert.Contains(t, renderedComponentNames(first), "crate-kit")

	require.NoError(t, r.cli.Delete(context.Background(), shop))
	second, err := r.RenderAddon(context.Background(), req)
	require.NoError(t, err)
	assert.NotSame(t, first, second, "the crate is no longer used: rendered again")
	assert.NotContains(t, renderedComponentNames(second), "crate-kit")
}
