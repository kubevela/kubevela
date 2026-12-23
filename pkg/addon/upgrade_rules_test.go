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
	k8stypes "k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	velatypes "github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/oam"
	addonutil "github.com/oam-dev/kubevela/pkg/utils/addon"
	httpoption "github.com/oam-dev/kubevela/pkg/utils/common"
)

const crossplaneParams = "parameter: {version: *\"2.0.2\" | string}\n"

const crossplaneUpgrades = `upgrades: {
	version: parameter.version
	defaults: {skipMinor: "deny", major: "deny", downgrade: "deny"}
	allow: [{from: "~1.20.0", to: "~2.0.0", reason: "Crossplane 2 upgrades from 1.20, and the crossplane/v1 definitions keep working"}]
	deny: [{from: "<1.19.0", to: "~1.19.0", reason: "1.19 changed the lock format; go through 1.18.5 first"}]
	breaking: [{name: "lock-format", from: "<1.18.5", to: ">=1.18.5", message: "1.18.5 rewrites the package lock"}]
}
`

func crossplaneRules(t *testing.T) *UpgradeRules {
	t.Helper()
	c, err := ParseConditions("crossplane", crossplaneUpgrades, crossplaneParams)
	require.NoError(t, err)
	require.NotNil(t, c.Upgrades)
	return c.Upgrades
}

func TestParseUpgradeRules(t *testing.T) {
	u := crossplaneRules(t)
	assert.Equal(t, []string{"version"}, u.Version)
	assert.Equal(t, "deny", u.Defaults[MoveSkipMinor])
	assert.Equal(t, "allow", u.Defaults[MovePatch], "built-in defaults allow")
	assert.Len(t, u.Allow, 1)
	assert.Equal(t, "lock-format", u.Breaking[0].Name)

	cases := map[string]struct{ src, want string }{
		"an unknown kind":           {`upgrades: defaults: {sideways: "deny"}`, "upgrades.defaults.sideways is not a kind of move"},
		"a default other than deny": {`upgrades: defaults: {major: "maybe"}`, `upgrades.defaults.major must be "allow" or "deny"`},
		"a bad range":               {`upgrades: deny: [{from: "one", to: "2", reason: "r"}]`, `upgrades.deny[0].from "one" is not a version range`},
		"an entry with no reason":   {`upgrades: deny: [{from: "<1", to: "2"}]`, "upgrades.deny[0].reason is required"},
		"a boundary name":           {`upgrades: breaking: [{name: "Lock Format", from: "<1", to: ">=1", message: "m"}]`, `upgrades.breaking[0].name "Lock Format"`},
		"a version not a parameter": {`upgrades: version: "1.0.0"`, "upgrades.version names a parameter"},
		"an undeclared parameter":   {`upgrades: version: parameter.chart`, "parameter.chart is not declared"},
		"an unknown field":          {`upgrades: skip: true`, "upgrades.skip is not an upgrades field"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := ParseConditions("crossplane", tc.src, crossplaneParams)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
		})
	}
}

func TestDecideUpgrade(t *testing.T) {
	u := crossplaneRules(t)
	cases := map[string]struct {
		from, to, acks string
		kind           MoveKind
		refused        string
		needsAck       string
	}{
		"a patch":                  {from: "1.20.1", to: "1.20.4", kind: MovePatch},
		"one minor up":             {from: "1.19.2", to: "1.20.0", kind: MoveMinor},
		"no move":                  {from: "1.20.1", to: "1.20.1", kind: MoveNone},
		"a skipped minor":          {from: "1.18.5", to: "1.20.0", kind: MoveSkipMinor, refused: "skips a minor version"},
		"a major, opened by allow": {from: "1.20.3", to: "2.0.1", kind: MoveMajor},
		"a major from elsewhere":   {from: "1.19.0", to: "2.0.1", kind: MoveMajor, refused: "a major version"},
		"a deny entry first":       {from: "1.18.4", to: "1.19.0", kind: MoveMinor, refused: "1.19 changed the lock format"},
		"a downgrade":              {from: "1.20.0", to: "1.19.3", kind: MoveDowngrade, refused: "a downgrade"},
		"a patch downgrade":        {from: "1.20.4", to: "1.20.1", kind: MovePatchDowngrade},
		"a breaking boundary":      {from: "1.18.4", to: "1.18.5", kind: MovePatch, needsAck: "lock-format"},
		"acknowledged":             {from: "1.18.4", to: "1.18.5", kind: MovePatch, acks: "lock-format"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			var acks []string
			if tc.acks != "" {
				acks = []string{tc.acks}
			}
			d, err := u.Decide(tc.from, tc.to, acks)
			require.NoError(t, err)
			assert.Equal(t, tc.kind, d.Kind)
			if tc.refused != "" {
				assert.False(t, d.Allowed)
				assert.Contains(t, d.Reason, tc.refused)
				return
			}
			assert.True(t, d.Allowed, d.Reason)
			if tc.needsAck != "" {
				require.Len(t, d.Unacknowledged, 1)
				assert.Equal(t, tc.needsAck, d.Unacknowledged[0].Name)
			} else {
				assert.Empty(t, d.Unacknowledged)
			}
		})
	}
}

func TestNoRulesRefuseNothing(t *testing.T) {
	var u *UpgradeRules
	d, err := u.Decide("2.0.0", "1.0.0", nil)
	require.NoError(t, err)
	assert.True(t, d.Allowed)
}

func TestCheckUpgradeSuggestsARoute(t *testing.T) {
	u := crossplaneRules(t)
	published := []string{"1.18.4", "1.18.5", "1.19.0", "1.19.3", "1.20.0", "1.20.3", "2.0.0", "2.0.2"}
	err := u.Check("crossplane", "1.19.3", "2.0.2", []string{"lock-format"}, published)
	var refused *UpgradeRefusedError
	require.True(t, errors.As(err, &refused), "%v", err)
	assert.Equal(t, MoveMajor, refused.Kind)
	assert.Equal(t, []string{"1.20.3", "2.0.2"}, refused.RouteVersions())
	assert.Equal(t, `addon crossplane cannot upgrade from 1.19.3 to 2.0.2: a major version upgrade is not allowed
Upgrade through: 1.20.x, then 2.0.x
  1.19.3 -> 1.20.3: one minor version up
  1.20.3 -> 2.0.2: Crossplane 2 upgrades from 1.20, and the crossplane/v1 definitions keep working`, err.Error())

	err = u.Check("crossplane", "1.19.3", "2.0.2", nil, nil)
	require.True(t, errors.As(err, &refused))
	assert.Empty(t, refused.Route, "no published versions, no route")

	err = u.Check("crossplane", "1.18.4", "1.18.5", nil, published)
	var unacked *UpgradeNeedsAcknowledgementError
	require.True(t, errors.As(err, &unacked), "%v", err)
	assert.Equal(t, `addon crossplane upgrade from 1.18.4 to 1.18.5 crosses lock-format: 1.18.5 rewrites the package lock
Acknowledge it to go ahead: --acknowledge lock-format`, err.Error())

	assert.NoError(t, u.Check("crossplane", "1.20.0", "1.20.3", nil, published))
}

func TestResolveVersion(t *testing.T) {
	published := []string{"1.20.3", "2.0.0", "2.0.2", "2.1.0-rc.1"}
	cases := map[string]struct{ in, want, note string }{
		"concrete":          {in: "2.0.2", want: "2.0.2"},
		"with a v":          {in: "v2.0.2", want: "2.0.2"},
		"a range, resolved": {in: "^2", want: "2.0.2"},
		"x":                 {in: "1.x", want: "1.20.3"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got, note, err := ResolveVersion(tc.in, published)
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
			assert.Empty(t, note)
		})
	}
	got, note, err := ResolveVersion("^2", nil)
	require.NoError(t, err)
	assert.Equal(t, "2.0.0", got)
	assert.Equal(t, "^2 compared as 2.0.0, its lower bound: the published versions could not be read", note)

	_, _, err = ResolveVersion("latest", nil)
	assert.Error(t, err)
}

func crossplanePackage(t *testing.T, version string) *InstallPackage {
	t.Helper()
	c, err := ParseConditions("crossplane", crossplaneUpgrades+`upgrades: chart: {repo: "https://charts.example.io/stable", name: "crossplane"}
`, crossplaneParams)
	require.NoError(t, err)
	return &InstallPackage{Meta: Meta{Name: "crossplane", Version: version, Conditions: c}, Parameters: crossplaneParams}
}

func installedAddon(annotations map[string]string, labels map[string]string) *v1beta1.Application {
	return &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "addon-crossplane", Namespace: velatypes.DefaultKubeVelaNS, Annotations: annotations, Labels: labels}}
}

// An upgrade's compared version is checked against the one the installed
// plan recorded, with published versions read from the chart repository.
func TestCheckUpgrade(t *testing.T) {
	charts := func(_ context.Context, repo, chart string) ([]string, error) {
		assert.Equal(t, "https://charts.example.io/stable", repo)
		assert.Equal(t, "crossplane", chart)
		return []string{"1.19.3", "1.20.0", "1.20.3", "2.0.0", "2.0.2"}, nil
	}
	pkg := crossplanePackage(t, "3.0.0")
	// The plan asked for 1.20.0, but only 1.19.3 ever succeeded.
	installed := installedAddon(map[string]string{
		AnnotationAddonPlan:                 `{"addon":"crossplane","version":"2.4.0","upgradeVersion":"1.20.0"}`,
		oam.AnnotationAddonInstalledVersion: "1.19.3",
	}, nil)
	cli := fake.NewClientBuilder().WithScheme(httpoption.Scheme).WithObjects(installed).Build()

	_, _, err := CheckUpgrade(context.Background(), cli, pkg, map[string]any{"version": "^2"}, UpgradeInputs{ChartVersions: charts})
	var refused *UpgradeRefusedError
	require.True(t, errors.As(err, &refused), "%v", err)
	assert.Equal(t, "1.19.3", refused.From)
	assert.Equal(t, "2.0.2", refused.To, "^2 resolved against the chart's versions")
	assert.Equal(t, []string{"1.20.3", "2.0.2"}, refused.RouteVersions())

	compared, note, err := CheckUpgrade(context.Background(), cli, pkg, map[string]any{"version": "1.20.3"}, UpgradeInputs{ChartVersions: charts})
	require.NoError(t, err)
	assert.Equal(t, "1.20.3", compared)
	assert.Empty(t, note)

	offline := func(context.Context, string, string) ([]string, error) { return nil, errors.New("no route to host") }
	_, _, err = CheckUpgrade(context.Background(), cli, pkg, map[string]any{"version": "^2"}, UpgradeInputs{ChartVersions: offline})
	require.True(t, errors.As(err, &refused))
	assert.Equal(t, "2.0.0", refused.To, "lower bound")
	assert.Empty(t, refused.Route)
}

func TestCheckUpgradeFreshInstall(t *testing.T) {
	cli := fake.NewClientBuilder().WithScheme(httpoption.Scheme).Build()
	compared, _, err := CheckUpgrade(context.Background(), cli, crossplanePackage(t, "3.0.0"), map[string]any{"version": "1.0.0"},
		UpgradeInputs{ChartVersions: func(context.Context, string, string) ([]string, error) { return nil, nil }})
	require.NoError(t, err)
	assert.Equal(t, "1.0.0", compared, "recorded for the next upgrade")
}

// An addon with no recorded installed version skips rules that compare a
// parameter, with a note, and reads its version label for rules that
// compare the addon's own version.
func TestCheckUpgradeReadsAnOlderInstall(t *testing.T) {
	none := UpgradeInputs{ChartVersions: func(context.Context, string, string) ([]string, error) { return nil, nil }}
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: addonutil.Addon2SecName("crossplane"), Namespace: velatypes.DefaultKubeVelaNS},
		Data: map[string][]byte{AddonParameterDataKey: []byte(`{"version":"1.18.0"}`)}}
	cli := fake.NewClientBuilder().WithScheme(httpoption.Scheme).WithObjects(installedAddon(nil, nil), secret).Build()
	compared, note, err := CheckUpgrade(context.Background(), cli, crossplanePackage(t, "3.0.0"), map[string]any{"version": "1.20.0"}, none)
	require.NoError(t, err)
	assert.Equal(t, "1.20.0", compared)
	assert.Equal(t, "the installed parameter.version is not recorded, so the upgrade rules are not applied to this upgrade", note)
	required := none
	required.RequireInstalledVersion = true
	_, _, err = CheckUpgrade(context.Background(), cli, crossplanePackage(t, "3.0.0"), map[string]any{"version": "1.20.0"}, required)
	assert.EqualError(t, err, note, "an input that requires the installed version fails instead")

	byAddon, err := ParseConditions("x", `upgrades: defaults: downgrade: "deny"`, "")
	require.NoError(t, err)
	pkg := &InstallPackage{Meta: Meta{Name: "crossplane", Version: "1.0.0", Conditions: byAddon}}
	cli = fake.NewClientBuilder().WithScheme(httpoption.Scheme).WithObjects(installedAddon(nil, map[string]string{oam.LabelAddonVersion: "1.2.0"})).Build()
	_, _, err = CheckUpgrade(context.Background(), cli, pkg, nil, none)
	var refused *UpgradeRefusedError
	require.True(t, errors.As(err, &refused), "%v", err)
	assert.Equal(t, "addon crossplane cannot upgrade from 1.2.0 to 1.0.0: a downgrade is not allowed", err.Error())
}

func TestUnacknowledgedUpgradeNamesTheApplicationsItAffects(t *testing.T) {
	c, err := ParseConditions("x", `scenarios: legacy: {label: "Legacy API", when: parameter.legacy, example: parameter: legacy: true}
definitions: [{name: "old-bucket", scenario: "legacy"}]
upgrades: breaking: [{name: "v2", from: "<2.0.0", to: ">=2.0.0", message: "2.0 drops the legacy API"}]`, "parameter: {legacy: *false | bool}\n")
	require.NoError(t, err)
	pkg := &InstallPackage{Meta: Meta{Name: "x", Version: "2.0.0", Conditions: c}, Parameters: "parameter: {legacy: *false | bool}\n",
		Definitions: []ElementFile{{Name: "old-bucket.yaml", Data: "apiVersion: core.oam.dev/v1beta1\nkind: ComponentDefinition\nmetadata:\n  name: old-bucket\n"}}}
	planned, err := PlanFor(context.Background(), pkg, nil)
	require.NoError(t, err)

	installedDef := &v1beta1.ComponentDefinition{ObjectMeta: metav1.ObjectMeta{Name: "old-bucket", Namespace: velatypes.DefaultKubeVelaNS,
		OwnerReferences: []metav1.OwnerReference{{APIVersion: "core.oam.dev/v1beta1", Kind: "Application", Name: "addon-x", UID: "u"}}}}
	shop := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "shop", Namespace: "team-a"},
		Spec: v1beta1.ApplicationSpec{Components: []common.ApplicationComponent{{Name: "b", Type: "old-bucket"}}}}
	installed := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "addon-x", Namespace: velatypes.DefaultKubeVelaNS,
		Labels: map[string]string{oam.LabelAddonVersion: "1.4.0"}}}
	cli := fake.NewClientBuilder().WithScheme(httpoption.Scheme).WithObjects(installed, installedDef, shop).Build()

	listed := false
	_, _, err = CheckUpgrade(context.Background(), cli, planned, nil, UpgradeInputs{AddonVersions: func() []string { listed = true; return nil }})
	assert.False(t, listed, "versions are read only for a route")
	var unacked *UpgradeNeedsAcknowledgementError
	require.True(t, errors.As(err, &unacked), "%v", err)
	assert.Equal(t, []k8stypes.NamespacedName{{Namespace: "team-a", Name: "shop"}}, unacked.Affected)
	assert.Equal(t, `addon x upgrade from 1.4.0 to 2.0.0 crosses v2: 2.0 drops the legacy API
It leaves out definitions these Applications use:
  ComponentDefinition old-bucket: used by team-a/shop
Acknowledge it to go ahead: --acknowledge v2`, err.Error())
}

// The installed version is the controller's record of the last success, so
// updating the addon Application keeps it until a new success replaces it.
func TestCreateOrUpdateKeepsTheInstalledVersion(t *testing.T) {
	installed := installedAddon(map[string]string{oam.AnnotationAddonInstalledVersion: "2.0.0"}, nil)
	cli := fake.NewClientBuilder().WithScheme(httpoption.Scheme).WithObjects(installed).Build()
	h := &Installer{ctx: context.Background(), cli: cli}

	next := installedAddon(map[string]string{AnnotationAddonPlan: `{"addon":"crossplane","upgradeVersion":"2.1.0"}`}, nil)
	_, err := h.createOrUpdate(next)
	require.NoError(t, err)

	got := &v1beta1.Application{}
	require.NoError(t, cli.Get(context.Background(), client.ObjectKeyFromObject(installed), got))
	assert.Equal(t, "2.0.0", got.Annotations[oam.AnnotationAddonInstalledVersion])
	assert.NotEmpty(t, got.Annotations[AnnotationAddonPlan])
}
