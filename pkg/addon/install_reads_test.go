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

package addon

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	velatypes "github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/utils/apply"
)

// A refused Application whose definitions applied ahead cannot be removed
// reports both failures.
func TestARefusedEnableReportsDefinitionsItCouldNotRemove(t *testing.T) {
	cli := icClient(interceptor.Funcs{
		Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			if _, ok := obj.(*v1beta1.Application); ok {
				return errors.New("admission webhook refused it")
			}
			return c.Create(ctx, obj, opts...)
		},
		Delete: func(context.Context, client.WithWatch, client.Object, ...client.DeleteOption) error {
			return errURBoom
		},
	})
	h := NewAddonInstaller(context.Background(), cli, nil, apply.NewAPIApplicator(cli), nil, &Registry{Name: "r"}, nil, nil, nil)
	h.addon = stepPackage()
	err := h.dispatchAddonResource(context.Background(), h.addon)
	require.ErrorContains(t, err, "admission webhook refused it")
	require.ErrorIs(t, err, errURBoom)
	assert.Contains(t, err.Error(), "removing the definitions applied ahead of it")
}

// An addon enabled with no arguments remembers an empty set.
func TestRenderArgsSecretWithNoArguments(t *testing.T) {
	sec := RenderArgsSecret(resourcesPackage("x"), nil)
	require.NotNil(t, sec)
	data, _, err := unstructured.NestedStringMap(sec.Object, "data")
	require.NoError(t, err)
	assert.Equal(t, "e30=", data[AddonParameterDataKey], "base64 of {}")
}

// A dry run that cannot read the installed Application fails, naming it; one
// with none installed has nothing to compare.
func TestDryRunComparesWithTheInstalledApplication(t *testing.T) {
	app := &v1beta1.Application{}
	app.Name, app.Namespace = "addon-x", velatypes.DefaultKubeVelaNS

	h := icInstaller(icClient(interceptor.Funcs{Get: func(context.Context, client.WithWatch, client.ObjectKey, client.Object, ...client.GetOption) error {
		return errURBoom
	}}), nil, DryRunAddon)
	h.addon = resourcesPackage("x")
	err := h.writeRenderChange(app)
	require.ErrorIs(t, err, errURBoom)
	assert.Contains(t, err.Error(), "read the installed addon application addon-x")

	h = icInstaller(icClient(interceptor.Funcs{}), nil, DryRunAddon)
	h.addon = resourcesPackage("x")
	require.NoError(t, h.writeRenderChange(app))
	assert.Empty(t, h.dryRunBuff.String())
}

// Each read the install makes after writing the Application fails it.
func TestCLIInstallFailsWhenItsReadsFail(t *testing.T) {
	t.Run("the crate lines in use", func(t *testing.T) {
		pkg := inlineTwoLinePackage(t)
		h := icInstaller(icClient(failCrateLists, installedLine(t, pkg.InlineCrates[0], "v1", nil)...), nil)
		h.addon = pkg
		require.ErrorIs(t, h.dispatchAddonResource(context.Background(), pkg), errURBoom)
	})
	t.Run("the upgrade plan", func(t *testing.T) {
		h := icInstaller(icClient(failListOf("TraitDefinition")), nil)
		h.addon = resourcesPackage("x")
		err := h.dispatchAddonResource(context.Background(), h.addon)
		require.ErrorIs(t, err, errURBoom)
		assert.Contains(t, err.Error(), "list TraitDefinitions")
	})
}
