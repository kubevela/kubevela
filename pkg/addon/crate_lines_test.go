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
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	velatypes "github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/crate"
	craterender "github.com/oam-dev/kubevela/pkg/crate/service"
	"github.com/oam-dev/kubevela/pkg/oam"
	httpoption "github.com/oam-dev/kubevela/pkg/utils/common"
)

// twoLineCrateFiles is an inline crate with lines v1 and v2, each with a
// bucket definition.
func twoLineCrateFiles(root, crateName string) map[string]string {
	files := s3CrateFiles(root, crateName)
	files[root+"/v2/_version.cue"] = `apiVersion: "v2"`
	files[root+"/v2/definitions/bucket.yaml"] = s3BucketDefinitionYAML
	return files
}

// installedLine is a line's definitions as the crate Application installs
// them, with extra annotations.
func installedLine(t *testing.T, c *crate.Crate, line string, annotations map[string]string) []client.Object {
	t.Helper()
	app, err := craterender.RenderApplication(c, "", nil)
	require.NoError(t, err)
	var out []client.Object
	for _, comp := range app["spec"].(map[string]interface{})["components"].([]interface{}) {
		comp := comp.(map[string]interface{})
		if comp["name"] != c.Name+"-"+line+"-defs" {
			continue
		}
		for _, o := range comp["properties"].(map[string]interface{})["objects"].([]interface{}) {
			u := &unstructured.Unstructured{Object: o.(map[string]interface{})}
			// Applied by the crate Application, which stamps its own name.
			labels := u.GetLabels()
			labels[oam.LabelAppName], labels[oam.LabelAppNamespace] = "crate-"+c.Name, velatypes.DefaultKubeVelaNS
			u.SetLabels(labels)
			if len(annotations) > 0 {
				all := u.GetAnnotations()
				for k, v := range annotations {
					all[k] = v
				}
				u.SetAnnotations(all)
			}
			out = append(out, u)
		}
	}
	require.NotEmpty(t, out, "line %s renders no definitions", line)
	return out
}

func appUsing(name, typ string) *v1beta1.Application {
	return &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "team-a"}, Spec: v1beta1.ApplicationSpec{
		Components: []common.ApplicationComponent{{Name: "c", Type: typ}}}}
}

// ownedComponents are the components of the crate Application a k8s-objects
// crate component holds, by name.
func ownedComponents(t *testing.T, c cliComp) map[string]map[string]interface{} {
	t.Helper()
	owned := c.props["objects"].([]interface{})[0].(map[string]interface{})
	out := map[string]map[string]interface{}{}
	for _, comp := range owned["spec"].(map[string]interface{})["components"].([]interface{}) {
		comp := comp.(map[string]interface{})
		out[comp["name"].(string)] = comp
	}
	return out
}

// ownedStep is the workflow step named name of the owned Application c holds.
func ownedStep(t *testing.T, c cliComp, name string) map[string]interface{} {
	t.Helper()
	owned := c.props["objects"].([]interface{})[0].(map[string]interface{})
	for _, s := range owned["spec"].(map[string]interface{})["workflow"].(map[string]interface{})["steps"].([]interface{}) {
		if step := s.(map[string]interface{}); step["name"] == name {
			return step
		}
	}
	t.Fatalf("owned Application of %s has no step %s", c.Name, name)
	return nil
}

func firstObjectMeta(comp map[string]interface{}) map[string]interface{} {
	obj := comp["properties"].(map[string]interface{})["objects"].([]interface{})[0].(map[string]interface{})
	return obj["metadata"].(map[string]interface{})
}

func inlineTwoLinePackage(t *testing.T) *InstallPackage {
	t.Helper()
	pkg := resourcesPackage("storage")
	pkg.Version = "2.0.0"
	files := twoLineCrateFiles("crates/aws-s3", "aws-s3")
	require.NoError(t, readInlineCratesDir(pkg, mapFileReader{files: files}, itemsFor(files), ""))
	pkg.Plan = &Plan{Addon: "storage", Version: "2.0.0", Crates: map[string]CratePlan{"aws-s3": {Lines: map[string]bool{"v1": false, "v2": true}}}}
	return pkg
}

// An upgrade whose plan leaves out an inline crate's line keeps the line,
// its definitions marked deprecated, while an Application uses one of them,
// and leaves it out once none does.
func TestCLIUpgradeKeepsADeselectedInlineCrateLineInUse(t *testing.T) {
	pkg := inlineTwoLinePackage(t)
	installed := installedLine(t, pkg.InlineCrates[0], "v1", nil)

	app, err := cliInstall(t, pkg, append(installed, appUsing("shop", "aws-s3/v1/bucket"))...)
	require.NoError(t, err)
	owned := ownedComponents(t, cliComponent(t, app, "crate-aws-s3"))
	require.Contains(t, owned, "aws-s3-v1-defs", "the line in use stays installed")
	require.Contains(t, owned, "aws-s3-v2-defs")
	v1 := firstObjectMeta(owned["aws-s3-v1-defs"])
	assert.Equal(t, "true", v1["labels"].(map[string]interface{})[oam.LabelDefinitionDeprecated])
	assert.Equal(t, "addon:storage@2.0.0", v1["annotations"].(map[string]interface{})[oam.AnnotationDefinitionDeprecatedBy])
	v2 := firstObjectMeta(owned["aws-s3-v2-defs"])
	assert.NotContains(t, v2["labels"], oam.LabelDefinitionDeprecated)
	assert.Equal(t, map[string]string{"v1": "addon:storage@2.0.0"}, pkg.Plan.Crates["aws-s3"].DeprecatedLines, "the plan records the line it keeps")

	pkg = inlineTwoLinePackage(t)
	app, err = cliInstall(t, pkg, installed...)
	require.NoError(t, err)
	owned = ownedComponents(t, cliComponent(t, app, "crate-aws-s3"))
	assert.NotContains(t, owned, "aws-s3-v1-defs", "unused: the line goes")
	assert.Contains(t, owned, "aws-s3-v2-defs")
	assert.Empty(t, pkg.Plan.Crates["aws-s3"].DeprecatedLines)
}

// A line kept again keeps the version that first left it out.
func TestCLIUpgradeKeepsTheVersionThatFirstDeprecatedALine(t *testing.T) {
	pkg := inlineTwoLinePackage(t)
	installed := installedLine(t, pkg.InlineCrates[0], "v1", map[string]string{oam.AnnotationDefinitionDeprecatedBy: "addon:storage@1.5.0"})

	app, err := cliInstall(t, pkg, append(installed, appUsing("shop", "aws-s3/v1/bucket"))...)
	require.NoError(t, err)
	v1 := firstObjectMeta(ownedComponents(t, cliComponent(t, app, "crate-aws-s3"))["aws-s3-v1-defs"])
	assert.Equal(t, "addon:storage@1.5.0", v1["annotations"].(map[string]interface{})[oam.AnnotationDefinitionDeprecatedBy])
}

// An imported crate's line is kept the same way, through the crate
// component's lines and deprecatedLines.
func TestCLIUpgradeKeepsADeselectedImportedCrateLineInUse(t *testing.T) {
	files := twoLineCrateFiles("crates/aws-s3", "aws-s3")
	parsed := &InstallPackage{}
	require.NoError(t, readInlineCratesDir(parsed, mapFileReader{files: files}, itemsFor(files), ""))
	installed := installedLine(t, parsed.InlineCrates[0], "v1", nil)
	imported := func() *InstallPackage {
		pkg := resourcesPackage("storage")
		pkg.Imports = []CrateImport{{Crate: "aws-s3", Enabled: true, Version: "1.0.0"}}
		pkg.Plan = &Plan{Addon: "storage", Version: "1.0.0", Crates: map[string]CratePlan{"aws-s3": {Lines: map[string]bool{"v1": false, "v2": true}}}}
		return pkg
	}

	app, err := cliInstall(t, imported(), append(installed, appUsing("shop", "aws-s3/v1/bucket"))...)
	require.NoError(t, err)
	c := cliComponent(t, app, "crate-aws-s3")
	assert.NotContains(t, c.props, "skipLines")
	assert.Equal(t, map[string]interface{}{"v1": "addon:storage@1.0.0"}, c.props["deprecatedLines"])

	app, err = cliInstall(t, imported(), installed...)
	require.NoError(t, err)
	c = cliComponent(t, app, "crate-aws-s3")
	assert.Equal(t, []interface{}{"v1"}, c.props["skipLines"])
	assert.NotContains(t, c.props, "deprecatedLines")
}

// A line the plan selects, or one with nothing installed, is never kept.
func TestKeepCrateLinesInUseLeavesOtherLinesAlone(t *testing.T) {
	pkg := inlineTwoLinePackage(t)
	installed := installedLine(t, pkg.InlineCrates[0], "v2", nil)
	cli := fake.NewClientBuilder().WithScheme(httpoption.Scheme).WithObjects(append(installed, appUsing("shop", "aws-s3/v2/bucket"))...).Build()

	require.NoError(t, KeepCrateLinesInUse(context.Background(), cli, pkg))
	assert.Empty(t, pkg.Plan.Crates["aws-s3"].DeprecatedLines)
	lines, _ := pkg.Plan.CrateSelection("aws-s3")
	assert.Equal(t, map[string]bool{"v1": false, "v2": true}, lines)
}

// A kept line is selected, whatever else the plan says of it.
func TestCrateSelectionSelectsADeprecatedLine(t *testing.T) {
	p := &Plan{
		Crates:      map[string]CratePlan{"kit": {Lines: map[string]bool{"v1": false}, DeprecatedLines: map[string]string{"v1": "addon:a@1"}}},
		Definitions: map[string]bool{"kit/v1/*": false},
	}
	lines, _ := p.CrateSelection("kit")
	assert.Equal(t, map[string]bool{"v1": true}, lines)
	assert.Equal(t, map[string]string{"v1": "addon:a@1"}, p.CrateDeprecated("kit"))
	assert.Nil(t, (*Plan)(nil).CrateDeprecated("kit"))
}

// inlineTwoMemberPackage is an addon whose inline crate's line v1 has a
// bucket and a queue, with a plan that keeps the line and leaves out queue.
func inlineTwoMemberPackage(t *testing.T) *InstallPackage {
	t.Helper()
	pkg := resourcesPackage("storage")
	pkg.Version = "2.0.0"
	files := s3CrateFiles("crates/aws-s3", "aws-s3")
	files["crates/aws-s3/v1/definitions/queue.yaml"] = strings.Replace(s3BucketDefinitionYAML, "name: bucket", "name: queue", 1)
	require.NoError(t, readInlineCratesDir(pkg, mapFileReader{files: files}, itemsFor(files), ""))
	pkg.Plan = &Plan{Addon: "storage", Version: "2.0.0", Definitions: map[string]bool{"aws-s3/v1/queue": false}}
	return pkg
}

// memberNames are the definitions a crate Application tier installs, by
// name, each with its deprecated label.
func memberNames(comp map[string]interface{}) map[string]string {
	out := map[string]string{}
	for _, o := range comp["properties"].(map[string]interface{})["objects"].([]interface{}) {
		u := &unstructured.Unstructured{Object: o.(map[string]interface{})}
		out[u.GetName()] = u.GetLabels()[oam.LabelDefinitionDeprecated]
	}
	return out
}

// An upgrade whose plan leaves out one member of a line it keeps keeps the
// member, marked deprecated, while an Application uses it, and leaves it out
// once none does.
func TestCLIUpgradeKeepsADeselectedInlineCrateMemberInUse(t *testing.T) {
	pkg := inlineTwoMemberPackage(t)
	installed := installedLine(t, pkg.InlineCrates[0], "v1", nil)

	app, err := cliInstall(t, pkg, append(installed, appUsing("shop", "aws-s3/v1/queue@v2"))...)
	require.NoError(t, err)
	owned := ownedComponents(t, cliComponent(t, app, "crate-aws-s3"))
	assert.Equal(t, map[string]string{"aws-s3-v1-bucket": "", "aws-s3-v1-queue": "true"}, memberNames(owned["aws-s3-v1-defs"]))
	assert.Equal(t, map[string]string{"v1/queue": "addon:storage@2.0.0"}, pkg.Plan.Crates["aws-s3"].DeprecatedDefinitions, "the plan records the member it keeps")
	assert.Empty(t, pkg.Plan.Crates["aws-s3"].DeprecatedLines)

	pkg = inlineTwoMemberPackage(t)
	app, err = cliInstall(t, pkg, installed...)
	require.NoError(t, err)
	owned = ownedComponents(t, cliComponent(t, app, "crate-aws-s3"))
	assert.Equal(t, map[string]string{"aws-s3-v1-bucket": ""}, memberNames(owned["aws-s3-v1-defs"]), "unused: the member goes")
	assert.Empty(t, pkg.Plan.Crates["aws-s3"].DeprecatedDefinitions)
}

// A kept member keeps the version that first left it out, and a member the
// plan selects is never kept.
func TestKeepCrateLinesInUseKeepsOnlyDeselectedMembers(t *testing.T) {
	pkg := inlineTwoMemberPackage(t)
	installed := installedLine(t, pkg.InlineCrates[0], "v1", map[string]string{oam.AnnotationDefinitionDeprecatedBy: "addon:storage@1.5.0"})
	cli := fake.NewClientBuilder().WithScheme(httpoption.Scheme).WithObjects(append(installed,
		appUsing("shop", "aws-s3/v1/queue"), appUsing("cart", "aws-s3/v1/bucket"))...).Build()

	require.NoError(t, KeepCrateLinesInUse(context.Background(), cli, pkg))
	assert.Equal(t, map[string]string{"v1/queue": "addon:storage@1.5.0"}, pkg.Plan.Crates["aws-s3"].DeprecatedDefinitions)
	assert.Equal(t, map[string]string{"v1/queue": "addon:storage@1.5.0"}, pkg.Plan.CrateDeprecatedDefinitions("aws-s3"))
	assert.Nil(t, (*Plan)(nil).CrateDeprecatedDefinitions("aws-s3"))
}

func shopUser() []types.NamespacedName {
	return []types.NamespacedName{{Namespace: "team-a", Name: "shop"}}
}

// The upgrade plan lists the crate definitions kept deprecated, named as
// Applications write them, with the Applications that use them.
func TestPlanUpgradeListsKeptCrateDefinitions(t *testing.T) {
	ctx := context.Background()
	line := inlineTwoLinePackage(t)
	member := inlineTwoMemberPackage(t)
	objs := append(installedLine(t, line.InlineCrates[0], "v1", nil), appUsing("shop", "aws-s3/v1/bucket"))
	cli := fake.NewClientBuilder().WithScheme(httpoption.Scheme).WithObjects(objs...).Build()

	require.NoError(t, KeepCrateLinesInUse(ctx, cli, line))
	up, err := PlanUpgrade(ctx, cli, "addon-storage", line.Plan, nil)
	require.NoError(t, err)
	assert.Equal(t, []DeprecatedDefinition{{DefinitionRef: DefinitionRef{Kind: "ComponentDefinition", Name: "aws-s3-v1-bucket"},
		Type: "aws-s3/v1/bucket", By: "addon:storage@2.0.0", UsedBy: shopUser()}}, up.CrateDeprecate)
	assert.Empty(t, up.Deprecate)

	objs = append(installedLine(t, member.InlineCrates[0], "v1", nil), appUsing("shop", "aws-s3/v1/queue"))
	cli = fake.NewClientBuilder().WithScheme(httpoption.Scheme).WithObjects(objs...).Build()
	require.NoError(t, KeepCrateLinesInUse(ctx, cli, member))
	up, err = PlanUpgrade(ctx, cli, "addon-storage", member.Plan, nil)
	require.NoError(t, err)
	assert.Equal(t, []DeprecatedDefinition{{DefinitionRef: DefinitionRef{Kind: "ComponentDefinition", Name: "aws-s3-v1-queue"},
		Type: "aws-s3/v1/queue", By: "addon:storage@2.0.0", UsedBy: shopUser()}}, up.CrateDeprecate, "only the member kept, not the rest of its line")
}

// An upgrade crossing a breaking boundary names the kept crate definitions
// and the Applications using them.
func TestUnacknowledgedUpgradeNamesKeptCrateDefinitions(t *testing.T) {
	c, err := ParseConditions("storage", `upgrades: breaking: [{name: "v2", from: "<2.0.0", to: ">=2.0.0", message: "2.0 drops line v1"}]`, "")
	require.NoError(t, err)
	installed := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "addon-storage", Namespace: velatypes.DefaultKubeVelaNS,
		Labels: map[string]string{oam.LabelAddonVersion: "1.0.0"}}}
	for name, pkg := range map[string]*InstallPackage{"a line": inlineTwoLinePackage(t), "a member": inlineTwoMemberPackage(t)} {
		t.Run(name, func(t *testing.T) {
			pkg.Conditions = c
			typ := "aws-s3/v1/bucket"
			if name == "a member" {
				typ = "aws-s3/v1/queue"
			}
			objs := append(installedLine(t, pkg.InlineCrates[0], "v1", nil), installed, appUsing("shop", typ+"@v1"))
			cli := fake.NewClientBuilder().WithScheme(httpoption.Scheme).WithObjects(objs...).Build()
			_, _, err := CheckUpgrade(context.Background(), cli, pkg, nil, UpgradeInputs{})
			var unacked *UpgradeNeedsAcknowledgementError
			require.True(t, errors.As(err, &unacked), "%v", err)
			assert.Equal(t, shopUser(), unacked.Affected)
			assert.Equal(t, `addon storage upgrade from 1.0.0 to 2.0.0 crosses v2: 2.0 drops line v1
It leaves out definitions these Applications use:
  ComponentDefinition `+typ+`: used by team-a/shop
Acknowledge it to go ahead: --acknowledge v2`, err.Error())
		})
	}
}

// crateAddonApp is an installed addon Application holding the crate
// Application of crateName, as the CLI or the addon component installs it.
func crateAddonApp(crateName string, imported bool) *v1beta1.Application {
	props := `{"objects":[{"apiVersion":"core.oam.dev/v1beta1","kind":"Application","metadata":{"name":"` + crateName + `","labels":{"` + velatypes.LabelDefinitionCrate + `":"` + crateName + `"}}}]}`
	typ := "k8s-objects"
	if imported {
		props, typ = `{"crate":"`+crateName+`"}`, "crate"
	}
	return &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "addon-storage", Namespace: velatypes.DefaultKubeVelaNS},
		Spec: v1beta1.ApplicationSpec{Components: []common.ApplicationComponent{{Name: "crate-" + crateName, Type: typ,
			Properties: &runtime.RawExtension{Raw: []byte(props)}}}}}
}

// The addon's status lists the crate definitions its crate Applications
// keep deprecated, inline or imported, named as Applications write them.
func TestDeprecatedDefinitionsOfListsKeptCrateDefinitions(t *testing.T) {
	for _, imported := range []bool{false, true} {
		pkg := inlineTwoLinePackage(t)
		objs := append(installedLine(t, pkg.InlineCrates[0], "v1", map[string]string{oam.AnnotationDefinitionDeprecatedBy: "addon:storage@2.0.0"}),
			crateAddonApp("aws-s3", imported), appUsing("shop", "aws-s3/v1/bucket"))
		cli := fake.NewClientBuilder().WithScheme(httpoption.Scheme).WithObjects(objs...).Build()
		got, err := DeprecatedDefinitionsOf(context.Background(), cli, "addon-storage")
		require.NoError(t, err)
		assert.Equal(t, []DeprecatedDefinition{{DefinitionRef: DefinitionRef{Kind: "ComponentDefinition", Name: "aws-s3-v1-bucket"},
			Type: "aws-s3/v1/bucket", By: "addon:storage@2.0.0", UsedBy: shopUser()}}, got, "imported: %v", imported)

		got, err = DeprecatedDefinitionsOf(context.Background(), cli, "addon-other")
		require.NoError(t, err)
		assert.Empty(t, got, "another addon's crate is not listed")
	}
}

// cliDispatch runs the CLI install of pkg against a fake hub holding objs
// and returns the installer.
func cliDispatch(t *testing.T, pkg *InstallPackage, opts []InstallOption, objs ...client.Object) *Installer {
	t.Helper()
	cli := fake.NewClientBuilder().WithScheme(httpoption.Scheme).WithObjects(objs...).Build()
	var events []string
	h := NewAddonInstaller(context.Background(), cli, nil, recordingApplicator{&events}, nil, &Registry{Name: "r"}, nil, nil, nil, opts...)
	h.addon = pkg
	require.NoError(t, h.dispatchAddonResource(context.Background(), pkg))
	return &h
}

// The CLI's upgrade plan lists the crate definitions it keeps, and a dry run
// prints them marked deprecated.
func TestCLIUpgradePlanListsKeptCrateDefinitions(t *testing.T) {
	pkg := inlineTwoMemberPackage(t)
	installed := installedLine(t, pkg.InlineCrates[0], "v1", nil)
	h := cliDispatch(t, pkg, nil, append(installed, appUsing("shop", "aws-s3/v1/queue"))...)
	require.NotNil(t, h.upgrade)
	assert.Equal(t, []DeprecatedDefinition{{DefinitionRef: DefinitionRef{Kind: "ComponentDefinition", Name: "aws-s3-v1-queue"},
		Type: "aws-s3/v1/queue", By: "addon:storage@2.0.0", UsedBy: shopUser()}}, h.upgrade.CrateDeprecate)

	line := inlineTwoLinePackage(t)
	h = cliDispatch(t, line, nil, append(installedLine(t, line.InlineCrates[0], "v1", nil), appUsing("shop", "aws-s3/v1/bucket"))...)
	require.NotNil(t, h.upgrade, "a plan that leaves out only a crate line is planned too")
	assert.Equal(t, []DeprecatedDefinition{{DefinitionRef: DefinitionRef{Kind: "ComponentDefinition", Name: "aws-s3-v1-bucket"},
		Type: "aws-s3/v1/bucket", By: "addon:storage@2.0.0", UsedBy: shopUser()}}, h.upgrade.CrateDeprecate)

	pkg = inlineTwoMemberPackage(t)
	h = cliDispatch(t, pkg, []InstallOption{DryRunAddon}, append(installed, appUsing("shop", "aws-s3/v1/queue"))...)
	out := h.dryRunBuff.String()
	assert.Contains(t, out, "name: aws-s3-v1-queue")
	assert.Contains(t, out, oam.AnnotationDefinitionDeprecatedBy+": addon:storage@2.0.0")
}

// References as Applications write them decide what is kept exactly as the
// cluster's Applications do.
func TestKeepCrateLinesUsedByReferences(t *testing.T) {
	ctx := context.Background()

	pkg := inlineTwoLinePackage(t)
	require.NoError(t, KeepCrateLinesUsed(ctx, pkg, ReferencedCrateUsage([]string{"aws-s3/v1/bucket"})))
	assert.Equal(t, map[string]string{"v1": "addon:storage@2.0.0"}, pkg.Plan.Crates["aws-s3"].DeprecatedLines)

	pkg = inlineTwoLinePackage(t)
	require.NoError(t, KeepCrateLinesUsed(ctx, pkg, ReferencedCrateUsage([]string{"aws-s3/v2/bucket", "other/v1/bucket"})))
	assert.Empty(t, pkg.Plan.Crates["aws-s3"].DeprecatedLines, "nothing uses the line left out")

	pkg = inlineTwoMemberPackage(t)
	require.NoError(t, KeepCrateLinesUsed(ctx, pkg, ReferencedCrateUsage([]string{"aws-s3/v1/queue@v2"})))
	assert.Equal(t, map[string]string{"v1/queue": "addon:storage@2.0.0"}, pkg.Plan.Crates["aws-s3"].DeprecatedDefinitions, "a pinned reference uses the member")

	pkg = inlineTwoMemberPackage(t)
	require.NoError(t, KeepCrateLinesUsed(ctx, pkg, ReferencedCrateUsage([]string{"aws-s3/v1/bucket"})))
	assert.Empty(t, pkg.Plan.Crates["aws-s3"].DeprecatedDefinitions, "another member of the line is not the one left out")

	pkg = resourcesPackage("storage")
	pkg.Imports = []CrateImport{{Crate: "aws-s3", Enabled: true, Version: "1.0.0"}}
	pkg.Plan = &Plan{Addon: "storage", Version: "1.0.0", Crates: map[string]CratePlan{"aws-s3": {Lines: map[string]bool{"v1": false, "v2": true}}}}
	require.NoError(t, KeepCrateLinesUsed(ctx, pkg, ReferencedCrateUsage([]string{"aws-s3/v1/bucket"})))
	assert.Equal(t, map[string]string{"v1": "addon:storage@1.0.0"}, pkg.Plan.Crates["aws-s3"].DeprecatedLines, "an imported crate's line too")
}

// inlineCratePackage is the addon storage 2.0.0, with no metadata.cue, whose
// inline crate is files.
func inlineCratePackage(t *testing.T, files map[string]string) *InstallPackage {
	t.Helper()
	pkg := resourcesPackage("storage")
	pkg.Version = "2.0.0"
	require.NoError(t, readInlineCratesDir(pkg, mapFileReader{files: files}, itemsFor(files), ""))
	return pkg
}

// installedFrom is a line's definitions as an earlier version of the crate,
// files, installed them.
func installedFrom(t *testing.T, files map[string]string, line string) []client.Object {
	t.Helper()
	return installedLine(t, inlineCratePackage(t, files).InlineCrates[0], line, nil)
}

// A line the crate's own enabled turns off is kept, marked deprecated by the
// crate version, while an Application uses it, and collected once none does.
func TestCLIUpgradeKeepsALineTheCrateTurnsOffInUse(t *testing.T) {
	installed := installedFrom(t, twoLineCrateFiles("crates/aws-s3", "aws-s3"), "v1")
	off := twoLineCrateFiles("crates/aws-s3", "aws-s3")
	off["crates/aws-s3/v1/_version.cue"] = "apiVersion: \"v1\"\nenabled: false"

	app, err := cliInstall(t, inlineCratePackage(t, off), append(installed, appUsing("shop", "aws-s3/v1/bucket"))...)
	require.NoError(t, err)
	owned := ownedComponents(t, cliComponent(t, app, "crate-aws-s3"))
	require.Contains(t, owned, "aws-s3-v1-defs", "the line in use stays installed")
	v1 := firstObjectMeta(owned["aws-s3-v1-defs"])
	assert.Equal(t, "true", v1["labels"].(map[string]interface{})[oam.LabelDefinitionDeprecated])
	assert.Equal(t, "crate:aws-s3@0.1.0", v1["annotations"].(map[string]interface{})[oam.AnnotationDefinitionDeprecatedBy])
	assert.NotContains(t, firstObjectMeta(owned["aws-s3-v2-defs"])["labels"], oam.LabelDefinitionDeprecated)

	app, err = cliInstall(t, inlineCratePackage(t, off), installed...)
	require.NoError(t, err)
	assert.NotContains(t, ownedComponents(t, cliComponent(t, app, "crate-aws-s3")), "aws-s3-v1-defs", "unused: the line goes")
}

// A line a new crate version no longer has is kept as the cluster holds it,
// marked deprecated, while an Application uses it, and collected once none
// does.
func TestCLIUpgradeKeepsALineTheCrateDropsInUse(t *testing.T) {
	installed := installedFrom(t, twoLineCrateFiles("crates/aws-s3", "aws-s3"), "v1")
	dropped := twoLineCrateFiles("crates/aws-s3", "aws-s3")
	dropped["crates/aws-s3/_crate.cue"] = "crate: \"aws-s3\"\nversion: \"0.2.0\""
	delete(dropped, "crates/aws-s3/v1/_version.cue")
	delete(dropped, "crates/aws-s3/v1/definitions/bucket.yaml")

	app, err := cliInstall(t, inlineCratePackage(t, dropped), append(installed, appUsing("shop", "aws-s3/v1/bucket"))...)
	require.NoError(t, err)
	owned := ownedComponents(t, cliComponent(t, app, "crate-aws-s3"))
	require.Contains(t, owned, "aws-s3-v1-defs", "the line in use stays installed")
	assert.Equal(t, map[string]string{"aws-s3-v1-bucket": "true"}, memberNames(owned["aws-s3-v1-defs"]))
	v1 := firstObjectMeta(owned["aws-s3-v1-defs"])
	assert.Equal(t, "crate:aws-s3@0.2.0", v1["annotations"].(map[string]interface{})[oam.AnnotationDefinitionDeprecatedBy])

	app, err = cliInstall(t, inlineCratePackage(t, dropped), installed...)
	require.NoError(t, err)
	assert.NotContains(t, ownedComponents(t, cliComponent(t, app, "crate-aws-s3")), "aws-s3-v1-defs", "unused: the line goes")
}

// A member a new crate version drops from a line is kept as the cluster
// holds it, marked deprecated, while an Application uses it.
func TestCLIUpgradeKeepsAMemberTheCrateDropsInUse(t *testing.T) {
	both := s3CrateFiles("crates/aws-s3", "aws-s3")
	both["crates/aws-s3/v1/definitions/queue.yaml"] = strings.Replace(s3BucketDefinitionYAML, "name: bucket", "name: queue", 1)
	installed := installedFrom(t, both, "v1")
	dropped := s3CrateFiles("crates/aws-s3", "aws-s3")
	dropped["crates/aws-s3/_crate.cue"] = "crate: \"aws-s3\"\nversion: \"0.2.0\""

	app, err := cliInstall(t, inlineCratePackage(t, dropped), append(installed, appUsing("shop", "aws-s3/v1/queue"))...)
	require.NoError(t, err)
	owned := ownedComponents(t, cliComponent(t, app, "crate-aws-s3"))
	assert.Equal(t, map[string]string{"aws-s3-v1-bucket": "", "aws-s3-v1-queue": "true"}, memberNames(owned["aws-s3-v1-defs"]))

	app, err = cliInstall(t, inlineCratePackage(t, dropped), installed...)
	require.NoError(t, err)
	owned = ownedComponents(t, cliComponent(t, app, "crate-aws-s3"))
	assert.Equal(t, map[string]string{"aws-s3-v1-bucket": ""}, memberNames(owned["aws-s3-v1-defs"]), "unused: the member goes")
}

// installedCrateApplication is the crate Application an earlier version of
// the crate, c, rendered and the cluster holds.
func installedCrateApplication(t *testing.T, c *crate.Crate) client.Object {
	t.Helper()
	app, err := craterender.RenderApplication(c, "", nil)
	require.NoError(t, err)
	return &unstructured.Unstructured{Object: app}
}

// A line a new crate version drops is kept in use with the auxiliary
// objects the crate Application installed it with, so they are not
// collected, and they go with the line once nothing uses it. The earlier
// version kept them on the hub, so the crate Application is flat.
func TestCLIUpgradeKeepsADroppedLinesAuxiliaryObjects(t *testing.T) {
	previous := twoLineCrateFiles("crates/aws-s3", "aws-s3")
	previous["crates/aws-s3/_crate.cue"] = "crate: \"aws-s3\"\nversion: \"0.1.0\"\nplacement: \"hub\""
	previous["crates/aws-s3/v1/auxiliary/composition.yaml"] = "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: v1-composition\n"
	was := inlineCratePackage(t, previous).InlineCrates[0]
	installed := append(installedLine(t, was, "v1", nil), installedCrateApplication(t, was))
	dropped := twoLineCrateFiles("crates/aws-s3", "aws-s3")
	dropped["crates/aws-s3/_crate.cue"] = "crate: \"aws-s3\"\nversion: \"0.2.0\""
	delete(dropped, "crates/aws-s3/v1/_version.cue")
	delete(dropped, "crates/aws-s3/v1/definitions/bucket.yaml")

	app, err := cliInstall(t, inlineCratePackage(t, dropped), append(installed, appUsing("shop", "aws-s3/v1/bucket"))...)
	require.NoError(t, err)
	owned := ownedComponents(t, cliComponent(t, app, "crate-aws-s3"))
	require.Contains(t, owned, "aws-s3-v1-aux-hub", "the line in use keeps its auxiliary objects, on the hub where they were")
	assert.Equal(t, "v1-composition", firstObjectMeta(owned["aws-s3-v1-aux-hub"])["name"])
	assert.Equal(t, []interface{}{"deploy-crate-v1-hub"}, ownedStep(t, cliComponent(t, app, "crate-aws-s3"), "deploy-crate-v1-definitions")["dependsOn"],
		"its definitions still wait for them")

	app, err = cliInstall(t, inlineCratePackage(t, dropped), installed...)
	require.NoError(t, err)
	owned = ownedComponents(t, cliComponent(t, app, "crate-aws-s3"))
	assert.NotContains(t, owned, "aws-s3-v1-aux", "unused: they go with the line")
	assert.NotContains(t, owned, "aws-s3-v1-defs")
}

// A line whose members were deprecated by different versions reports the
// earliest of them, by semver.
func TestClusterCrateUsageReportsTheEarliestDeprecatedBy(t *testing.T) {
	member := func(name, by string) client.Object {
		return &v1beta1.ComponentDefinition{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: oam.SystemDefinitionNamespace,
			Labels:      map[string]string{velatypes.LabelDefinitionCrate: "aws-s3", velatypes.LabelDefinitionCrateAPIVersion: "v1"},
			Annotations: map[string]string{oam.AnnotationDefinitionDeprecatedBy: by}}}
	}
	cli := fake.NewClientBuilder().WithScheme(httpoption.Scheme).WithObjects(
		member("aws-s3-v1-bucket", "addon:storage@1.9.0"),
		member("aws-s3-v1-queue", "addon:storage@1.10.0"),
		member("aws-s3-v1-topic", ""),
	).Build()
	_, by, err := ClusterCrateUsage(cli)(context.Background(), "aws-s3", "v1", func(string, string) bool { return true })
	require.NoError(t, err)
	assert.Equal(t, "addon:storage@1.9.0", by)
}
