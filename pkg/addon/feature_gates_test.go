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
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/yaml"

	"github.com/oam-dev/kubevela/pkg/features"
	"github.com/oam-dev/kubevela/pkg/oam"
)

func gatesClient(data map[string]string) client.Client {
	return fake.NewClientBuilder().WithObjects(&corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: features.FeatureGatesConfigMapName, Namespace: oam.SystemDefinitionNamespace},
		Data:       data,
	}).Build()
}

func TestCheckFeatureGates(t *testing.T) {
	ctx := context.Background()
	on := gatesClient(map[string]string{"EnableCrateComponent": "true", "EnableAddonComponent": "false"})

	t.Run("no gates needs no read", func(t *testing.T) {
		require.NoError(t, checkFeatureGates(ctx, fake.NewClientBuilder().Build(), nil))
	})
	t.Run("a gate that is on", func(t *testing.T) {
		require.NoError(t, checkFeatureGates(ctx, on, []string{"EnableCrateComponent"}))
	})
	t.Run("a gate that is off", func(t *testing.T) {
		err := checkFeatureGates(ctx, on, []string{"EnableCrateComponent", "EnableAddonComponent"})
		require.Error(t, err)
		assert.True(t, errors.Is(err, ErrVersionMismatch))
		assert.Contains(t, err.Error(), "EnableAddonComponent is off")
		assert.Contains(t, err.Error(), "--feature-gates=EnableAddonComponent=true")
		assert.NotContains(t, err.Error(), "EnableCrateComponent")
	})
	t.Run("a gate the controller does not have", func(t *testing.T) {
		err := checkFeatureGates(ctx, on, []string{"EnableTimeTravel"})
		require.Error(t, err)
		assert.True(t, errors.Is(err, ErrVersionMismatch))
		assert.Contains(t, err.Error(), "has no feature gate EnableTimeTravel")
	})
	t.Run("a controller that publishes no gates", func(t *testing.T) {
		err := checkFeatureGates(ctx, fake.NewClientBuilder().Build(), []string{"EnableCrateComponent"})
		require.Error(t, err)
		assert.True(t, errors.Is(err, ErrVersionMismatch))
		assert.Contains(t, err.Error(), features.FeatureGatesConfigMapName)
	})
}

func TestCheckAddonVersionMeetRequiredChecksFeatureGates(t *testing.T) {
	cli := gatesClient(map[string]string{"EnableCrateComponent": "false"})
	err := checkAddonVersionMeetRequired(context.Background(), &SystemRequirements{FeatureGates: []string{"EnableCrateComponent"}}, cli, nil)
	require.Error(t, err)
	assert.True(t, errors.Is(err, ErrVersionMismatch))
}

func TestFeatureGatesInMetadataAndChartAnnotations(t *testing.T) {
	var meta Meta
	require.NoError(t, yaml.Unmarshal([]byte("name: kit\nsystem:\n  vela: '>=1.12.0'\n  featureGates: [EnableCrateComponent, EnableDefinitionInheritance]\n"), &meta))
	require.NotNil(t, meta.SystemRequirements)
	assert.Equal(t, []string{"EnableCrateComponent", "EnableDefinitionInheritance"}, meta.SystemRequirements.FeatureGates)

	anno := generateAnnotation(&meta)
	assert.Equal(t, "EnableCrateComponent,EnableDefinitionInheritance", anno[featureGatesSystemRequirement])
	assert.Equal(t, meta.SystemRequirements, LoadSystemRequirements(anno))
}

func TestLintAddonFeatureGates(t *testing.T) {
	ctx := context.Background()
	importing := func(gates ...string) *InstallPackage {
		pkg := &InstallPackage{Meta: Meta{Name: "kit"}, Imports: []CrateImport{{Crate: "widget-kit", Enabled: true}}}
		if gates != nil {
			pkg.SystemRequirements = &SystemRequirements{FeatureGates: gates}
		}
		return pkg
	}

	t.Run("an addon importing crates must declare EnableCrateComponent", func(t *testing.T) {
		findings, err := LintAddon(ctx, importing())
		require.NoError(t, err)
		require.Len(t, findings, 1)
		assert.Equal(t, LintError, findings[0].Severity)
		assert.Equal(t, "metadata.yaml: system.featureGates", findings[0].Path)
		assert.Contains(t, findings[0].Message, "imports crates")
		assert.Contains(t, findings[0].Message, "EnableCrateComponent")
	})
	t.Run("declared, it passes", func(t *testing.T) {
		findings, err := LintAddon(ctx, importing("EnableCrateComponent"))
		require.NoError(t, err)
		assert.Empty(t, findings)
	})
	t.Run("a gate KubeVela does not have", func(t *testing.T) {
		findings, err := LintAddon(ctx, importing("EnableCrateComponent", "EnableTimeTravel"))
		require.NoError(t, err)
		require.Len(t, findings, 1)
		assert.Equal(t, LintError, findings[0].Severity)
		assert.Contains(t, findings[0].Message, "EnableTimeTravel is not a KubeVela feature gate")
	})
	t.Run("a disabled import installs nothing and needs no gate", func(t *testing.T) {
		pkg := importing()
		pkg.Imports[0].Enabled = false
		findings, err := LintAddon(ctx, pkg)
		require.NoError(t, err)
		assert.Empty(t, findings)
	})
	t.Run("inline crates need no gate", func(t *testing.T) {
		pkg := &InstallPackage{Meta: Meta{Name: "kit"}}
		files := s3CrateFiles("crates/aws-s3", "aws-s3")
		require.NoError(t, readInlineCratesDir(pkg, mapFileReader{files: files}, itemsFor(files), ""))
		findings, err := LintAddon(ctx, pkg)
		require.NoError(t, err)
		assert.Empty(t, findings)
	})
}
