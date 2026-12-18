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
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1alpha1"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	velatypes "github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/crate"
	craterender "github.com/oam-dev/kubevela/pkg/crate/service"
	"github.com/oam-dev/kubevela/pkg/features"
	"github.com/oam-dev/kubevela/pkg/oam"
	httpoption "github.com/oam-dev/kubevela/pkg/utils/common"
)

// s3CrateWithAuxiliary is an inline crate with lines v1 and v2 and a
// crate-level auxiliary object standing in for the CRD it serves.
func s3CrateWithAuxiliary(t *testing.T) *crate.Crate {
	t.Helper()
	files := twoLineCrateFiles("crates/aws-s3", "aws-s3")
	files["crates/aws-s3/auxiliary/kind.yaml"] = "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: buckets-kind\n"
	parsed := &InstallPackage{}
	require.NoError(t, readInlineCratesDir(parsed, mapFileReader{files: files}, itemsFor(files), ""))
	return parsed.InlineCrates[0]
}

func rawProperties(t *testing.T, props interface{}) *runtime.RawExtension {
	t.Helper()
	raw, err := json.Marshal(props)
	require.NoError(t, err)
	return &runtime.RawExtension{Raw: raw}
}

// addonInstalling is addon name's installed Application, with comps.
func addonInstalling(name string, comps ...common.ApplicationComponent) *v1beta1.Application {
	return &v1beta1.Application{
		ObjectMeta: metav1.ObjectMeta{Name: "addon-" + name, Namespace: velatypes.DefaultKubeVelaNS, Labels: map[string]string{oam.LabelAddonName: name}},
		Spec:       v1beta1.ApplicationSpec{Components: comps},
	}
}

// crateApplicationAt is the crate Application of crateName, at version.
func crateApplicationAt(crateName, version string) *v1beta1.Application {
	return &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "crate-" + crateName, Namespace: velatypes.DefaultKubeVelaNS,
		Labels:      map[string]string{velatypes.LabelDefinitionCrate: crateName},
		Annotations: map[string]string{velatypes.AnnoCrateVersion: version}}}
}

// importedS3 is the type: crate component addon storage installed aws-s3
// with, at a version range, skipping v2.
func importedS3(t *testing.T) common.ApplicationComponent {
	return common.ApplicationComponent{Name: "crate-aws-s3", Type: "crate", DependsOn: []string{"old-resources"},
		Properties: rawProperties(t, map[string]interface{}{"crate": "aws-s3", "registry": "catalog", "version": "~1.0.0", "skipLines": []string{"v2"}})}
}

// storage200 is storage 2.0.0, which no longer installs aws-s3.
func storage200() *InstallPackage {
	pkg := resourcesPackage("storage")
	pkg.Version = "2.0.0"
	pkg.Plan = &Plan{Addon: "storage", Version: "2.0.0"}
	return pkg
}

// An upgrade that no longer imports a crate keeps it while an Application
// uses it: the installed component stays, pinned to the version the crate
// Application installed, with only the line in use, kept deprecated.
func TestCLIUpgradeKeepsADroppedImportedCrateInUse(t *testing.T) {
	c := s3CrateWithAuxiliary(t)
	objs := append(installedLine(t, c, "v1", nil), addonInstalling("storage", importedS3(t)), crateApplicationAt("aws-s3", "1.0.3"),
		appUsing("shop", "aws-s3/v1/bucket"))
	pkg := storage200()

	app, err := cliInstall(t, pkg, objs...)
	require.NoError(t, err)
	kept := cliComponent(t, app, "crate-aws-s3")
	assert.Equal(t, "crate", kept.Type)
	assert.Equal(t, map[string]interface{}{
		"crate": "aws-s3", "registry": "catalog", "version": "1.0.3",
		"onlyLines": []interface{}{}, "deprecatedLines": map[string]interface{}{"v1": "addon:storage@2.0.0"},
	}, kept.props)
	assert.Equal(t, []string{"storage-resources"}, kept.DependsOn, "it waits on this version's resources, not the old ones")
	assert.Equal(t, map[string]string{"v1": "addon:storage@2.0.0"}, pkg.Plan.Crates["aws-s3"].DeprecatedLines, "the plan records the line kept")
	assert.Contains(t, DescribePlan(pkg.Plan, PlanView{}), "  Deprecated  aws-s3/v1 kept while in use, left out by addon storage@2.0.0")
}

// Once nothing uses a dropped crate, the upgrade leaves it out, so the crate
// Application is collected as before.
func TestCLIUpgradeDropsAnUnusedCrate(t *testing.T) {
	c := s3CrateWithAuxiliary(t)
	objs := append(installedLine(t, c, "v1", nil), addonInstalling("storage", importedS3(t)), crateApplicationAt("aws-s3", "1.0.3"),
		appUsing("shop", "other/v1/bucket"))
	pkg := storage200()

	app, err := cliInstall(t, pkg, objs...)
	require.NoError(t, err)
	assert.NotContains(t, componentNamesOf(app), "crate-aws-s3")
	assert.Empty(t, pkg.KeptCrates)
	assert.NotContains(t, pkg.Plan.Crates, "aws-s3")
}

// A crate the new version still imports is installed as it says, not kept.
func TestCLIUpgradeOnlyKeepsCratesTheAddonNoLongerInstalls(t *testing.T) {
	c := s3CrateWithAuxiliary(t)
	objs := append(installedLine(t, c, "v1", nil), addonInstalling("storage", importedS3(t)), crateApplicationAt("aws-s3", "1.0.3"),
		appUsing("shop", "aws-s3/v1/bucket"))
	pkg := storage200()
	pkg.Imports = []CrateImport{{Crate: "aws-s3", Enabled: true, Version: "1.1.0"}}

	app, err := cliInstall(t, pkg, objs...)
	require.NoError(t, err)
	imported := cliComponent(t, app, "crate-aws-s3")
	assert.Equal(t, "1.1.0", imported.props["version"])
	assert.NotContains(t, imported.props, "onlyLines")
	assert.Empty(t, pkg.KeptCrates)
}

// A line an earlier version already deprecated is left to the crate render,
// which keeps a used line with the deprecated-by it has, and the plan
// records that earlier version.
func TestCLIUpgradeKeepsTheVersionThatFirstDeprecatedADroppedLine(t *testing.T) {
	c := s3CrateWithAuxiliary(t)
	objs := append(installedLine(t, c, "v1", map[string]string{oam.AnnotationDefinitionDeprecatedBy: "addon:storage@1.5.0"}),
		addonInstalling("storage", importedS3(t)), crateApplicationAt("aws-s3", "1.0.3"), appUsing("shop", "aws-s3/v1/bucket"))
	pkg := storage200()

	app, err := cliInstall(t, pkg, objs...)
	require.NoError(t, err)
	kept := cliComponent(t, app, "crate-aws-s3")
	assert.Equal(t, []interface{}{}, kept.props["onlyLines"])
	assert.NotContains(t, kept.props, "deprecatedLines")
	assert.Equal(t, map[string]string{"v1": "addon:storage@1.5.0"}, pkg.Plan.Crates["aws-s3"].DeprecatedLines)
}

// An inline crate the new version no longer carries is kept from what the
// cluster holds: the line in use, deprecated, and the crate-level auxiliary
// objects it was installed with, so the kinds they serve stay served.
func TestCLIUpgradeKeepsADroppedInlineCrateInUse(t *testing.T) {
	c := s3CrateWithAuxiliary(t)
	installedApp, err := craterender.RenderApplication(c, "", nil)
	require.NoError(t, err)
	installedComp := common.ApplicationComponent{Name: "crate-aws-s3", Type: "k8s-objects",
		Properties: rawProperties(t, map[string]interface{}{"objects": []interface{}{installedApp}})}
	objs := append(installedLine(t, c, "v1", nil), installedLine(t, c, "v2", nil)...)
	objs = append(objs, addonInstalling("storage", installedComp), appUsing("shop", "aws-s3/v1/bucket"))
	pkg := storage200()

	app, err := cliInstall(t, pkg, objs...)
	require.NoError(t, err)
	kept := cliComponent(t, app, "crate-aws-s3")
	assert.Equal(t, "k8s-objects", kept.Type)
	owned := ownedComponents(t, kept)
	assert.Contains(t, owned, "aws-s3-aux", "the crate-level auxiliary objects stay")
	assert.Contains(t, owned, "aws-s3-v1-defs", "the line in use stays")
	assert.NotContains(t, owned, "aws-s3-v2-defs", "the line no Application uses goes")
	v1 := firstObjectMeta(owned["aws-s3-v1-defs"])
	assert.Equal(t, "true", v1["labels"].(map[string]interface{})[oam.LabelDefinitionDeprecated])
	assert.Equal(t, "addon:storage@2.0.0", v1["annotations"].(map[string]interface{})[oam.AnnotationDefinitionDeprecatedBy])
	ownedMeta := kept.props["objects"].([]interface{})[0].(map[string]interface{})["metadata"].(map[string]interface{})
	assert.Equal(t, "crate-aws-s3", ownedMeta["name"])
	assert.Equal(t, "0.1.0", ownedMeta["annotations"].(map[string]interface{})[velatypes.AnnoCrateVersion])
}

// Whether a line in use is one the crate installed itself is read only from
// its definitions in use: a member an earlier version left out and nothing
// uses does not hide the line's own definitions.
func TestUsedCrateLinesReadOnlyTheDefinitionsInUse(t *testing.T) {
	def := func(name, line, by string) unstructured.Unstructured {
		d := unstructured.Unstructured{}
		d.SetKind(v1beta1.ComponentDefinitionKind)
		d.SetName(name)
		d.SetLabels(map[string]string{velatypes.LabelDefinitionCrateAPIVersion: line})
		if by != "" {
			d.SetAnnotations(map[string]string{oam.AnnotationDefinitionDeprecatedBy: by})
		}
		return d
	}
	user := []types.NamespacedName{{Namespace: "team-a", Name: "shop"}}
	users := map[string][]types.NamespacedName{"ComponentDefinition/s3-v1-bucket": user, "ComponentDefinition/s3-v2-old": user}
	lines := usedCrateLines([]unstructured.Unstructured{
		def("s3-v1-bucket", "v1", ""), def("s3-v1-gone", "v1", "addon:storage@1.5.0"),
		def("s3-v2-old", "v2", "addon:storage@1.5.0"), def("s3-v3-idle", "v3", ""),
	}, users)
	assert.Equal(t, map[string]usedCrateLine{
		"v1": {fresh: true},
		"v2": {deprecatedBy: "addon:storage@1.5.0"},
	}, lines)
}

// A dropped inline crate kept from the cluster keeps installing its runtime
// objects where its crate Application put them, whatever the new version's
// policies say.
func TestCLIUpgradeKeepsADroppedInlineCratesPlacement(t *testing.T) {
	c := s3CrateWithAuxiliary(t)
	installedApp, err := craterender.RenderApplication(c, "", &v1alpha1.Placement{Clusters: []string{"edge"}})
	require.NoError(t, err)
	installedComp := common.ApplicationComponent{Name: "crate-aws-s3", Type: "k8s-objects",
		Properties: rawProperties(t, map[string]interface{}{"objects": []interface{}{installedApp}})}
	objs := append(installedLine(t, c, "v1", nil), addonInstalling("storage", installedComp), appUsing("shop", "aws-s3/v1/bucket"))

	app, err := cliInstall(t, storage200(), objs...)
	require.NoError(t, err)
	owned := cliComponent(t, app, "crate-aws-s3").props["objects"].([]interface{})[0].(map[string]interface{})
	assert.Equal(t, &v1alpha1.Placement{Clusters: []string{"edge"}}, craterender.InstalledPlacement(owned))
}

// An addon installed under the legacy Application name, the addon's own,
// keeps a dropped crate in use too.
func TestCLIUpgradeKeepsADroppedCrateOfALegacyNamedAddon(t *testing.T) {
	c := s3CrateWithAuxiliary(t)
	legacy := addonInstalling("storage", importedS3(t))
	legacy.Name = "storage"
	objs := append(installedLine(t, c, "v1", nil), legacy, crateApplicationAt("aws-s3", "1.0.3"), appUsing("shop", "aws-s3/v1/bucket"))
	pkg := storage200()
	cli := fake.NewClientBuilder().WithScheme(httpoption.Scheme).WithObjects(objs...).Build()

	require.NoError(t, KeepCrateLinesInUse(context.Background(), cli, pkg))
	require.Len(t, pkg.KeptCrates, 1)
	assert.Equal(t, "aws-s3", pkg.KeptCrates[0].Name)
}

// A component of the new version that installs the crate itself, written
// by hand in its template, is left to install it.
func TestRenderKeptCrateComponentsLeavesACrateAComponentInstalls(t *testing.T) {
	pkg := &InstallPackage{Meta: Meta{Name: "storage"}, KeptCrates: []KeptCrate{{Name: "aws-s3", ComponentName: "crate-aws-s3", Imported: map[string]interface{}{"crate": "aws-s3"}}}}
	own := []common.ApplicationComponent{{Name: "s3", Type: "crate", Properties: rawProperties(t, map[string]interface{}{"crate": "aws-s3"})}}
	comps, err := RenderKeptCrateComponents(pkg, own, nil, "")
	require.NoError(t, err)
	assert.Empty(t, comps)

	_, err = RenderKeptCrateComponents(pkg, []common.ApplicationComponent{{Name: "crate-aws-s3", Type: "webservice"}}, nil, "")
	require.ErrorContains(t, err, `component "crate-aws-s3" is the name of the component that keeps crate aws-s3`)
}

// A forced disable annotates the addon's Application so admission lets it
// go although its crates are in use, but only while vela-core guards that;
// otherwise the addon's Application is deleted as it is.
func TestForcedDisableAllowsRemovingCratesInUse(t *testing.T) {
	ctx := context.Background()
	for name, tc := range map[string]struct {
		gates     map[string]string
		annotated bool
	}{
		"guarded":           {gates: map[string]string{string(features.GuardInUseCrateRemoval): "true"}, annotated: true},
		"not guarded":       {gates: map[string]string{string(features.GuardInUseCrateRemoval): "false"}},
		"gates unpublished": {},
	} {
		t.Run(name, func(t *testing.T) {
			objs := []client.Object{addonAppWithPlan(t, "storage", nil)}
			if tc.gates != nil {
				objs = append(objs, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: features.FeatureGatesConfigMapName, Namespace: oam.SystemDefinitionNamespace}, Data: tc.gates})
			}
			var deleted map[string]string
			cli := icClient(interceptor.Funcs{Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
				current := &v1beta1.Application{}
				require.NoError(t, c.Get(ctx, client.ObjectKeyFromObject(obj), current))
				deleted = current.Annotations
				return c.Delete(ctx, obj, opts...)
			}}, objs...)

			require.NoError(t, DisableAddon(ctx, cli, "storage", nil, true))
			if tc.annotated {
				assert.Equal(t, "true", deleted[oam.AnnotationAllowInUseRemoval])
			} else {
				assert.NotContains(t, deleted, oam.AnnotationAllowInUseRemoval)
			}
		})
	}
}

// removalChain is a user Application installing addon storage, the addon's
// Application it dispatched, and the crate Application that dispatched.
func removalChain() (user, addonApp, crateApp *v1beta1.Application) {
	user = &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "platform", Namespace: "team-a"}}
	addonApp = addonInstalling("storage")
	addonApp.Labels[oam.LabelAppName], addonApp.Labels[oam.LabelAppNamespace] = "platform", "team-a"
	crateApp = crateApplicationAt("aws-s3", "1.0.0")
	crateApp.Labels[oam.LabelAddonName] = "storage"
	crateApp.Labels[oam.LabelAppName], crateApp.Labels[oam.LabelAppNamespace] = "addon-storage", velatypes.DefaultKubeVelaNS
	return user, addonApp, crateApp
}

func TestCratesRemovedBy(t *testing.T) {
	user, addonApp, crateApp := removalChain()
	cli := fake.NewClientBuilder().WithScheme(httpoption.Scheme).WithObjects(user, addonApp, crateApp).Build()
	ctx := context.Background()
	chainOf := func(apps ...*v1beta1.Application) map[types.NamespacedName]bool {
		out := map[types.NamespacedName]bool{}
		for _, a := range apps {
			out[types.NamespacedName{Namespace: a.Namespace, Name: a.Name}] = true
		}
		return out
	}

	crates, chain, err := CratesRemovedBy(ctx, cli, user)
	require.NoError(t, err)
	assert.Equal(t, []string{"aws-s3"}, crates, "deleting the Application that installs an addon removes the addon's crates")
	assert.Equal(t, chainOf(user, addonApp, crateApp), chain)

	crates, chain, err = CratesRemovedBy(ctx, cli, addonApp)
	require.NoError(t, err)
	assert.Equal(t, []string{"aws-s3"}, crates, "so does deleting the addon's own Application")
	assert.Equal(t, chainOf(addonApp, crateApp), chain)

	crates, _, err = CratesRemovedBy(ctx, cli, crateApp)
	require.NoError(t, err)
	assert.Empty(t, crates, "a crate Application is restored by the one that dispatched it")

	orphaned := fake.NewClientBuilder().WithScheme(httpoption.Scheme).WithObjects(crateApp.DeepCopy()).Build()
	crates, chain, err = CratesRemovedBy(ctx, orphaned, crateApp)
	require.NoError(t, err)
	assert.Equal(t, []string{"aws-s3"}, crates, "a crate Application nothing restores removes its crate")
	assert.Equal(t, chainOf(crateApp), chain)

	labelled := user.DeepCopy()
	labelled.Labels = map[string]string{velatypes.LabelDefinitionCrate: "aws-s3"}
	crates, _, err = CratesRemovedBy(ctx, cli, labelled)
	require.NoError(t, err)
	assert.Equal(t, []string{"aws-s3"}, crates, "a crate label alone does not make an Application a crate Application")

	other := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "shop", Namespace: "team-a"}}
	crates, _, err = CratesRemovedBy(ctx, cli, other)
	require.NoError(t, err)
	assert.Empty(t, crates)
}

func TestCrateDefinitionUses(t *testing.T) {
	c := s3CrateWithAuxiliary(t)
	shop := appUsing("shop", "aws-s3/v1/bucket")
	objs := append(installedLine(t, c, "v1", nil), installedLine(t, c, "v2", nil)...)
	cli := fake.NewClientBuilder().WithScheme(httpoption.Scheme).WithObjects(append(objs, shop, appUsing("blog", "other/v1/bucket"))...).Build()
	ctx := context.Background()

	uses, err := CrateDefinitionUses(ctx, cli, []string{"aws-s3"}, nil)
	require.NoError(t, err)
	require.Len(t, uses, 1)
	assert.Equal(t, "aws-s3/v1/bucket", uses[0].Type)
	assert.Equal(t, []types.NamespacedName{{Namespace: "team-a", Name: "shop"}}, uses[0].UsedBy)

	uses, err = CrateDefinitionUses(ctx, cli, []string{"aws-s3"}, map[types.NamespacedName]bool{{Namespace: "team-a", Name: "shop"}: true})
	require.NoError(t, err)
	assert.Empty(t, uses, "an Application deleted with the crate is no user")

	assert.Equal(t, `deleting Application team-a/platform removes crate aws-s3, with its definitions and CRDs, and so every custom resource of those kinds, while Applications still use them: `+
		`aws-s3/v1/bucket (used by team-a/shop); move those Applications off these definitions or delete them first, `+
		`or annotate Application team-a/platform with app.oam.dev/allow-in-use-removal="true" to delete it anyway`,
		CrateRemovalRefusal(types.NamespacedName{Namespace: "team-a", Name: "platform"}, []string{"aws-s3"}, []CrateDefinitionUse{{Type: "aws-s3/v1/bucket", UsedBy: []types.NamespacedName{{Namespace: "team-a", Name: "shop"}}}}))
}
