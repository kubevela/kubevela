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
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	velatypes "github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/crate/naming"
	"github.com/oam-dev/kubevela/pkg/oam"
	httpoption "github.com/oam-dev/kubevela/pkg/utils/common"
)

// stampReplaces marks labels and annotations as replacing olds.
func stampReplaces(t *testing.T, labels, annotations map[string]string, olds ...string) {
	t.Helper()
	stamped, value, err := naming.ReplacesStamp(olds)
	require.NoError(t, err)
	for k, v := range stamped {
		labels[k] = v
	}
	annotations[naming.AnnoReplacesKey] = value
}

func renderedReplacing(t *testing.T, kind, name string, olds ...string) *unstructured.Unstructured {
	u := renderedDef(kind, name)
	labels, annotations := map[string]string{}, map[string]string{}
	stampReplaces(t, labels, annotations, olds...)
	u.SetLabels(labels)
	u.SetAnnotations(annotations)
	return u
}

// A definition the new version drops is kept, deprecated, while
// Applications use it, even when a definition it renders replaces it: an
// Application naming it resolves to it, exactly, while it exists. One nothing
// uses is collected.
func TestPlanUpgradeKeepsAReplacedDefinitionWhileUsed(t *testing.T) {
	ctx := context.Background()
	cli := urClient(interceptor.Funcs{},
		dropTrait("scaler", ownedBy("addon-x"), nil, nil),
		dropTrait("sizer", ownedBy("addon-x"), map[string]string{oam.LabelDefinitionDeprecated: "true"},
			map[string]string{oam.AnnotationDefinitionDeprecatedBy: "addon:x@1.5.0"}),
		dropTrait("meter", ownedBy("addon-x"), nil, nil),
		appUsingTrait("shop", "scaler"),
		appUsingTrait("tea", "sizer"),
	)
	rendered := []*unstructured.Unstructured{renderedReplacing(t, "TraitDefinition", "scaler-next", "scaler", "sizer", "meter")}

	up, err := PlanUpgrade(ctx, cli, "addon-x", nil, rendered)
	require.NoError(t, err)
	assert.Equal(t, []DefinitionRef{{Kind: "TraitDefinition", Name: "meter"}}, up.Prune)
	assert.Equal(t, []DeprecatedDefinition{
		{DefinitionRef: DefinitionRef{Kind: "TraitDefinition", Name: "scaler"}, UsedBy: []types.NamespacedName{{Namespace: "team-a", Name: "shop"}}},
		{DefinitionRef: DefinitionRef{Kind: "TraitDefinition", Name: "sizer"}, By: "addon:x@1.5.0", UsedBy: []types.NamespacedName{{Namespace: "team-a", Name: "tea"}}},
	}, up.Deprecate)

	kept, err := DeprecatedInUse(ctx, cli, "addon-x", "addon:x@2.0.0", nil, rendered)
	require.NoError(t, err)
	require.Len(t, kept, 2, "the addon component keeps them too")
}

// A rename chain keeps every Application parsing: swap-suite 1.1.0 ships
// swap-new replacing swap-old, and 1.2.0 ships swap-newer replacing
// swap-new only. An Application redirected from swap-old to swap-new keeps
// swap-new, and one pinned to swap-old@v1 keeps swap-old.
func TestPlanUpgradeKeepsARenameChainParsing(t *testing.T) {
	ctx := context.Background()
	next := dropTrait("swap-new", ownedBy("addon-swap-suite"), map[string]string{}, map[string]string{})
	stampReplaces(t, next.Labels, next.Annotations, "swap-old")
	pinned := appUsingTrait("pinned", "swap-old@v1")
	cli := urClient(interceptor.Funcs{}, next, appUsingTrait("shop", "swap-old"))

	rendered := []*unstructured.Unstructured{renderedReplacing(t, "TraitDefinition", "swap-newer", "swap-new")}
	up, err := PlanUpgrade(ctx, cli, "addon-swap-suite", nil, rendered)
	require.NoError(t, err)
	assert.Empty(t, up.Prune, "shop resolves through swap-new")
	assert.Equal(t, []DeprecatedDefinition{
		{DefinitionRef: DefinitionRef{Kind: "TraitDefinition", Name: "swap-new"}, UsedBy: []types.NamespacedName{{Namespace: "team-a", Name: "shop"}}},
	}, up.Deprecate)

	old := dropTrait("swap-old", ownedBy("addon-swap-suite"), nil, nil)
	cli = urClient(interceptor.Funcs{}, old, pinned)
	rendered = []*unstructured.Unstructured{renderedReplacing(t, "TraitDefinition", "swap-new", "swap-old")}
	up, err = PlanUpgrade(ctx, cli, "addon-swap-suite", nil, rendered)
	require.NoError(t, err)
	assert.Empty(t, up.Prune, "a pinned use keeps the definition, and with it its revisions")
	assert.Equal(t, []DeprecatedDefinition{
		{DefinitionRef: DefinitionRef{Kind: "TraitDefinition", Name: "swap-old"}, UsedBy: []types.NamespacedName{{Namespace: "team-a", Name: "pinned"}}},
	}, up.Deprecate)
}

// Once the old definition is gone, an Application naming it uses the
// definition replacing it: the in-use scan and the disable guard count it.
func TestAnApplicationNamingAReplacedTypeUsesTheReplacement(t *testing.T) {
	ctx := context.Background()
	next := dropTrait("scaler-next", ownedBy("addon-x"), map[string]string{}, map[string]string{})
	stampReplaces(t, next.Labels, next.Annotations, "scaler")
	cli := urClient(interceptor.Funcs{}, next, appUsingTrait("shop", "scaler"))

	users, err := definitionUsers(ctx, cli)
	require.NoError(t, err)
	assert.Equal(t, []types.NamespacedName{{Namespace: "team-a", Name: "shop"}}, users["TraitDefinition/scaler-next"])

	addonApp := v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "addon-x", Namespace: velatypes.DefaultKubeVelaNS,
		Annotations: map[string]string{traitDefAnnotation: "scaler-next"}}}
	used, err := checkAddonHasBeenUsed(ctx, cli, "x", addonApp, nil)
	require.NoError(t, err)
	require.Len(t, used, 1, "disabling the addon is refused while the replaced type is in use")
	assert.Equal(t, "shop", used[0].Name)
}

// replacingYAML is the bucket definition named name, replacing olds.
func replacingYAML(name string, olds ...string) string {
	labels, value, _ := naming.ReplacesStamp(olds)
	meta := "metadata:\n  name: " + name + "\n  labels:\n"
	for k, v := range labels {
		meta += "    " + k + ": \"" + v + "\"\n"
	}
	meta += "  annotations:\n    " + naming.AnnoReplacesKey + ": \"" + value + "\"\n"
	return strings.Replace(s3BucketDefinitionYAML, "metadata:\n  name: bucket\n", meta, 1)
}

// A line or member the plan leaves out is not kept for the Applications
// using it when an installed definition replaces it.
func TestKeepCrateLinesUsedSkipsWhatAnInstalledDefinitionReplaces(t *testing.T) {
	ctx := context.Background()
	files := twoLineCrateFiles("crates/aws-s3", "aws-s3")
	files["crates/aws-s3/v1/definitions/queue.yaml"] = strings.Replace(s3BucketDefinitionYAML, "name: bucket", "name: queue", 1)
	files["crates/aws-s3/v2/definitions/bucket.yaml"] = replacingYAML("bucket", "aws-s3/v1/bucket")

	pkg := inlineCratePackage(t, files)
	pkg.Plan = &Plan{Addon: "storage", Version: "2.0.0", Crates: map[string]CratePlan{"aws-s3": {Lines: map[string]bool{"v1": false, "v2": true}}}}
	require.NoError(t, KeepCrateLinesUsed(ctx, pkg, ReferencedCrateUsage([]string{"aws-s3/v1/bucket"})))
	assert.Empty(t, pkg.Plan.Crates["aws-s3"].DeprecatedLines, "the only member in use is replaced")

	pkg = inlineCratePackage(t, files)
	pkg.Plan = &Plan{Addon: "storage", Version: "2.0.0", Crates: map[string]CratePlan{"aws-s3": {Lines: map[string]bool{"v1": false, "v2": true}}}}
	require.NoError(t, KeepCrateLinesUsed(ctx, pkg, ReferencedCrateUsage([]string{"aws-s3/v1/bucket", "aws-s3/v1/queue"})))
	assert.Equal(t, map[string]string{"v1": "addon:storage@2.0.0"}, pkg.Plan.Crates["aws-s3"].DeprecatedLines, "a member not replaced keeps the line")

	files["crates/aws-s3/v1/definitions/bucket.yaml"] = replacingYAML("bucket", "aws-s3/v1/queue")
	pkg = inlineCratePackage(t, files)
	pkg.Plan = &Plan{Addon: "storage", Version: "2.0.0", Definitions: map[string]bool{"aws-s3/v1/queue": false}}
	require.NoError(t, KeepCrateLinesUsed(ctx, pkg, ReferencedCrateUsage([]string{"aws-s3/v1/queue"})))
	assert.Empty(t, pkg.Plan.Crates["aws-s3"].DeprecatedDefinitions, "the member left out is replaced by one installed")
}

// usedOnCluster runs KeepCrateLinesInUse for pkg against installed and an
// Application using typ.
func usedOnCluster(t *testing.T, pkg *InstallPackage, installed []client.Object, typ string) {
	t.Helper()
	cli := fake.NewClientBuilder().WithScheme(httpoption.Scheme).WithObjects(append(installed, appUsing("shop", typ))...).Build()
	require.NoError(t, KeepCrateLinesInUse(context.Background(), cli, pkg))
}

// A definition of another kind replacing a used member does not stand in for
// it, so its line is kept.
func TestKeepCrateLinesUsedKeepsWhatAnotherKindReplaces(t *testing.T) {
	files := twoLineCrateFiles("crates/aws-s3", "aws-s3")
	installed := installedFrom(t, files, "v1")
	files["crates/aws-s3/v2/definitions/sizer.yaml"] = strings.Replace(replacingYAML("sizer", "aws-s3/v1/bucket"),
		"kind: ComponentDefinition", "kind: TraitDefinition", 1)
	pkg := inlineCratePackage(t, files)
	pkg.Plan = &Plan{Addon: "storage", Version: "2.0.0", Crates: map[string]CratePlan{"aws-s3": {Lines: map[string]bool{"v1": false, "v2": true}}}}

	usedOnCluster(t, pkg, installed, "aws-s3/v1/bucket")
	assert.Equal(t, map[string]string{"v1": "addon:storage@2.0.0"}, pkg.Plan.Crates["aws-s3"].DeprecatedLines)
}

// A member the new version drops from a line it leaves out is not counted
// for the line when an installed definition replaces it.
func TestKeepCrateLinesUsedSkipsADroppedMemberThatIsReplaced(t *testing.T) {
	old := twoLineCrateFiles("crates/aws-s3", "aws-s3")
	old["crates/aws-s3/v1/definitions/queue.yaml"] = strings.Replace(s3BucketDefinitionYAML, "name: bucket", "name: queue", 1)
	installed := installedFrom(t, old, "v1")

	files := twoLineCrateFiles("crates/aws-s3", "aws-s3")
	files["crates/aws-s3/v2/definitions/queue.yaml"] = replacingYAML("queue", "aws-s3/v1/queue")
	pkg := inlineCratePackage(t, files)
	pkg.Plan = &Plan{Addon: "storage", Version: "2.0.0", Crates: map[string]CratePlan{"aws-s3": {Lines: map[string]bool{"v1": false, "v2": true}}}}

	usedOnCluster(t, pkg, installed, "aws-s3/v1/queue")
	assert.Empty(t, pkg.Plan.Crates["aws-s3"].DeprecatedLines)
}
