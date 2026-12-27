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
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	velatypes "github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/utils/apply"
	"github.com/oam-dev/kubevela/pkg/utils/common"
)

// managedAddon is addon demo's Application, applied by Application name in
// namespace, and that Application.
func managedAddon(namespace, name string) (*v1beta1.Application, *v1beta1.Application) {
	return &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "addon-demo", Namespace: velatypes.DefaultKubeVelaNS,
			Labels: map[string]string{oam.LabelAddonName: "demo", oam.LabelAddonVersion: "0.9.0", oam.LabelAppName: name, oam.LabelAppNamespace: namespace}}},
		&v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace}}
}

func demoAddonDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "demo")
	require.NoError(t, os.MkdirAll(dir, 0o750))
	for name, data := range map[string]string{
		"metadata.yaml": "name: demo\nversion: 1.0.0\ndescription: An addon.\n",
		"template.cue":  "package main\n\noutput: {\n\tapiVersion: \"core.oam.dev/v1beta1\"\n\tkind: \"Application\"\n\tspec: components: []\n}\n",
	} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600))
	}
	return dir
}

func TestEnableRefusesAnAddonAnApplicationManages(t *testing.T) {
	ctx := context.Background()
	addonApp, manager := managedAddon("team-a", "platform")
	own, _ := managedAddon(velatypes.DefaultKubeVelaNS, "addon-demo")
	plain := own.DeepCopy()
	plain.Labels = map[string]string{oam.LabelAddonName: "demo"}

	cases := map[string]struct {
		objs    []client.Object
		opts    []InstallOption
		refused bool
		version string
	}{
		"managed by an Application":    {objs: []client.Object{addonApp, manager}, refused: true, version: "0.9.0"},
		"a dry run of a managed addon": {objs: []client.Object{addonApp, manager}, opts: []InstallOption{DryRunAddon}, version: "0.9.0"},
		"its manager is gone":          {objs: []client.Object{addonApp}, version: "1.0.0"},
		"labelled with its own name":   {objs: []client.Object{own}, version: "1.0.0"},
		"enabled on its own":           {objs: []client.Object{plain}, version: "1.0.0"},
		"not enabled":                  {version: "1.0.0"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			var objs []client.Object
			for _, o := range tc.objs {
				objs = append(objs, o.DeepCopyObject().(client.Object))
			}
			cli := fake.NewClientBuilder().WithScheme(common.Scheme).WithObjects(objs...).WithStatusSubresource(&v1beta1.Application{}).Build()
			_, err := EnableAddonByLocalDir(ctx, "demo", demoAddonDir(t), cli, nil, apply.NewAPIApplicator(cli), &rest.Config{}, map[string]interface{}{}, false, tc.opts...)

			var managed *ManagedByApplicationError
			if tc.refused {
				require.ErrorAs(t, err, &managed)
				assert.Equal(t, ApplicationRef{Namespace: "team-a", Name: "platform"}, managed.Application)
				assert.ErrorContains(t, err, "addon demo is managed by Application team-a/platform; change it there")
			} else {
				require.NoError(t, err)
			}
			app := &v1beta1.Application{}
			require.NoError(t, cli.Get(ctx, client.ObjectKey{Namespace: velatypes.DefaultKubeVelaNS, Name: "addon-demo"}, app))
			assert.Equal(t, tc.version, app.Labels[oam.LabelAddonVersion])
			if tc.version == "0.9.0" {
				assert.Equal(t, "platform", app.Labels[oam.LabelAppName], "still its Application's")
			}
		})
	}
}

func TestDisableRefusesAnAddonAnApplicationManages(t *testing.T) {
	ctx := context.Background()
	addonApp, manager := managedAddon("team-a", "platform")
	cli := fake.NewClientBuilder().WithScheme(common.Scheme).WithObjects(addonApp, manager).Build()

	err := DisableAddon(ctx, cli, "demo", &rest.Config{}, false)
	var managed *ManagedByApplicationError
	require.ErrorAs(t, err, &managed)
	require.NoError(t, cli.Get(ctx, client.ObjectKeyFromObject(addonApp), &v1beta1.Application{}))

	require.NoError(t, DisableAddon(ctx, cli, "demo", &rest.Config{}, true), "force goes ahead")
	assert.Error(t, cli.Get(ctx, client.ObjectKeyFromObject(addonApp), &v1beta1.Application{}))
}
