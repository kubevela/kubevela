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

package cli

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/oam-dev/kubevela/pkg/features"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/utils/common"
	cmdutil "github.com/oam-dev/kubevela/pkg/utils/util"
)

func keepPinSettings(t *testing.T) {
	t.Helper()
	crate, legacy, auto := oam.AllowCrateRevisionPins, oam.LegacyDefinitionRevisionPins, oam.ApplicationDefaultAutoUpdate
	t.Cleanup(func() {
		oam.AllowCrateRevisionPins, oam.LegacyDefinitionRevisionPins, oam.ApplicationDefaultAutoUpdate = crate, legacy, auto
	})
}

func TestDryRunPinFlags(t *testing.T) {
	keepPinSettings(t)

	cmd := NewDryRunCommand(common.Args{}, "", cmdutil.IOStreams{})
	require.False(t, oam.AllowCrateRevisionPins, "a crate type takes no revision pin unless asked")
	require.NoError(t, cmd.Flags().Parse([]string{"--allow-crate-revision-pins", "--legacy-definition-revision-pins", "--application-default-auto-update"}))
	require.True(t, oam.AllowCrateRevisionPins)
	require.True(t, oam.LegacyDefinitionRevisionPins, "the render reads @v as the controller does with the flag on")
	require.True(t, oam.ApplicationDefaultAutoUpdate)
}

func TestUseControllerSettings(t *testing.T) {
	keepPinSettings(t)
	ctx := context.Background()
	published := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: features.SettingsConfigMapName, Namespace: oam.SystemDefinitionNamespace},
		Data: map[string]string{
			oam.SettingLegacyDefinitionRevisionPins: "true",
			oam.SettingAllowCrateRevisionPins:       "true",
			oam.SettingApplicationDefaultAutoUpdate: "true",
		},
	}
	cluster := fake.NewClientBuilder().WithObjects(published).Build()

	t.Run("a flag set by hand wins over vela-core's setting", func(t *testing.T) {
		cmd := NewDryRunCommand(common.Args{}, "", cmdutil.IOStreams{})
		require.NoError(t, cmd.Flags().Parse([]string{"--allow-crate-revision-pins=false"}))
		require.NoError(t, useControllerSettings(ctx, cluster, "", cmd.Flags()))
		require.False(t, oam.AllowCrateRevisionPins)
		require.True(t, oam.LegacyDefinitionRevisionPins, "the others follow vela-core")
		require.True(t, oam.ApplicationDefaultAutoUpdate)
	})

	t.Run("without flags, vela-core's settings", func(t *testing.T) {
		oam.AllowCrateRevisionPins, oam.LegacyDefinitionRevisionPins, oam.ApplicationDefaultAutoUpdate = false, false, false
		require.NoError(t, useControllerSettings(ctx, cluster, "", nil))
		require.True(t, oam.AllowCrateRevisionPins)
		require.True(t, oam.ApplicationDefaultAutoUpdate)
	})

	t.Run("a controller that publishes none leaves the defaults", func(t *testing.T) {
		oam.AllowCrateRevisionPins, oam.LegacyDefinitionRevisionPins, oam.ApplicationDefaultAutoUpdate = false, false, false
		require.NoError(t, useControllerSettings(ctx, fake.NewClientBuilder().Build(), "", nil))
		require.False(t, oam.ApplicationDefaultAutoUpdate)
	})

	t.Run("a vela-core with another system namespace publishes there", func(t *testing.T) {
		oam.AllowCrateRevisionPins, oam.LegacyDefinitionRevisionPins, oam.ApplicationDefaultAutoUpdate = false, false, false
		moved := published.DeepCopy()
		moved.Namespace = "platform-system"
		require.NoError(t, useControllerSettings(ctx, fake.NewClientBuilder().WithObjects(moved).Build(), "platform-system", nil))
		require.True(t, oam.ApplicationDefaultAutoUpdate)
	})

	t.Run("a failed read", func(t *testing.T) {
		failing := fake.NewClientBuilder().WithInterceptorFuncs(interceptor.Funcs{
			Get: func(context.Context, client.WithWatch, client.ObjectKey, client.Object, ...client.GetOption) error {
				return errors.New("forbidden")
			},
		}).Build()
		require.ErrorContains(t, useControllerSettings(ctx, failing, "", nil), "forbidden")
	})
}
