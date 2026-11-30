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
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	velatypes "github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/crate"
	"github.com/oam-dev/kubevela/pkg/oam"
	addonutil "github.com/oam-dev/kubevela/pkg/utils/addon"
	httpoption "github.com/oam-dev/kubevela/pkg/utils/common"
)

var gatewayRef = APIRef{Group: "gateway.networking.k8s.io", Kind: "Gateway"}

func renderedHub() *HubContext {
	return &HubContext{KubernetesVersion: "v1.31.2", VelaVersion: "v1.12.0", FeatureGates: map[string]bool{"EnableGlobalPolicies": false, "EnableCrateComponent": true}}
}

func TestRenderAppRecordsTheFactsItRenderedWith(t *testing.T) {
	ctx := context.Background()
	pkg := planPackage(t)
	pkg.Hub = renderedHub()
	app, _, err := RenderApp(ctx, pkg, nil, nil)
	require.NoError(t, err)
	facts, err := ReadRenderedFacts(app)
	require.NoError(t, err)
	assert.Equal(t, &RenderedFacts{Namespace: velatypes.DefaultKubeVelaNS, KubernetesVersion: "v1.31.2", VelaVersion: "v1.12.0",
		FeatureGates: map[string]bool{"EnableGlobalPolicies": false, "EnableCrateComponent": true},
		APIs:         map[string]APIRef{"gateway": gatewayRef, "argocd": {Group: "argoproj.io", Kind: "Application"}}}, facts)
	assert.NotContains(t, app.Annotations[oam.AnnotationAddonRenderedWith], "served", "whether an API is served is the plan's")

	app, _, err = RenderApp(ctx, hubPackage(), nil, nil)
	require.NoError(t, err)
	facts, err = ReadRenderedFacts(app)
	require.NoError(t, err)
	assert.Equal(t, &RenderedFacts{Namespace: velatypes.DefaultKubeVelaNS}, facts, "unknown facts are not recorded")

	facts, err = ReadRenderedFacts(&v1beta1.Application{})
	require.NoError(t, err)
	assert.Nil(t, facts, "an addon rendered before facts were recorded")

	_, err = ReadRenderedFacts(&v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "addon-kit", Annotations: map[string]string{oam.AnnotationAddonRenderedWith: "{"}}})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "application addon-kit: annotation addons.oam.dev/rendered-with")
}

// driftInstalled is crossplane installed with args against the gateway
// API served or not, rendered on renderedHub, from registry "r".
func driftInstalled(t *testing.T, args map[string]any, gateway bool) *v1beta1.Application {
	t.Helper()
	pkg := planPackage(t)
	plan, err := PlanAddon(context.Background(), pkg, args, map[string]bool{"gateway": gateway, "argocd": false})
	require.NoError(t, err)
	pkg.Plan, pkg.Hub = plan, renderedHub()
	app, _, err := RenderApp(context.Background(), pkg, nil, args)
	require.NoError(t, err)
	require.NoError(t, RecordPlan(app, plan))
	app.Labels[oam.LabelAddonRegistry] = "r"
	return app
}

// driftHub is the hub now: its versions, gates, and the kinds it serves as
// group/Kind.
func driftHub(kubernetes, vela string, gates map[string]bool, served ...string) HubReader {
	return func() (crate.Cluster, crate.Facts, error) {
		serves := map[string]bool{}
		for _, s := range served {
			serves[s] = true
		}
		return crate.Cluster{KubernetesVersion: crate.Version{GitVersion: kubernetes}, VelaVersion: vela}, crate.Facts{
			KubernetesVersion: kubernetes, VelaVersion: vela, FeatureGates: gates,
			Gate: func(name string) (bool, bool) {
				on, known := gates[name]
				return on, known
			},
			Serves: func(group, kind string) (bool, error) { return serves[group+"/"+kind], nil },
		}, nil
	}
}

func samePackage(t *testing.T) PackageReader {
	return func(_ context.Context, registry, name, version string) (*InstallPackage, error) {
		assert.Equal(t, []string{"r", "crossplane", "1.0.0"}, []string{registry, name, version})
		return planPackage(t), nil
	}
}

func changeLines(d *RenderDrift) []string {
	var out []string
	for _, c := range d.Changes {
		out = append(out, c.String())
	}
	return out
}

var cliAppliesAt = []RenderTrigger{{Kind: TriggerAddonUpgrade}, {Kind: TriggerAddonEnableChangedParameters}}

func TestCheckRenderDrift(t *testing.T) {
	ctx := context.Background()
	cli := icClient(interceptor.Funcs{})
	gates := map[string]bool{"EnableGlobalPolicies": false, "EnableCrateComponent": true}
	llm := map[string]any{"llm": true}

	t.Run("an unchanged hub", func(t *testing.T) {
		d, err := CheckRenderDrift(ctx, cli, driftInstalled(t, llm, false), llm, DriftInputs{Hub: driftHub("v1.31.2", "v1.12.0", gates), Package: samePackage(t)})
		require.NoError(t, err)
		assert.Nil(t, d)
	})
	t.Run("an addon rendered before facts were recorded", func(t *testing.T) {
		app := driftInstalled(t, llm, false)
		delete(app.Annotations, oam.AnnotationAddonRenderedWith)
		d, err := CheckRenderDrift(ctx, cli, app, llm, DriftInputs{Hub: driftHub("v1.32.0", "v1.12.0", gates)})
		require.NoError(t, err)
		assert.Nil(t, d)
	})
	t.Run("versions and gates leave the plan as it is", func(t *testing.T) {
		d, err := CheckRenderDrift(ctx, cli, driftInstalled(t, llm, false), llm, DriftInputs{
			Hub: driftHub("v1.32.0", "v1.12.1", map[string]bool{"EnableGlobalPolicies": true, "EnableCrateComponent": true, "EnableNew": true})})
		require.NoError(t, err)
		require.NotNil(t, d)
		assert.Equal(t, []string{"kubernetes v1.31.2 -> v1.32.0", "vela v1.12.0 -> v1.12.1",
			"featureGates.EnableGlobalPolicies false -> true", "featureGates.EnableNew unknown -> true"}, changeLines(d))
		assert.True(t, d.PlanUnaffected)
		assert.Nil(t, d.Plan)
		assert.Empty(t, d.PlanUnknown)
		assert.Equal(t, cliAppliesAt, d.AppliesAt)
	})
	t.Run("gates read where none were", func(t *testing.T) {
		app := driftInstalled(t, llm, false)
		facts, err := ReadRenderedFacts(app)
		require.NoError(t, err)
		facts.FeatureGates = nil
		b, err := json.Marshal(facts)
		require.NoError(t, err)
		app.Annotations[oam.AnnotationAddonRenderedWith] = string(b)
		d, err := CheckRenderDrift(ctx, cli, app, llm, DriftInputs{Hub: driftHub("v1.31.2", "v1.12.0", gates)})
		require.NoError(t, err)
		assert.Equal(t, []string{"featureGates unknown -> known"}, changeLines(d))
	})
	t.Run("an API that changes the plan", func(t *testing.T) {
		d, err := CheckRenderDrift(ctx, cli, driftInstalled(t, llm, false), llm, DriftInputs{
			Hub: driftHub("v1.31.2", "v1.12.0", gates, "gateway.networking.k8s.io/Gateway"), Package: samePackage(t)})
		require.NoError(t, err)
		require.NotNil(t, d)
		assert.Equal(t, []string{"apis.gateway false -> true"}, changeLines(d))
		assert.False(t, d.PlanUnaffected)
		require.NotNil(t, d.Plan)
		assert.Equal(t, []string{"scenario llm-without-gateway turns off", "dependency envoy-gateway is left out"}, d.Plan.Lines())
	})
	t.Run("an API that leaves the plan as it is", func(t *testing.T) {
		d, err := CheckRenderDrift(ctx, cli, driftInstalled(t, nil, false), nil, DriftInputs{
			Hub: driftHub("v1.31.2", "v1.12.0", gates, "gateway.networking.k8s.io/Gateway"), Package: samePackage(t)})
		require.NoError(t, err)
		require.NotNil(t, d)
		assert.Equal(t, []string{"apis.gateway false -> true"}, changeLines(d))
		assert.True(t, d.PlanUnaffected)
		assert.Nil(t, d.Plan)
	})
	t.Run("an API change without the package", func(t *testing.T) {
		app := driftInstalled(t, llm, false)
		app.Labels[oam.LabelAddonRegistry] = LocalAddonRegistryName
		d, err := CheckRenderDrift(ctx, cli, app, llm, DriftInputs{
			Hub: driftHub("v1.31.2", "v1.12.0", gates, "gateway.networking.k8s.io/Gateway"), Package: samePackage(t)})
		require.NoError(t, err)
		require.NotNil(t, d)
		assert.False(t, d.PlanUnaffected)
		assert.Equal(t, "addon crossplane was installed from a local directory, so its package cannot be read to plan it; `vela addon upgrade crossplane --dry-run` from that directory shows the plan", d.PlanUnknown)
	})
	t.Run("a package that cannot be read", func(t *testing.T) {
		d, err := CheckRenderDrift(ctx, cli, driftInstalled(t, llm, false), llm, DriftInputs{
			Hub: driftHub("v1.31.2", "v1.12.0", gates, "gateway.networking.k8s.io/Gateway"),
			Package: func(context.Context, string, string, string) (*InstallPackage, error) {
				return nil, errICBoom
			}})
		require.NoError(t, err)
		assert.Equal(t, "read addon crossplane 1.0.0 from registry r: boom", d.PlanUnknown)
	})
	t.Run("a requirement the hub no longer meets", func(t *testing.T) {
		d, err := CheckRenderDrift(ctx, cli, driftInstalled(t, nil, false), nil, DriftInputs{Hub: driftHub("v1.30.4", "v1.12.0", gates)})
		require.NoError(t, err)
		require.NotNil(t, d)
		assert.Equal(t, "addon system requirement not met: addon crossplane needs Kubernetes >=1.31.0; the cluster is v1.30.4 (system.conditional[0])", d.Unmet)
	})
	t.Run("a hub that cannot be read", func(t *testing.T) {
		_, err := CheckRenderDrift(ctx, cli, driftInstalled(t, llm, false), llm, DriftInputs{Hub: func() (crate.Cluster, crate.Facts, error) {
			return crate.Cluster{}, crate.Facts{}, errICBoom
		}})
		assert.ErrorIs(t, err, errICBoom)
	})
}

func TestRenderDriftAppliesAt(t *testing.T) {
	ctx := context.Background()
	gates := map[string]bool{"EnableGlobalPolicies": false, "EnableCrateComponent": true}
	owned := func(t *testing.T) *v1beta1.Application {
		app := driftInstalled(t, nil, false)
		app.Labels[oam.LabelAppName] = "platform"
		app.Labels[oam.LabelAppNamespace] = "default"
		return app
	}
	owner := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "platform", Namespace: "default"}}
	platform := &ApplicationRef{Namespace: "default", Name: "platform"}
	componentAppliesAt := []RenderTrigger{
		{Kind: TriggerComponentChange, Application: platform},
		{Kind: TriggerApplicationRestart, Application: platform},
	}

	d, err := CheckRenderDrift(ctx, icClient(interceptor.Funcs{}, owner), owned(t), nil, DriftInputs{Hub: driftHub("v1.32.0", "v1.12.0", gates)})
	require.NoError(t, err)
	assert.Equal(t, componentAppliesAt, d.AppliesAt)

	auto := owner.DeepCopy()
	auto.Annotations = map[string]string{oam.AnnotationAutoUpdate: "true"}
	d, err = CheckRenderDrift(ctx, icClient(interceptor.Funcs{}, auto), owned(t), nil, DriftInputs{Hub: driftHub("v1.32.0", "v1.12.0", gates)})
	require.NoError(t, err)
	assert.Equal(t, append(componentAppliesAt, RenderTrigger{Kind: TriggerDefinitionChange, Application: platform}), d.AppliesAt)

	d, err = CheckRenderDrift(ctx, icClient(interceptor.Funcs{}), owned(t), nil, DriftInputs{Hub: driftHub("v1.32.0", "v1.12.0", gates)})
	require.NoError(t, err)
	assert.Equal(t, componentAppliesAt, d.AppliesAt, "an owner that is gone")

	_, err = CheckRenderDrift(ctx, icClient(interceptor.Funcs{Get: func(context.Context, client.WithWatch, client.ObjectKey, client.Object, ...client.GetOption) error {
		return errICBoom
	}}), owned(t), nil, DriftInputs{Hub: driftHub("v1.32.0", "v1.12.0", gates)})
	assert.ErrorIs(t, err, errICBoom)
}

func TestDiffPlans(t *testing.T) {
	recorded := &Plan{
		Scenarios:    map[string]bool{"a": true, "b": false},
		Definitions:  map[string]bool{"kept": true, "dropped": true, "off": false},
		Dependencies: []PlannedDependency{{Name: "fluxcd", Version: ">=2.3.0"}},
		Crates:       map[string]CratePlan{"crossplane": {Lines: map[string]bool{"v1": true, "v2": false}}},
	}
	planned := &Plan{
		Scenarios:    map[string]bool{"a": false, "b": true, "c": true},
		Definitions:  map[string]bool{"kept": true, "dropped": false, "off": true, "new": true},
		Dependencies: []PlannedDependency{{Name: "envoy-gateway"}},
		Crates:       map[string]CratePlan{"crossplane": {Lines: map[string]bool{"v1": false, "v2": true}}, "kserve": {Lines: map[string]bool{"v1": true}}},
	}
	diff := DiffPlans(recorded, planned)
	assert.Equal(t, []string{
		"scenario b turns on", "scenario c turns on", "scenario a turns off",
		"definition new is added", "definition off is added", "definition dropped is left out",
		"dependency envoy-gateway is added", "dependency fluxcd >=2.3.0 is left out",
		"crate line crossplane/v2 is added", "crate line kserve/v1 is added", "crate line crossplane/v1 is left out",
	}, diff.Lines())
	assert.False(t, diff.Empty())
	assert.True(t, DiffPlans(recorded, recorded).Empty())
	assert.True(t, DiffPlans(nil, nil).Empty())
}

func TestGetAddonStatusReportsRenderDrift(t *testing.T) {
	ctx := context.Background()
	llm := map[string]any{"llm": true}
	app := driftInstalled(t, llm, false)
	app.Status.Phase = "running"
	b, err := json.Marshal(llm)
	require.NoError(t, err)
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: addonutil.Addon2SecName("crossplane"), Namespace: velatypes.DefaultKubeVelaNS},
		Data: map[string][]byte{AddonParameterDataKey: b}}
	cli := icClient(interceptor.Funcs{}, app, secret)
	in := DriftInputs{Hub: driftHub("v1.31.2", "v1.12.0", map[string]bool{"EnableGlobalPolicies": false, "EnableCrateComponent": true}, "gateway.networking.k8s.io/Gateway"),
		Package: samePackage(t)}

	status, err := GetAddonStatus(ctx, cli, "crossplane", WithRenderDrift(in))
	require.NoError(t, err)
	require.NotNil(t, status.RenderDrift)
	assert.Equal(t, []string{"scenario llm-without-gateway turns off", "dependency envoy-gateway is left out"}, status.RenderDrift.Plan.Lines(),
		"planned with the parameters the addon is installed with")

	status, err = GetAddonStatus(ctx, cli, "crossplane")
	require.NoError(t, err)
	assert.Nil(t, status.RenderDrift, "only when asked")

	in.Hub = func() (crate.Cluster, crate.Facts, error) { return crate.Cluster{}, crate.Facts{}, errICBoom }
	status, err = GetAddonStatus(ctx, cli, "crossplane", WithRenderDrift(in))
	require.NoError(t, err, "the status stands without the drift")
	assert.Nil(t, status.RenderDrift)
	assert.Equal(t, "boom", status.RenderDriftError)

	status, err = GetAddonStatus(ctx, cli, "absent", WithRenderDrift(in))
	require.NoError(t, err)
	assert.Equal(t, disabled, status.AddonPhase)
	assert.Empty(t, status.RenderDriftError)
}

// dryRunCrossplane dry-runs crossplane with llm on, against a hub on
// Kubernetes kubernetes that serves the gateway API or not, over installed.
func dryRunCrossplane(t *testing.T, installed *v1beta1.Application, kubernetes string, gateway bool) string {
	t.Helper()
	ctx := context.Background()
	llm := map[string]any{"llm": true}
	var served []schema.GroupVersionKind
	if gateway {
		served = append(served, schema.GroupVersionKind{Group: "gateway.networking.k8s.io", Version: "v1", Kind: "Gateway"})
	}
	b := fake.NewClientBuilder().WithScheme(httpoption.Scheme).WithRESTMapper(mapperServing(served...))
	if installed != nil {
		b = b.WithObjects(installed)
	}
	cli := b.Build()
	h := icInstaller(cli, llm, DryRunAddon)
	h.hubReader = driftHub(kubernetes, "v1.12.0", renderedHub().FeatureGates)
	pkg, err := PlanFor(ctx, cli.RESTMapper(), planPackage(t), llm, nil)
	require.NoError(t, err)
	pkg.Hub = &HubContext{KubernetesVersion: kubernetes, VelaVersion: "v1.12.0", FeatureGates: renderedHub().FeatureGates}
	h.addon = pkg
	require.NoError(t, h.dispatchAddonResource(ctx, pkg))
	return h.dryRunBuff.String()
}

func TestICDryRunShowsWhatTheRenderChanges(t *testing.T) {
	installed := func() *v1beta1.Application { return driftInstalled(t, map[string]any{"llm": true}, false) }

	out := dryRunCrossplane(t, installed(), "v1.32.0", true)
	assert.True(t, strings.HasPrefix(out, "# Compared with the installed addon crossplane 1.0.0:\n"+
		"#   kubernetes v1.31.2 -> v1.32.0\n"+
		"#   apis.gateway false -> true\n"+
		"#   scenario llm-without-gateway turns off\n"+
		"#   dependency envoy-gateway is left out\n"+
		"apiVersion: "), out)

	out = dryRunCrossplane(t, installed(), "v1.32.0", false)
	assert.True(t, strings.HasPrefix(out, "# Compared with the installed addon crossplane 1.0.0:\n"+
		"#   kubernetes v1.31.2 -> v1.32.0\n"+
		"#   the plan is unaffected\n"+
		"apiVersion: "), out)

	out = dryRunCrossplane(t, installed(), "v1.31.2", false)
	assert.True(t, strings.HasPrefix(out, "# Compared with the installed addon crossplane 1.0.0: the facts and the plan are unchanged\n"+
		"apiVersion: "), out)

	out = dryRunCrossplane(t, nil, "v1.31.2", false)
	assert.True(t, strings.HasPrefix(out, "apiVersion: "), "a fresh install has nothing to compare with: %s", out)
}
