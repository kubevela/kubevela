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

package appfile

import (
	"context"
	"testing"
	"time"

	"github.com/kubevela/pkg/util/singleton"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	oamcommon "github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/cue/cuex/providers/validation"
	"github.com/oam-dev/kubevela/pkg/legacy"
	"github.com/oam-dev/kubevela/pkg/legacy/legacytest"
	"github.com/oam-dev/kubevela/pkg/oam/renderscope"
	"github.com/oam-dev/kubevela/pkg/oam/util"
	"github.com/oam-dev/kubevela/pkg/scopeconfine"
	"github.com/oam-dev/kubevela/pkg/utils/common"
)

// admitWith runs the admission render (ValidateCUESchematicAppfile) of app,
// with the controller's scope check installed, against defs. nsAnnotations
// annotate the Application's Namespace. known tells the scope check whether
// it knows a kind (false: discovery is unavailable).
func admitWith(t *testing.T, app *v1beta1.Application, nsAnnotations map[string]string, known bool, defs ...client.Object) error {
	t.Helper()
	return admitIn(t, context.Background(), app, nsAnnotations, known, defs...)
}

// admitIn is admitWith under ctx.
func admitIn(t *testing.T, ctx context.Context, app *v1beta1.Application, nsAnnotations map[string]string, known bool, defs ...client.Object) error {
	t.Helper()
	mapper := meta.NewDefaultRESTMapper(nil)
	mapper.Add(schema.GroupVersionKind{Version: "v1", Kind: "ConfigMap"}, meta.RESTScopeNamespace)
	mapper.Add(schema.GroupVersionKind{Group: "rbac.authorization.k8s.io", Version: "v1", Kind: "ClusterRoleBinding"}, meta.RESTScopeRoot)
	objs := append([]client.Object{
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: app.Namespace, Annotations: nsAnnotations}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "shared", Annotations: map[string]string{renderscope.AnnotationWritableFrom: app.Namespace}}},
		// the step an Application with policies and no workflow runs
		&v1beta1.WorkflowStepDefinition{ObjectMeta: metav1.ObjectMeta{Name: "deploy", Namespace: "vela-system"},
			Spec: v1beta1.WorkflowStepDefinitionSpec{Schematic: &oamcommon.Schematic{CUE: &oamcommon.CUE{Template: "parameter: {...}\n"}}}},
	}, defs...)
	if app.Namespace != "vela-system" {
		objs = append(objs, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "vela-system"}})
	}
	cli := fake.NewClientBuilder().WithScheme(common.Scheme).WithRESTMapper(mapper).WithObjects(objs...).Build()
	singleton.KubeClient.Set(cli)
	t.Cleanup(func() { singleton.KubeClient.Reload() })
	prevGrants := renderscope.DefaultGrants
	renderscope.DefaultGrants = renderscope.NewGrants(func() client.Reader { return cli }, 0)
	t.Cleanup(func() { renderscope.DefaultGrants = prevGrants })

	scope := func(_ context.Context, _ string, gk schema.GroupKind) (bool, bool) {
		if !known {
			return false, false
		}
		switch gk {
		case schema.GroupKind{Kind: "ConfigMap"}:
			return true, true
		case schema.GroupKind{Group: "rbac.authorization.k8s.io", Kind: "ClusterRoleBinding"}:
			return false, true
		}
		return false, false
	}
	prev := scopeconfine.Default
	scopeconfine.Default = scopeconfine.NewChecker(scope, func() client.Reader { return cli }, time.Second)
	t.Cleanup(func() { scopeconfine.Default = prev })

	ctx = validation.WithValidationOnly(util.SetNamespaceInCtx(ctx, app.Namespace))
	p := NewApplicationParser(cli)
	af, err := p.GenerateAppFile(ctx, app)
	require.NoError(t, err)
	return p.ValidateCUESchematicAppfile(ctx, af)
}

func appIn(ns, compType string, traits ...string) *v1beta1.Application {
	comp := oamcommon.ApplicationComponent{Name: "web", Type: compType}
	for _, tr := range traits {
		comp.Traits = append(comp.Traits, oamcommon.ApplicationTrait{Type: tr})
	}
	return &v1beta1.Application{
		ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: ns},
		Spec:       v1beta1.ApplicationSpec{Components: []oamcommon.ApplicationComponent{comp}},
	}
}

func withLegacy(t *testing.T, target *legacy.Mode, m legacy.Mode) {
	t.Helper()
	prev := *target
	*target = m
	t.Cleanup(func() { *target = prev })
}

// TestAdmissionRefusesTenantOutputsElsewhere: what a tenant definition renders
// is checked when the Application is admitted, with the controller's message.
func TestAdmissionRefusesTenantOutputsElsewhere(t *testing.T) {
	require.ErrorContains(t, admitWith(t, appIn("team-a", "c"), nil, true, tenantCompDef("c", "team-a", cmIn("team-b"))),
		"may not write ConfigMap team-b/cm")
	require.ErrorContains(t, admitWith(t, appIn("team-a", "c"), nil, true, tenantCompDef("c", "team-a", cmIn("vela-system"))),
		"--legacy-cross-namespace-writes")
	require.ErrorContains(t, admitWith(t, appIn("team-a", "c"), nil, true, tenantCompDef("c", "team-a", crbOutput)),
		"cluster-scoped")
	require.ErrorContains(t, admitWith(t, appIn("team-a", "c", "t"), nil, true,
		tenantCompDef("c", "vela-system", cmIn("")), tenantTraitDef("t", "team-a", `outputs: x: {apiVersion: "v1", kind: "ConfigMap", metadata: {name: "x", namespace: "team-b"}}`)),
		"may not write ConfigMap team-b/x", "a tenant trait's output")

	require.NoError(t, admitWith(t, appIn("team-a", "c"), nil, true, tenantCompDef("c", "team-a", cmIn(""))))
	require.NoError(t, admitWith(t, appIn("team-a", "c"), nil, true, tenantCompDef("c", "team-a", cmIn("team-a"))))
	require.NoError(t, admitWith(t, appIn("team-a", "c"), nil, true, tenantCompDef("c", "team-a", cmIn("shared"))), "a write grant")
}

// TestAdmissionRefusesSystemOutputs: the dispatch rules for any Application
// outside the system namespace are applied when it is admitted.
func TestAdmissionRefusesSystemOutputs(t *testing.T) {
	withDefinitionGrants(t, false)
	require.ErrorContains(t, admitWith(t, appIn("team-a", "c"), nil, true, tenantCompDef("c", "vela-system", cmIn("vela-system"))),
		"reserved for the system")
	require.ErrorContains(t, admitWith(t, appIn("team-a", "c"), nil, true, tenantCompDef("c", "vela-system", crbOutput)),
		"--legacy-cluster-scoped-writes")
	require.NoError(t, admitWith(t, appIn("team-a", "c"),
		map[string]string{scopeconfine.AnnotationAllowedClusterScopedTypes: crbType}, true, tenantCompDef("c", "vela-system", crbOutput)),
		"the Namespace allows the kind")
	require.NoError(t, admitWith(t, appIn("vela-system", "c"), nil, true, tenantCompDef("c", "vela-system", crbOutput)),
		"an Application in the system namespace is not confined")
	require.NoError(t, admitWith(t, appIn("team-a", "c"), nil, false, tenantCompDef("c", "vela-system", crbOutput)),
		"a kind the scope check does not know is left to dispatch, as on the controller")
}

// TestAdmissionOutputChecksFollowTheLegacyFlags: audit and on keep the old
// behaviour at admission exactly as in the controller.
func TestAdmissionOutputChecksFollowTheLegacyFlags(t *testing.T) {
	withDefinitionGrants(t, false)
	for _, m := range []legacy.Mode{legacy.Audit, legacy.On} {
		withLegacy(t, &renderscope.LegacyCrossNamespaceWrites, m)
		withLegacy(t, &renderscope.LegacyClusterScopedWrites, m)
		require.NoError(t, admitWith(t, appIn("team-a", "c"), nil, true, tenantCompDef("c", "team-a", cmIn("team-b"))), m)
		require.NoError(t, admitWith(t, appIn("team-a", "c"), nil, true, tenantCompDef("c", "vela-system", cmIn("vela-system"))), m)
		require.NoError(t, admitWith(t, appIn("team-a", "c"), nil, true, tenantCompDef("c", "team-a", crbOutput)), m)
		require.NoError(t, admitWith(t, appIn("team-a", "c"), nil, true, tenantCompDef("c", "vela-system", crbOutput)), m)
	}
}

// TestAdmissionLeavesRuntimeShapedOutputsToTheController: what the render
// can only know at runtime is not refused at admission.
func TestAdmissionLeavesRuntimeShapedOutputsToTheController(t *testing.T) {
	def := tenantCompDef("c", "team-a", `output: {apiVersion: "v1", kind: "ConfigMap", metadata: {name: "cm", namespace: parameter.ns}}
parameter: ns: *"team-a" | string`)

	topology := appIn("team-a", "c")
	topology.Spec.Components[0].Properties = &runtime.RawExtension{Raw: []byte(`{"ns":"prod"}`)}
	topology.Spec.Policies = []v1beta1.AppPolicy{{Name: "t", Type: "topology", Properties: &runtime.RawExtension{Raw: []byte(`{"clusters":["local"],"namespace":"prod"}`)}}}
	require.NoError(t, admitWith(t, topology, nil, true, def), "the namespace a topology places the component into")
	topology.Spec.Components[0].Properties = &runtime.RawExtension{Raw: []byte(`{"ns":"team-b"}`)}
	require.ErrorContains(t, admitWith(t, topology, nil, true, def), "may not write ConfigMap team-b/cm", "any other one")

	override := appIn("team-a", "c")
	override.Spec.Components[0].Properties = &runtime.RawExtension{Raw: []byte(`{"ns":"team-b"}`)}
	override.Spec.Policies = []v1beta1.AppPolicy{{Name: "o", Type: "override", Properties: &runtime.RawExtension{Raw: []byte(`{"components":[{"name":"web","properties":{"ns":"team-a"}}]}`)}}}
	require.NoError(t, admitWith(t, override, nil, true, def), "an override policy changes what renders at runtime")
}

// An audited use in a component's render (a tenant output elsewhere, a system output) is
// reported on the Application the render's context names.
func TestAuditedRenderOutputsNameTheApplication(t *testing.T) {
	withDefinitionGrants(t, false)
	withLegacy(t, &renderscope.LegacyCrossNamespaceWrites, legacy.Audit)
	withLegacy(t, &renderscope.LegacyClusterScopedWrites, legacy.Audit)
	app := appIn("team-a", "c")
	ctx, rec := legacytest.WithApplication(context.Background(), app)
	require.NoError(t, admitIn(t, ctx, app, nil, true, tenantCompDef("c", "team-a", cmIn("team-b"))))
	msgs := rec.On(app)
	require.Len(t, msgs, 1)
	require.Contains(t, msgs[0], "may not write ConfigMap team-b/cm")
	require.Contains(t, msgs[0], "--legacy-cross-namespace-writes=audit")

	ctx, rec = legacytest.WithApplication(context.Background(), app)
	require.NoError(t, admitIn(t, ctx, app, nil, true, tenantCompDef("c", "vela-system", crbOutput)))
	msgs = rec.On(app)
	require.Len(t, msgs, 1)
	require.Contains(t, msgs[0], "--legacy-cluster-scoped-writes=audit")
}
