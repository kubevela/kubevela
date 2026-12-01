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
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	common2 "github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/oam"
	httpoption "github.com/oam-dev/kubevela/pkg/utils/common"
)

func inlineS3Package(t *testing.T) *InstallPackage {
	t.Helper()
	pkg := resourcesPackage("storage")
	files := s3CrateFiles("crates/aws-s3", "aws-s3")
	require.NoError(t, readInlineCratesDir(pkg, mapFileReader{files: files}, itemsFor(files), ""))
	return pkg
}

// A crate component is named after the crate Application it installs,
// whatever the addon's other components are called.
func TestCrateComponentsAreNamedAfterTheirCrateApplication(t *testing.T) {
	own := []common2.ApplicationComponent{{Name: "aws-s3", Type: "helmchart"}}

	imported := &InstallPackage{Meta: Meta{Name: "storage"}, Imports: []CrateImport{{Crate: "aws-s3", Enabled: true}}}
	for _, existing := range [][]common2.ApplicationComponent{nil, own} {
		comps, err := RenderCrateComponents(imported, existing, nil, nil, nil)
		require.NoError(t, err)
		require.Len(t, comps, 1)
		assert.Equal(t, "crate-aws-s3", comps[0].Name)
	}

	inline := inlineS3Package(t)
	for _, existing := range [][]common2.ApplicationComponent{nil, own} {
		comps, err := RenderInlineCrateComponents(inline, existing, nil, "", nil, nil, nil, nil)
		require.NoError(t, err)
		require.Len(t, comps, 1)
		assert.Equal(t, "crate-aws-s3", comps[0].Name)
	}
}

// An addon component of its own taking a crate component's name is
// refused, not suffixed.
func TestACrateComponentNameTheAddonTakesIsRefused(t *testing.T) {
	own := []common2.ApplicationComponent{{Name: "crate-aws-s3", Type: "k8s-objects"}}
	want := `addon storage: component "crate-aws-s3" is the name of the component that installs crate aws-s3; give the addon's own component another name`

	imported := &InstallPackage{Meta: Meta{Name: "storage"}, Imports: []CrateImport{{Crate: "aws-s3", Enabled: true}}}
	_, err := RenderCrateComponents(imported, own, nil, nil, nil)
	require.EqualError(t, err, want)

	_, err = RenderInlineCrateComponents(inlineS3Package(t), own, nil, "", nil, nil, nil, nil)
	require.EqualError(t, err, want)
}

// A crate component the installed addon Application already has keeps its
// name, so an upgrade does not move the crate Application to another
// component; one now taken by the addon's own component moves to the
// crate-<crate> name.
func TestAnInstalledCrateComponentKeepsItsName(t *testing.T) {
	installed := map[string]string{"aws-s3": "aws-s3-2"}
	imported := &InstallPackage{Meta: Meta{Name: "storage"}, Imports: []CrateImport{{Crate: "aws-s3", Enabled: true}}}
	comps, err := RenderCrateComponents(imported, nil, nil, nil, installed)
	require.NoError(t, err)
	assert.Equal(t, "aws-s3-2", comps[0].Name)

	comps, err = RenderInlineCrateComponents(inlineS3Package(t), nil, nil, "", nil, nil, installed, nil)
	require.NoError(t, err)
	assert.Equal(t, "aws-s3-2", comps[0].Name)

	own := []common2.ApplicationComponent{{Name: "aws-s3", Type: "helmchart"}}
	comps, err = RenderInlineCrateComponents(inlineS3Package(t), own, nil, "", nil, nil, map[string]string{"aws-s3": "aws-s3"}, nil)
	require.NoError(t, err)
	assert.Equal(t, "crate-aws-s3", comps[0].Name)
}

func TestInstalledCrateComponents(t *testing.T) {
	owned := `{"objects":[{"apiVersion":"core.oam.dev/v1beta1","kind":"Application","metadata":{"name":"crate-aws-s3","labels":{"definition.oam.dev/crate":"aws-s3"}}}]}`
	app := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "addon-storage", Namespace: oam.SystemDefinitionNamespace}, Spec: v1beta1.ApplicationSpec{
		Components: []common2.ApplicationComponent{
			{Name: "storage-resources", Type: "k8s-objects", Properties: &runtime.RawExtension{Raw: []byte(`{"objects":[{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"x"}}]}`)}},
			{Name: "aws-s3-2", Type: "k8s-objects", Properties: &runtime.RawExtension{Raw: []byte(owned)}},
			{Name: "gcs", Type: "crate", Properties: &runtime.RawExtension{Raw: []byte(`{"crate":"gcs-kit"}`)}},
			{Name: "azure", Type: "crate"},
		}}}
	cli := fake.NewClientBuilder().WithScheme(httpoption.Scheme).WithObjects(app).Build()

	got, err := InstalledCrateComponents(context.Background(), cli, "addon-storage")
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"aws-s3": "aws-s3-2", "gcs-kit": "gcs", "azure": "azure"}, got)

	got, err = InstalledCrateComponents(context.Background(), cli, "addon-missing")
	require.NoError(t, err)
	assert.Nil(t, got)
}

// Upgrading an addon installed when its crate component took the crate's
// own name keeps that component, and so the crate Application it holds.
func TestCLIUpgradeKeepsTheInstalledCrateComponent(t *testing.T) {
	pkg := inlineS3Package(t)
	installed := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "addon-storage", Namespace: oam.SystemDefinitionNamespace}, Spec: v1beta1.ApplicationSpec{
		Components: []common2.ApplicationComponent{{Name: "aws-s3", Type: "k8s-objects", Properties: &runtime.RawExtension{Raw: []byte(
			`{"objects":[{"apiVersion":"core.oam.dev/v1beta1","kind":"Application","metadata":{"name":"crate-aws-s3","labels":{"definition.oam.dev/crate":"aws-s3"}}}]}`)}}}}}

	app, err := cliInstall(t, pkg, installed)
	require.NoError(t, err)
	assert.Equal(t, "k8s-objects", cliComponent(t, app, "aws-s3").Type)
	assert.NotContains(t, componentNamesOf(app), "crate-aws-s3")

	app, err = cliInstall(t, inlineS3Package(t))
	require.NoError(t, err)
	assert.Equal(t, "k8s-objects", cliComponent(t, app, "crate-aws-s3").Type, "a fresh install takes the crate-<crate> name")
}
