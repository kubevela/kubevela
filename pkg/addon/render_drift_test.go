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
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	velatypes "github.com/oam-dev/kubevela/apis/types"
	commonconfig "github.com/oam-dev/kubevela/pkg/controller/common"
	"github.com/oam-dev/kubevela/pkg/crate"
	"github.com/oam-dev/kubevela/pkg/oam"
	addonutil "github.com/oam-dev/kubevela/pkg/utils/addon"
	httpoption "github.com/oam-dev/kubevela/pkg/utils/common"
)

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
		FeatureGates: map[string]bool{"EnableGlobalPolicies": false, "EnableCrateComponent": true}}, facts)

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

// driftInstalled is crossplane installed with args, rendered on renderedHub,
// from registry "r".
func driftInstalled(t *testing.T, args map[string]any) *v1beta1.Application {
	t.Helper()
	pkg := planPackage(t)
	plan, err := PlanAddon(context.Background(), pkg, args)
	require.NoError(t, err)
	pkg.Plan, pkg.Hub = plan, renderedHub()
	app, _, err := RenderApp(context.Background(), pkg, nil, args)
	require.NoError(t, err)
	require.NoError(t, RecordPlan(app, plan))
	app.Labels[oam.LabelAddonRegistry] = "r"
	return app
}

// driftHub is the hub now: its versions and gates.
func driftHub(kubernetes, vela string, gates map[string]bool) HubReader {
	return func() (crate.Cluster, crate.Facts, error) {
		return crate.Cluster{KubernetesVersion: crate.Version{GitVersion: kubernetes}, VelaVersion: vela}, crate.Facts{
			KubernetesVersion: kubernetes, VelaVersion: vela, FeatureGates: gates,
			Gate: func(name string) (bool, bool) {
				on, known := gates[name]
				return on, known
			},
		}, nil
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
		d, err := CheckRenderDrift(ctx, cli, driftInstalled(t, llm), DriftInputs{Hub: driftHub("v1.31.2", "v1.12.0", gates)})
		require.NoError(t, err)
		assert.Nil(t, d)
	})
	t.Run("an addon rendered before facts were recorded", func(t *testing.T) {
		app := driftInstalled(t, llm)
		delete(app.Annotations, oam.AnnotationAddonRenderedWith)
		d, err := CheckRenderDrift(ctx, cli, app, DriftInputs{Hub: driftHub("v1.32.0", "v1.12.0", gates)})
		require.NoError(t, err)
		assert.Nil(t, d)
	})
	t.Run("versions and gates leave the plan as it is", func(t *testing.T) {
		d, err := CheckRenderDrift(ctx, cli, driftInstalled(t, llm), DriftInputs{
			Hub: driftHub("v1.32.0", "v1.12.1", map[string]bool{"EnableGlobalPolicies": true, "EnableCrateComponent": true, "EnableNew": true})})
		require.NoError(t, err)
		require.NotNil(t, d)
		assert.Equal(t, []string{"kubernetes v1.31.2 -> v1.32.0", "vela v1.12.0 -> v1.12.1",
			"featureGates.EnableGlobalPolicies false -> true", "featureGates.EnableNew unknown -> true"}, changeLines(d))
		assert.Empty(t, d.Unmet)
		assert.Equal(t, cliAppliesAt, d.AppliesAt)
	})
	t.Run("gates read where none were", func(t *testing.T) {
		app := driftInstalled(t, llm)
		facts, err := ReadRenderedFacts(app)
		require.NoError(t, err)
		facts.FeatureGates = nil
		b, err := json.Marshal(facts)
		require.NoError(t, err)
		app.Annotations[oam.AnnotationAddonRenderedWith] = string(b)
		d, err := CheckRenderDrift(ctx, cli, app, DriftInputs{Hub: driftHub("v1.31.2", "v1.12.0", gates)})
		require.NoError(t, err)
		assert.Equal(t, []string{"featureGates unknown -> known"}, changeLines(d))
	})
	t.Run("a requirement the hub no longer meets", func(t *testing.T) {
		d, err := CheckRenderDrift(ctx, cli, driftInstalled(t, nil), DriftInputs{Hub: driftHub("v1.30.4", "v1.12.0", gates)})
		require.NoError(t, err)
		require.NotNil(t, d)
		assert.Equal(t, "addon system requirement not met: addon crossplane needs Kubernetes >=1.31.0; the cluster is v1.30.4 (requirements[0])", d.Unmet)
	})
	t.Run("a hub that cannot be read", func(t *testing.T) {
		_, err := CheckRenderDrift(ctx, cli, driftInstalled(t, llm), DriftInputs{Hub: func() (crate.Cluster, crate.Facts, error) {
			return crate.Cluster{}, crate.Facts{}, errICBoom
		}})
		assert.ErrorIs(t, err, errICBoom)
	})
}

func TestRenderDriftAppliesAt(t *testing.T) {
	ctx := context.Background()
	gates := map[string]bool{"EnableGlobalPolicies": false, "EnableCrateComponent": true}
	owned := func(t *testing.T) *v1beta1.Application {
		app := driftInstalled(t, nil)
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

	d, err := CheckRenderDrift(ctx, icClient(interceptor.Funcs{}, owner), owned(t), DriftInputs{Hub: driftHub("v1.32.0", "v1.12.0", gates)})
	require.NoError(t, err)
	assert.Equal(t, componentAppliesAt, d.AppliesAt)

	auto := owner.DeepCopy()
	auto.Annotations = map[string]string{oam.AnnotationAutoUpdate: "true"}
	d, err = CheckRenderDrift(ctx, icClient(interceptor.Funcs{}, auto), owned(t), DriftInputs{Hub: driftHub("v1.32.0", "v1.12.0", gates)})
	require.NoError(t, err)
	assert.Equal(t, append(componentAppliesAt, RenderTrigger{Kind: TriggerDefinitionChange, Application: platform}), d.AppliesAt)

	origDefault := commonconfig.ApplicationDefaultAutoUpdate
	t.Cleanup(func() { commonconfig.ApplicationDefaultAutoUpdate = origDefault })
	commonconfig.ApplicationDefaultAutoUpdate = true
	d, err = CheckRenderDrift(ctx, icClient(interceptor.Funcs{}, owner), owned(t), DriftInputs{Hub: driftHub("v1.32.0", "v1.12.0", gates)})
	require.NoError(t, err)
	assert.Equal(t, append(componentAppliesAt, RenderTrigger{Kind: TriggerDefinitionChange, Application: platform}), d.AppliesAt,
		"an owner without the annotation, auto-updating by default")
	optedOut := owner.DeepCopy()
	optedOut.Annotations = map[string]string{oam.AnnotationAutoUpdate: "false"}
	d, err = CheckRenderDrift(ctx, icClient(interceptor.Funcs{}, optedOut), owned(t), DriftInputs{Hub: driftHub("v1.32.0", "v1.12.0", gates)})
	require.NoError(t, err)
	assert.Equal(t, componentAppliesAt, d.AppliesAt, "an owner that opts out of the default")
	commonconfig.ApplicationDefaultAutoUpdate = origDefault

	d, err = CheckRenderDrift(ctx, icClient(interceptor.Funcs{}), owned(t), DriftInputs{Hub: driftHub("v1.32.0", "v1.12.0", gates)})
	require.NoError(t, err)
	assert.Equal(t, componentAppliesAt, d.AppliesAt, "an owner that is gone")

	_, err = CheckRenderDrift(ctx, icClient(interceptor.Funcs{Get: func(context.Context, client.WithWatch, client.ObjectKey, client.Object, ...client.GetOption) error {
		return errICBoom
	}}), owned(t), DriftInputs{Hub: driftHub("v1.32.0", "v1.12.0", gates)})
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
	app := driftInstalled(t, llm)
	app.Status.Phase = "running"
	b, err := json.Marshal(llm)
	require.NoError(t, err)
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: addonutil.Addon2SecName("crossplane"), Namespace: velatypes.DefaultKubeVelaNS},
		Data: map[string][]byte{AddonParameterDataKey: b}}
	cli := icClient(interceptor.Funcs{}, app, secret)
	in := DriftInputs{Hub: driftHub("v1.32.0", "v1.12.0", map[string]bool{"EnableGlobalPolicies": false, "EnableCrateComponent": true})}

	status, err := GetAddonStatus(ctx, cli, "crossplane", WithRenderDrift(in))
	require.NoError(t, err)
	require.NotNil(t, status.RenderDrift)
	assert.Equal(t, []string{"kubernetes v1.31.2 -> v1.32.0"}, changeLines(status.RenderDrift))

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

// dryRunCrossplane dry-runs crossplane with args, against a hub on
// Kubernetes kubernetes, over installed.
func dryRunCrossplane(t *testing.T, installed *v1beta1.Application, kubernetes string, args map[string]any) string {
	t.Helper()
	ctx := context.Background()
	b := fake.NewClientBuilder().WithScheme(httpoption.Scheme).WithRESTMapper(mapperServing())
	if installed != nil {
		b = b.WithObjects(installed)
	}
	cli := b.Build()
	h := icInstaller(cli, args, DryRunAddon)
	h.hubReader = driftHub(kubernetes, "v1.12.0", renderedHub().FeatureGates)
	pkg, err := PlanFor(ctx, planPackage(t), args)
	require.NoError(t, err)
	pkg.Hub = &HubContext{KubernetesVersion: kubernetes, VelaVersion: "v1.12.0", FeatureGates: renderedHub().FeatureGates}
	h.addon = pkg
	require.NoError(t, h.dispatchAddonResource(ctx, pkg))
	return h.dryRunBuff.String()
}

func TestICDryRunShowsWhatTheRenderChanges(t *testing.T) {
	installed := func() *v1beta1.Application { return driftInstalled(t, map[string]any{"llm": true}) }

	llm := map[string]any{"llm": true}
	out := dryRunCrossplane(t, installed(), "v1.32.0", map[string]any{"llm": true, "gateway": "existing"})
	assert.True(t, strings.HasPrefix(out, "# Compared with the installed addon crossplane 1.0.0:\n"+
		"#   kubernetes v1.31.2 -> v1.32.0\n"+
		"#   scenario llm-without-gateway turns off\n"+
		"#   dependency envoy-gateway is left out\n"+
		"apiVersion: "), out)

	out = dryRunCrossplane(t, installed(), "v1.32.0", llm)
	assert.True(t, strings.HasPrefix(out, "# Compared with the installed addon crossplane 1.0.0:\n"+
		"#   kubernetes v1.31.2 -> v1.32.0\n"+
		"#   the plan is unaffected\n"+
		"apiVersion: "), out)

	out = dryRunCrossplane(t, installed(), "v1.31.2", llm)
	assert.True(t, strings.HasPrefix(out, "# Compared with the installed addon crossplane 1.0.0: the facts and the plan are unchanged\n"+
		"apiVersion: "), out)

	out = dryRunCrossplane(t, nil, "v1.31.2", llm)
	assert.True(t, strings.HasPrefix(out, "apiVersion: "), "a fresh install has nothing to compare with: %s", out)
}
