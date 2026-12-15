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
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/oam"
	httpoption "github.com/oam-dev/kubevela/pkg/utils/common"
)

// urIndexServer serves a Helm repository index listing chart at versions.
func urIndexServer(t *testing.T, chart string, versions ...string) *httptest.Server {
	t.Helper()
	body := "apiVersion: v1\nentries:\n  " + chart + ":\n"
	for _, v := range versions {
		body += fmt.Sprintf("  - name: %s\n    version: %s\n    urls: [%s-%s.tgz]\n", chart, v, chart, v)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/index.yaml" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func urNoCharts(context.Context, string, string) ([]string, error) { return nil, nil }

func TestParseUpgradeRulesRefusesMalformedFields(t *testing.T) {
	cases := map[string]struct{ src, want string }{
		"upgrades not a struct":       {`upgrades: "all"`, "upgrades must be a struct"},
		"a literal version":           {`upgrades: {version: "1.0.0"} & {}`, "upgrades.version names a parameter"},
		"defaults not a struct":       {`upgrades: defaults: "deny"`, "upgrades.defaults must be a struct"},
		"breaking not a list":         {`upgrades: breaking: "v2"`, "upgrades.breaking must be a list"},
		"a boundary missing a field":  {`upgrades: breaking: [{name: "v2"}]`, "upgrades.breaking[0].from is required"},
		"a boundary named twice":      {`upgrades: breaking: [{name: "v2", from: "<2", to: ">=2", message: "m"}, {name: "v2", from: "<3", to: ">=3", message: "m"}]`, `upgrades.breaking[1].name "v2" is used twice`},
		"a boundary with a bad range": {`upgrades: breaking: [{name: "v2", from: "two", to: ">=2", message: "m"}]`, `upgrades.breaking[0].from "two" is not a version range`},
		"a chart with no version":     {`upgrades: chart: {repo: "https://charts.example.io", name: "c"}`, "upgrades.chart lists the versions of a parameter"},
		"a chart with no name":        {`upgrades: {version: parameter.version, chart: {repo: "https://charts.example.io"}}`, "upgrades.chart.name is required"},
		"allow not a list":            {`upgrades: allow: "all"`, "upgrades.allow must be a list"},
		"an entry not a struct":       {`upgrades: allow: ["1.x"]`, "upgrades.allow[0] must be a struct"},
		"an entry with an extra":      {`upgrades: allow: [{from: "1", to: "2", reason: "r", note: "n"}]`, "upgrades.allow[0].note is not allowed; it takes from, to, reason"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := ParseConditions("crossplane", tc.src, crossplaneParams)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
		})
	}
}

// A version path with no upgrades block is refused rather than ignored.
func TestReadUpgradesVersionWithoutUpgrades(t *testing.T) {
	fail := func(format string, args ...any) error { return fmt.Errorf(format, args...) }
	_, err := readUpgrades(map[string]any{}, []string{"version"}, fail)
	require.EqualError(t, err, "upgrades.version is set without upgrades")
	u, err := readUpgrades(map[string]any{}, nil, fail)
	require.NoError(t, err)
	assert.Nil(t, u)
}

func TestDecideRefusesVersionsThatDoNotParse(t *testing.T) {
	u := crossplaneRules(t)
	_, err := u.Decide("one", "1.0.0", nil)
	assert.ErrorContains(t, err, `installed version "one"`)
	_, err = u.Decide("1.0.0", "two", nil)
	assert.ErrorContains(t, err, `target version "two"`)
}

func TestCheckSkipsFreshInstallsAndNilRules(t *testing.T) {
	var none *UpgradeRules
	assert.NoError(t, none.Check("x", "2.0.0", "1.0.0", nil, nil))
	assert.NoError(t, crossplaneRules(t).Check("x", "", "9.0.0", nil, nil), "a fresh install")
	assert.ErrorContains(t, crossplaneRules(t).Check("x", "latest", "1.0.0", nil, nil), `addon x: installed version "latest"`)
}

func TestUnacknowledgedErrorNamesEveryBoundary(t *testing.T) {
	err := &UpgradeNeedsAcknowledgementError{Addon: "x", From: "1.0.0", To: "3.0.0", Boundaries: []BreakingBoundary{
		{Name: "v2", Message: "2.0 drops the legacy API"}, {Name: "v3", Message: "3.0 renames the CRDs"},
	}}
	assert.Equal(t, `addon x upgrade from 1.0.0 to 3.0.0 crosses v2: 2.0 drops the legacy API
It also crosses v3: 3.0 renames the CRDs
Acknowledge them to go ahead: --acknowledge v2 --acknowledge v3`, err.Error())
}

func TestRouteForADowngrade(t *testing.T) {
	c, err := ParseConditions("x", `upgrades: {
	defaults: downgrade: "deny"
	allow: [{from: "~2.0.0", to: "~1.5.0", reason: "2.0 downgrades to 1.5"}, {from: "~1.5.0", to: "~1.0.0", reason: "1.5 downgrades to 1.0"}]
}`, "")
	require.NoError(t, err)
	u := c.Upgrades
	published := []string{"1.0.0", "1.5.0", "1.5.2", "1.6.0-rc.1", "not-a-version", "2.0.0"}

	err = u.Check("x", "2.0.0", "1.0.0", nil, published)
	var refused *UpgradeRefusedError
	require.True(t, errors.As(err, &refused), "%v", err)
	assert.Equal(t, []string{"1.5.2", "1.0.0"}, refused.RouteVersions(), "prereleases and unparseable versions are passed over")

	err = u.Check("x", "2.0.0", "0.9.0", nil, append(published, "0.9.0"))
	require.True(t, errors.As(err, &refused), "%v", err)
	assert.Nil(t, refused.Route, "no chain of allowed moves reaches 0.9.0")
}

func TestResolveVersionFailures(t *testing.T) {
	_, _, err := ResolveVersion("^3", []string{"1.0.0", "2.0.0"})
	assert.EqualError(t, err, "no published version is in ^3")

	_, _, err = ResolveVersion(">=1.0.0 <2.0.0", nil)
	assert.ErrorContains(t, err, `range ">=1.0.0 <2.0.0" has no single lower bound; the published versions are needed`)

	_, _, err = ResolveVersion("!=1.0.0", nil)
	assert.ErrorContains(t, err, `range "!=1.0.0" has no single lower bound`)

	got, note, err := ResolveVersion("1.x", nil)
	require.NoError(t, err)
	assert.Equal(t, "1.0.0", got)
	assert.Contains(t, note, "1.x compared as 1.0.0")
}

func TestCheckUpgradeParameterErrors(t *testing.T) {
	cli := fake.NewClientBuilder().WithScheme(httpoption.Scheme).Build()
	pkg := crossplanePackage(t, "3.0.0")

	_, _, err := CheckUpgrade(context.Background(), cli, pkg, map[string]any{"version": 3}, UpgradeInputs{ChartVersions: urNoCharts})
	assert.ErrorContains(t, err, "addon crossplane: parameter.version has no version")

	_, _, err = CheckUpgrade(context.Background(), cli, pkg, map[string]any{"version": "latest"}, UpgradeInputs{ChartVersions: urNoCharts})
	assert.ErrorContains(t, err, `addon crossplane: parameter.version: "latest" is not a version or a version range`)

	broken := *pkg
	broken.Parameters = "parameter: {"
	_, _, err = CheckUpgrade(context.Background(), cli, &broken, nil, UpgradeInputs{ChartVersions: urNoCharts})
	assert.ErrorContains(t, err, "addon crossplane: parameter.cue")

	byAddon, err := ParseConditions("x", `upgrades: defaults: downgrade: "deny"`, "")
	require.NoError(t, err)
	_, _, err = CheckUpgrade(context.Background(), cli, &InstallPackage{Meta: Meta{Name: "x", Version: "latest", Conditions: byAddon}}, nil, UpgradeInputs{})
	assert.ErrorContains(t, err, `addon x: version: "latest" is not a version`)
}

// With no arguments the parameter's default is compared.
func TestCheckUpgradeComparesTheDefault(t *testing.T) {
	cli := fake.NewClientBuilder().WithScheme(httpoption.Scheme).Build()
	compared, note, err := CheckUpgrade(context.Background(), cli, crossplanePackage(t, "3.0.0"), nil, UpgradeInputs{ChartVersions: urNoCharts})
	require.NoError(t, err)
	assert.Equal(t, "2.0.2", compared)
	assert.Empty(t, note)
}

// The installed version a parameter range stands for is resolved through the
// same published versions CheckUpgrade reads for the target.
func TestInstalledParameterVersion(t *testing.T) {
	ctx := context.Background()
	pkg := crossplanePackage(t, "3.0.0")
	published := func(context.Context, string, string) ([]string, error) {
		return []string{"1.19.3", "1.20.0", "1.20.3", "2.0.0", "2.0.2"}, nil
	}

	got, err := InstalledParameterVersion(ctx, pkg, map[string]any{"version": "^1.20"}, UpgradeInputs{ChartVersions: published})
	require.NoError(t, err)
	assert.Equal(t, "1.20.3", got, "a range is the highest published version it allows")

	got, err = InstalledParameterVersion(ctx, pkg, map[string]any{"version": "^1.20"}, UpgradeInputs{ChartVersions: urNoCharts})
	require.NoError(t, err)
	assert.Equal(t, "1.20.0", got, "without published versions a range is its lower bound")

	got, err = InstalledParameterVersion(ctx, pkg, nil, UpgradeInputs{ChartVersions: urNoCharts})
	require.NoError(t, err)
	assert.Equal(t, "2.0.2", got, "no arguments compare the parameter's default")

	_, err = InstalledParameterVersion(ctx, pkg, map[string]any{"version": "^3"}, UpgradeInputs{ChartVersions: published})
	assert.ErrorContains(t, err, "no published version is in ^3")

	byAddon, err := ParseConditions("x", `upgrades: defaults: downgrade: "deny"`, "")
	require.NoError(t, err)
	got, err = InstalledParameterVersion(ctx, &InstallPackage{Meta: Meta{Name: "x", Version: "1.0.0", Conditions: byAddon}}, nil, UpgradeInputs{})
	require.NoError(t, err)
	assert.Empty(t, got, "rules that compare the addon's version record nothing")

	noDefault := *pkg
	noDefault.Parameters = "parameter: version: string\n"
	_, err = InstalledParameterVersion(ctx, &noDefault, nil, UpgradeInputs{})
	assert.ErrorContains(t, err, "has no version")
}

func TestCheckUpgradeReadError(t *testing.T) {
	cli := fake.NewClientBuilder().WithScheme(httpoption.Scheme).WithInterceptorFuncs(interceptor.Funcs{
		Get: func(context.Context, client.WithWatch, client.ObjectKey, client.Object, ...client.GetOption) error {
			return errURBoom
		},
	}).Build()
	_, _, err := CheckUpgrade(context.Background(), cli, crossplanePackage(t, "3.0.0"), map[string]any{"version": "1.0.0"}, UpgradeInputs{ChartVersions: urNoCharts})
	require.ErrorIs(t, err, errURBoom)
	assert.Contains(t, err.Error(), "read the installed addon crossplane")
}

// A range compared by its lower bound, against an install with nothing
// recorded, carries both notes.
func TestCheckUpgradeJoinsNotes(t *testing.T) {
	cli := fake.NewClientBuilder().WithScheme(httpoption.Scheme).WithObjects(installedAddon(nil, nil)).Build()
	offline := func(context.Context, string, string) ([]string, error) { return nil, errors.New("no route to host") }
	compared, note, err := CheckUpgrade(context.Background(), cli, crossplanePackage(t, "3.0.0"), map[string]any{"version": "^2"}, UpgradeInputs{ChartVersions: offline})
	require.NoError(t, err)
	assert.Equal(t, "2.0.0", compared)
	assert.Equal(t, "^2 compared as 2.0.0, its lower bound: the published versions could not be read; "+
		"the installed parameter.version is not recorded, so the upgrade rules are not applied to this upgrade", note)
}

// Rules on a parameter with no chart have no published versions to read.
func TestCheckUpgradeWithoutAChart(t *testing.T) {
	c, err := ParseConditions("crossplane", crossplaneUpgrades, crossplaneParams)
	require.NoError(t, err)
	pkg := &InstallPackage{Meta: Meta{Name: "crossplane", Version: "3.0.0", Conditions: c}, Parameters: crossplaneParams}
	cli := fake.NewClientBuilder().WithScheme(httpoption.Scheme).Build()
	listed := false
	compared, note, err := CheckUpgrade(context.Background(), cli, pkg, map[string]any{"version": "^2"},
		UpgradeInputs{ChartVersions: func(context.Context, string, string) ([]string, error) { listed = true; return nil, nil }})
	require.NoError(t, err)
	assert.False(t, listed)
	assert.Equal(t, "2.0.0", compared)
	assert.Contains(t, note, "its lower bound")
}

// Rules on the addon's own version route a refused upgrade through the
// registry's versions.
func TestCheckUpgradeRoutesThroughAddonVersions(t *testing.T) {
	c, err := ParseConditions("x", `upgrades: defaults: skipMinor: "deny"`, "")
	require.NoError(t, err)
	pkg := &InstallPackage{Meta: Meta{Name: "x", Version: "1.2.0", Conditions: c}}
	installed := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "addon-x", Namespace: "vela-system",
		Labels: map[string]string{oam.LabelAddonVersion: "1.0.0"}}}
	cli := fake.NewClientBuilder().WithScheme(httpoption.Scheme).WithObjects(installed).Build()
	_, _, err = CheckUpgrade(context.Background(), cli, pkg, nil, UpgradeInputs{AddonVersions: func() []string {
		return []string{"1.0.0", "1.1.0", "1.1.3", "1.2.0"}
	}})
	var refused *UpgradeRefusedError
	require.True(t, errors.As(err, &refused), "%v", err)
	assert.Equal(t, []string{"1.1.3", "1.2.0"}, refused.RouteVersions())
}

func urBreakingPackage(t *testing.T, definitions []ElementFile) *InstallPackage {
	t.Helper()
	c, err := ParseConditions("x", `upgrades: breaking: [{name: "v2", from: "<2.0.0", to: ">=2.0.0", message: "2.0 drops the legacy API"}]`, "")
	require.NoError(t, err)
	return &InstallPackage{Meta: Meta{Name: "x", Version: "2.0.0", Conditions: c}, Definitions: definitions,
		Plan: &Plan{Addon: "x", Version: "2.0.0", Definitions: map[string]bool{"old": false}}}
}

func TestCheckUpgradeAffectedApplicationsErrors(t *testing.T) {
	installed := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "addon-x", Namespace: "vela-system",
		Labels: map[string]string{oam.LabelAddonVersion: "1.0.0"}}}

	t.Run("a definition that does not render", func(t *testing.T) {
		cli := fake.NewClientBuilder().WithScheme(httpoption.Scheme).WithObjects(installed).Build()
		pkg := urBreakingPackage(t, []ElementFile{{Name: "old.yaml", Data: "kind: [unclosed"}})
		_, _, err := CheckUpgrade(context.Background(), cli, pkg, nil, UpgradeInputs{})
		assert.ErrorContains(t, err, "render definition file old.yaml")
	})
	t.Run("reading the definitions fails", func(t *testing.T) {
		cli := fake.NewClientBuilder().WithScheme(httpoption.Scheme).WithObjects(installed).WithInterceptorFuncs(interceptor.Funcs{
			Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
				if _, ok := obj.(*v1beta1.Application); ok {
					return c.Get(ctx, key, obj, opts...)
				}
				return errURBoom
			},
		}).Build()
		pkg := urBreakingPackage(t, []ElementFile{{Name: "old.yaml", Data: "apiVersion: core.oam.dev/v1beta1\nkind: ComponentDefinition\nmetadata:\n  name: old\n"}})
		_, _, err := CheckUpgrade(context.Background(), cli, pkg, nil, UpgradeInputs{})
		require.ErrorIs(t, err, errURBoom)
	})
}

// With no lister given, a chart's versions are read from its repository's index.
func TestCheckUpgradeReadsTheChartIndex(t *testing.T) {
	srv := urIndexServer(t, "crossplane", "1.20.3", "2.0.0", "2.0.2")
	c, err := ParseConditions("crossplane", crossplaneUpgrades+`upgrades: chart: {repo: "`+srv.URL+`", name: "crossplane"}
`, crossplaneParams)
	require.NoError(t, err)
	pkg := &InstallPackage{Meta: Meta{Name: "crossplane", Version: "3.0.0", Conditions: c}, Parameters: crossplaneParams}
	cli := fake.NewClientBuilder().WithScheme(httpoption.Scheme).Build()
	compared, note, err := CheckUpgrade(context.Background(), cli, pkg, map[string]any{"version": "^2"}, UpgradeInputs{})
	require.NoError(t, err)
	assert.Equal(t, "2.0.2", compared)
	assert.Empty(t, note)
}

func TestAddonVersionsIn(t *testing.T) {
	ctx := context.Background()
	srv := urIndexServer(t, "x", "1.0.0", "1.1.0")
	scheme := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(scheme))
	cli := fake.NewClientBuilder().WithScheme(scheme).Build()
	store := NewRegistryDataStore(cli)
	require.NoError(t, store.AddRegistry(ctx, Registry{Name: "helm", Helm: &HelmSource{URL: srv.URL}}))
	require.NoError(t, store.AddRegistry(ctx, Registry{Name: "bare"}))
	require.NoError(t, store.AddRegistry(ctx, Registry{Name: "down", Helm: &HelmSource{URL: "http://127.0.0.1:1"}}))
	require.NoError(t, store.AddRegistry(ctx, Registry{Name: "misconfigured", Helm: &HelmSource{URL: "oci://127.0.0.1:1/addons", Password: "p"}}))

	assert.ElementsMatch(t, []string{"1.0.0", "1.1.0"}, AddonVersionsIn(ctx, cli, "helm", "x"))
	assert.Nil(t, AddonVersionsIn(ctx, cli, "missing", "x"), "no such registry")
	assert.Nil(t, AddonVersionsIn(ctx, cli, "bare", "x"), "not a versioned registry")
	assert.Nil(t, AddonVersionsIn(ctx, cli, "down", "x"), "the registry cannot be read")
	assert.Nil(t, AddonVersionsIn(ctx, cli, "misconfigured", "x"), "the registry's credential is not usable")
	assert.Nil(t, AddonVersionsIn(ctx, cli, "helm", "y"), "an addon the registry does not list")
}
