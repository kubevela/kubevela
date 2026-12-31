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

package providers

import (
	"context"
	"errors"
	"testing"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/cuecontext"
	workflowv1alpha1 "github.com/kubevela/pkg/apis/oam/v1alpha1"
	"github.com/kubevela/pkg/cue/cuex"
	cuexruntime "github.com/kubevela/pkg/cue/cuex/runtime"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/kubevela/workflow/pkg/cue/process"
	wfprovidertypes "github.com/kubevela/workflow/pkg/providers/types"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/legacy"
	"github.com/oam-dev/kubevela/pkg/oam/renderscope"
)

func scopeTestClient(objs ...client.Object) client.Client {
	scheme := runtime.NewScheme()
	_ = corev1.AddToScheme(scheme)
	mapper := meta.NewDefaultRESTMapper(nil)
	for _, gvk := range []schema.GroupVersionKind{
		{Version: "v1", Kind: "ConfigMap"}, {Version: "v1", Kind: "ResourceQuota"}, {Version: "v1", Kind: "Secret"},
	} {
		mapper.Add(gvk, meta.RESTScopeNamespace)
	}
	mapper.Add(schema.GroupVersionKind{Group: "rbac.authorization.k8s.io", Version: "v1", Kind: "ClusterRoleBinding"}, meta.RESTScopeRoot)
	mapper.Add(schema.GroupVersionKind{Version: "v1", Kind: "Namespace"}, meta.RESTScopeRoot)
	return fake.NewClientBuilder().WithScheme(scheme).WithRESTMapper(mapper).WithObjects(objs...).Build()
}

// stepCtx is the context a provider call of the step named stepName sees in
// an Application in team-a whose workflow is steps.
func stepCtx(cli client.Client, stepName string, steps []workflowv1alpha1.WorkflowStep, defs map[string]*v1beta1.WorkflowStepDefinition) context.Context {
	pCtx := process.NewContext(process.ContextData{})
	pCtx.PushData("stepName", stepName)
	ctx := wfprovidertypes.WithRuntimeParams(context.Background(), wfprovidertypes.RuntimeParams{ProcessContext: pCtx})
	ctx = wfprovidertypes.WithKubeClient(ctx, cli)
	ctx = renderscope.WithAppNamespace(ctx, "team-a")
	return WithStepDefinitions(ctx, NewStepDefinitions(steps, defs))
}

func stepDef(name, ns string) *v1beta1.WorkflowStepDefinition {
	return &v1beta1.WorkflowStepDefinition{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns}}
}

// recordingKube is a kube provider set whose functions record that they ran.
func recordingKube(ran *[]string) map[string]cuexruntime.ProviderFn {
	fns := map[string]cuexruntime.ProviderFn{}
	for _, do := range []string{"read", "list", "apply", "apply-in-parallel", "patch", "delete", "wait"} {
		do := do
		fns[do] = cuexruntime.NativeProviderFn(func(_ context.Context, v cue.Value) (cue.Value, error) {
			*ran = append(*ran, do)
			return v, nil
		})
	}
	return fns
}

func call(t *testing.T, fns map[string]cuexruntime.ProviderFn, ctx context.Context, do, params string) error {
	t.Helper()
	v := cuecontext.New().CompileString(params)
	require.NoError(t, v.Err())
	_, err := fns[do].Call(ctx, v)
	return err
}

func TestStepScopeConfinesTenantSteps(t *testing.T) {
	cli := scopeTestClient(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "vela-system"}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "shared", Annotations: map[string]string{
			renderscope.AnnotationWritableFrom: "team-a", renderscope.AnnotationReadableFrom: "team-a"}}},
	)
	prev := renderscope.DefaultGrants
	renderscope.DefaultGrants = renderscope.NewGrants(func() client.Reader { return cli }, 0)
	t.Cleanup(func() { renderscope.DefaultGrants = prev })

	steps := []workflowv1alpha1.WorkflowStep{
		{WorkflowStepBase: workflowv1alpha1.WorkflowStepBase{Name: "tenant", Type: "mine"}},
		{WorkflowStepBase: workflowv1alpha1.WorkflowStepBase{Name: "platform", Type: "apply-object"}},
		{WorkflowStepBase: workflowv1alpha1.WorkflowStepBase{Name: "group", Type: "step-group"},
			SubSteps: []workflowv1alpha1.WorkflowStepBase{{Name: "inner", Type: "mine"}}},
	}
	defs := map[string]*v1beta1.WorkflowStepDefinition{"mine": stepDef("mine", "team-a"), "apply-object": stepDef("apply-object", "vela-system")}
	var ran []string
	fns := confineKube(recordingKube(&ran), false)
	legacyFns := confineKube(recordingKube(&ran), true)
	cm := func(ns string) string {
		return `$params: {value: {apiVersion: "v1", kind: "ConfigMap", metadata: {name: "x", namespace: "` + ns + `"}}}`
	}

	tenant := stepCtx(cli, "tenant", steps, defs)
	inner := stepCtx(cli, "inner", steps, defs)
	platform := stepCtx(cli, "platform", steps, defs)

	// writes
	require.NoError(t, call(t, fns, tenant, "apply", cm("team-a")))
	require.NoError(t, call(t, fns, tenant, "apply", cm("shared")), "write grant")
	require.ErrorContains(t, call(t, fns, tenant, "apply", cm("vela-system")), "writable-from")
	require.ErrorContains(t, call(t, fns, inner, "apply", cm("vela-system")), "writable-from", "a tenant sub-step is confined")
	require.ErrorContains(t, call(t, fns, tenant, "apply",
		`$params: {value: {apiVersion: "v1", kind: "ResourceQuota", metadata: {name: "q", namespace: "shared"}}}`), "never granted")
	require.ErrorContains(t, call(t, fns, tenant, "apply",
		`$params: {value: {apiVersion: "rbac.authorization.k8s.io/v1", kind: "ClusterRoleBinding", metadata: name: "x"}}`), "cluster-scoped")
	require.ErrorContains(t, call(t, fns, tenant, "apply", cm("team-a")+"\n$params: cluster: \"edge\""), "hub cluster")
	require.ErrorContains(t, call(t, fns, tenant, "apply-in-parallel",
		`$params: {value: [{apiVersion: "v1", kind: "ConfigMap", metadata: {name: "a", namespace: "team-a"}}, {apiVersion: "v1", kind: "ConfigMap", metadata: {name: "b", namespace: "vela-system"}}]}`), "vela-system")
	require.ErrorContains(t, call(t, fns, tenant, "patch",
		`$params: {value: {apiVersion: "v1", kind: "ConfigMap", metadata: name: "x"}, patch: _, cluster: ""}`), "default", "an unnamed namespace patches default")
	require.ErrorContains(t, call(t, fns, tenant, "delete",
		`$params: {value: {apiVersion: "v1", kind: "ConfigMap"}, filter: {namespace: "vela-system"}}`), "vela-system")
	require.ErrorContains(t, call(t, legacyFns, tenant, "apply", `value: {apiVersion: "v1", kind: "ConfigMap", metadata: {name: "x", namespace: "vela-system"}}`), "writable-from", "op.#Apply too")
	require.NoError(t, call(t, fns, platform, "apply", cm("vela-system")), "a vela-system step is unchanged")
	require.NoError(t, call(t, fns, platform, "apply",
		`$params: {value: {apiVersion: "rbac.authorization.k8s.io/v1", kind: "ClusterRoleBinding", metadata: name: "x"}}`))

	// reads: one rule for every tier
	for name, ctx := range map[string]context.Context{"tenant": tenant, "platform": platform} {
		require.NoError(t, call(t, fns, ctx, "read", cm("team-a")), name)
		require.NoError(t, call(t, fns, ctx, "read", cm("shared")), name)
		require.ErrorContains(t, call(t, fns, ctx, "read", cm("vela-system")), "readable-from", name)
		require.ErrorContains(t, call(t, fns, ctx, "list", `$params: {resource: {apiVersion: "v1", kind: "ConfigMap"}}`), "every namespace", name)
		require.NoError(t, call(t, fns, ctx, "list", `$params: {resource: {apiVersion: "v1", kind: "ConfigMap"}, filter: namespace: "team-a"}`), name)
		require.ErrorContains(t, call(t, legacyFns, ctx, "read", `value: {apiVersion: "v1", kind: "Secret", metadata: {name: "x", namespace: "vela-system"}}`), "a Namespace grant never covers Secrets", name)
	}
	ran = nil
	require.NoError(t, call(t, fns, tenant, "wait", `$params: {}`), "other functions are untouched")
	require.Equal(t, []string{"wait"}, ran)

	// a call with no render scope (a VelaQL view in the CLI) is not an
	// Application step: allowed outside vela-core
	ran = nil
	require.NoError(t, call(t, fns, context.Background(), "apply", cm("vela-system")))
	require.Equal(t, []string{"apply"}, ran)

	// and refused in vela-core, reads included
	renderscope.SetScopeRequired(true)
	t.Cleanup(func() { renderscope.SetScopeRequired(false) })
	ran = nil
	require.ErrorContains(t, call(t, fns, context.Background(), "apply", cm("vela-system")), "outside an Application render is not allowed in vela-core")
	require.ErrorContains(t, call(t, fns, context.Background(), "read", cm("team-a")), "kube read")
	require.Empty(t, ran)
	require.NoError(t, call(t, fns, tenant, "read", cm("team-a")), "a scoped step is unaffected")
}

func TestStepDefinitionsFallback(t *testing.T) {
	platform := map[string]*v1beta1.WorkflowStepDefinition{
		"apply-object": stepDef("apply-object", "vela-system"),
		"team-step":    stepDef("team-step", "team-a"),
	}
	tier := func(sd *StepDefinitions, name string) renderscope.Tier {
		return renderscope.TierOf(sd.For(name).Namespace)
	}

	platformOnly := NewStepDefinitions([]workflowv1alpha1.WorkflowStep{
		{WorkflowStepBase: workflowv1alpha1.WorkflowStepBase{Name: "a", Type: "apply-object"}},
		{WorkflowStepBase: workflowv1alpha1.WorkflowStepBase{Name: "s", Type: "suspend"}},
	}, platform)
	require.Equal(t, renderscope.TierPlatform, tier(platformOnly, "a"))
	require.Equal(t, renderscope.TierTenant, tier(platformOnly, "loop-0-a"), "a name the workflow does not have, even when every step is platform tier")
	require.Equal(t, renderscope.TierTenant, tier(platformOnly, ""), "no step name")

	mixed := NewStepDefinitions([]workflowv1alpha1.WorkflowStep{
		{WorkflowStepBase: workflowv1alpha1.WorkflowStepBase{Name: "a", Type: "apply-object"}},
		{WorkflowStepBase: workflowv1alpha1.WorkflowStepBase{Name: "b", Type: "missing"}},
	}, platform)
	require.Equal(t, renderscope.TierTenant, tier(mixed, "b"), "a type missing from the snapshot")
	var none *StepDefinitions
	require.Equal(t, renderscope.TierTenant, tier(none, "a"))
}

func TestStepDefinitionsForEachPasses(t *testing.T) {
	defs := map[string]*v1beta1.WorkflowStepDefinition{
		"apply-object": stepDef("apply-object", "vela-system"),
		"team-step":    stepDef("team-step", "team-a"),
	}
	each := &workflowv1alpha1.ForEach{}
	sd := NewStepDefinitions([]workflowv1alpha1.WorkflowStep{
		{WorkflowStepBase: workflowv1alpha1.WorkflowStepBase{Name: "single", Type: "apply-object"}, ForEach: each},
		{WorkflowStepBase: workflowv1alpha1.WorkflowStepBase{Name: "group", Type: "step-group"}, ForEach: each,
			SubSteps: []workflowv1alpha1.WorkflowStepBase{{Name: "apply", Type: "apply-object"}, {Name: "own", Type: "team-step"}}},
		{WorkflowStepBase: workflowv1alpha1.WorkflowStepBase{Name: "tenant", Type: "team-step"}, ForEach: each},
	}, defs)
	tier := func(name string) renderscope.Tier { return renderscope.TierOf(sd.For(name).Namespace) }

	require.Equal(t, renderscope.TierPlatform, tier("single-0"), "a pass of a single platform step")
	require.Equal(t, renderscope.TierPlatform, tier("single-us-east-1"), "a pass labelled by a key holding '-'")
	require.Equal(t, renderscope.TierPlatform, tier("group-0-apply"), "a platform sub-step of a group pass")
	require.Equal(t, renderscope.TierTenant, tier("group-0-own"), "a tenant sub-step of a group pass")
	require.Equal(t, renderscope.TierTenant, tier("group-0-other"), "a name no body step matches")
	require.Equal(t, renderscope.TierTenant, tier("tenant-0"), "a pass of a tenant step")
	require.Equal(t, renderscope.TierTenant, tier("single-"), "no label")
	require.Equal(t, "apply-object", sd.For("group-2-apply").Name)

	// A label may hold '-', so a name can read as two sub-steps; it resolves
	// only when both are of one tier.
	ambiguous := NewStepDefinitions([]workflowv1alpha1.WorkflowStep{
		{WorkflowStepBase: workflowv1alpha1.WorkflowStepBase{Name: "g", Type: "step-group"}, ForEach: each,
			SubSteps: []workflowv1alpha1.WorkflowStepBase{{Name: "x", Type: "apply-object"}, {Name: "y-x", Type: "team-step"}}},
	}, defs)
	require.Equal(t, renderscope.TierTenant, renderscope.TierOf(ambiguous.For("g-k-y-x").Namespace))
}

func TestQueryConfinesReads(t *testing.T) {
	cli := scopeTestClient(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "vela-system"}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "shared", Annotations: map[string]string{
			renderscope.AnnotationReadableFrom: "team-a"}}},
	)
	prev := renderscope.DefaultGrants
	renderscope.DefaultGrants = renderscope.NewGrants(func() client.Reader { return cli }, 0)
	t.Cleanup(func() { renderscope.DefaultGrants = prev })

	var ran []string
	recording := map[string]cuexruntime.ProviderFn{}
	for _, do := range []string{"listResourcesInApp", "listAppliedResources", "collectResources", "collectServiceEndpoints",
		"searchEvents", "collectLogsInPod", "somethingNew"} {
		do := do
		recording[do] = cuexruntime.NativeProviderFn(func(_ context.Context, v cue.Value) (cue.Value, error) {
			ran = append(ran, do)
			return v, nil
		})
	}
	fns := confineQuery(recording, false)

	steps := []workflowv1alpha1.WorkflowStep{
		{WorkflowStepBase: workflowv1alpha1.WorkflowStepBase{Name: "tenant", Type: "mine"}},
		{WorkflowStepBase: workflowv1alpha1.WorkflowStepBase{Name: "platform", Type: "collect-service-endpoints"}},
	}
	defs := map[string]*v1beta1.WorkflowStepDefinition{
		"mine":                      stepDef("mine", "team-a"),
		"collect-service-endpoints": stepDef("collect-service-endpoints", "vela-system"),
	}
	app := func(ns string) string {
		return `$params: app: {name: "shop", namespace: "` + ns + `", filter: components: [_]}`
	}
	for name, ctx := range map[string]context.Context{
		"tenant":   stepCtx(cli, "tenant", steps, defs),
		"platform": stepCtx(cli, "platform", steps, defs),
	} {
		for _, do := range []string{"listResourcesInApp", "listAppliedResources", "collectResources", "collectServiceEndpoints"} {
			require.NoError(t, call(t, fns, ctx, do, app("team-a")), name+" "+do)
			require.NoError(t, call(t, fns, ctx, do, app("shared")), name+" "+do+": read grant")
			require.ErrorContains(t, call(t, fns, ctx, do, app("vela-system")), "readable-from", name+" "+do)
		}

		events := func(ns, cluster string) string {
			return `$params: {value: {apiVersion: "v1", kind: "Pod", metadata: {name: "p", namespace: "` + ns + `"}}, cluster: "` + cluster + `"}`
		}
		require.NoError(t, call(t, fns, ctx, "searchEvents", events("team-a", "")), name)
		require.NoError(t, call(t, fns, ctx, "searchEvents", events("shared", "local")), name)
		require.ErrorContains(t, call(t, fns, ctx, "searchEvents", events("vela-system", "")), "readable-from", name)
		require.ErrorContains(t, call(t, fns, ctx, "searchEvents", events("team-a", "edge")), "hub cluster", name)
		require.ErrorContains(t, call(t, fns, ctx, "searchEvents", events("", "")), "every namespace", name)

		logs := func(ns, cluster string) string {
			return `$params: {namespace: "` + ns + `", pod: "p", cluster: "` + cluster + `", options: container: "c"}`
		}
		require.NoError(t, call(t, fns, ctx, "collectLogsInPod", logs("team-a", "")), name)
		require.ErrorContains(t, call(t, fns, ctx, "collectLogsInPod", logs("shared", "")), "never granted", name+": logs are never read across namespaces")
		require.ErrorContains(t, call(t, fns, ctx, "collectLogsInPod", logs("team-a", "edge")), "hub cluster", name)

		require.ErrorContains(t, call(t, fns, ctx, "somethingNew", `$params: {}`), "not available to workflow steps", name)
	}

	// Outside vela-core (the CLI's VelaQL views and vela status) a call with
	// no scope runs as before; in vela-core it is refused.
	ran = nil
	require.NoError(t, call(t, fns, context.Background(), "listResourcesInApp", app("vela-system")))
	require.NoError(t, call(t, fns, context.Background(), "collectLogsInPod", logs0()))
	require.Equal(t, []string{"listResourcesInApp", "collectLogsInPod"}, ran)
	renderscope.SetScopeRequired(true)
	t.Cleanup(func() { renderscope.SetScopeRequired(false) })
	require.ErrorContains(t, call(t, fns, context.Background(), "listResourcesInApp", app("team-a")), "outside an Application render")
}

func logs0() string {
	return `$params: {namespace: "vela-system", pod: "p", options: container: "c"}`
}

// The workflow compiler's query and ql packages are the confined ones.
func TestWorkflowCompilerConfinesQuery(t *testing.T) {
	cli := scopeTestClient(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "vela-system"}})
	prev := renderscope.DefaultGrants
	renderscope.DefaultGrants = renderscope.NewGrants(func() client.Reader { return cli }, 0)
	t.Cleanup(func() { renderscope.DefaultGrants = prev })

	steps := []workflowv1alpha1.WorkflowStep{{WorkflowStepBase: workflowv1alpha1.WorkflowStepBase{Name: "s", Type: "mine"}}}
	ctx := stepCtx(cli, "s", steps, map[string]*v1beta1.WorkflowStepDefinition{"mine": stepDef("mine", "team-a")})
	compiler := cuex.NewCompilerWithInternalPackages(WorkflowPackages()...)
	for pkg, src := range map[string]string{
		"query": `import "vela/query"
tree: query.#ListResourcesInApp & {$params: app: {name: "core", namespace: "vela-system"}}`,
		"ql": `import "vela/ql"
tree: ql.#ListResourcesInApp & {app: {name: "core", namespace: "vela-system"}}`,
	} {
		_, err := compiler.CompileString(ctx, src)
		require.ErrorContains(t, err, "readable-from", pkg)
	}
}

// A Secret in another namespace is read only with its own grant, by a step of
// any tier, and never through a Namespace grant or a list.
func TestStepReadsGrantedSecret(t *testing.T) {
	cli := scopeTestClient(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "vault", Annotations: map[string]string{renderscope.AnnotationReadableFrom: "team-a"}}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "granted", Namespace: "vault",
			Annotations: map[string]string{renderscope.AnnotationReadableFrom: "team-a"}}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "plain", Namespace: "vault"}},
	)
	prev := renderscope.DefaultGrants
	renderscope.DefaultGrants = renderscope.NewGrants(func() client.Reader { return cli }, 0)
	t.Cleanup(func() { renderscope.DefaultGrants = prev })

	steps := []workflowv1alpha1.WorkflowStep{{WorkflowStepBase: workflowv1alpha1.WorkflowStepBase{Name: "tenant", Type: "mine"}}}
	tenant := stepCtx(cli, "tenant", steps, map[string]*v1beta1.WorkflowStepDefinition{"mine": stepDef("mine", "team-a")})
	var ran []string
	fns := confineKube(recordingKube(&ran), false)
	legacyFns := confineKube(recordingKube(&ran), true)
	secret := func(name string) string {
		return `$params: {value: {apiVersion: "v1", kind: "Secret", metadata: {name: "` + name + `", namespace: "vault"}}}`
	}

	require.NoError(t, call(t, fns, tenant, "read", secret("granted")), "a tenant step reads a Secret that grants its namespace")
	require.NoError(t, call(t, legacyFns, tenant, "read", `value: {apiVersion: "v1", kind: "Secret", metadata: {name: "granted", namespace: "vault"}}`), "op.#Read too")
	require.Equal(t, []string{"read", "read"}, ran)
	ran = nil
	require.ErrorContains(t, call(t, fns, tenant, "read", secret("plain")), "a Namespace grant never covers Secrets")
	require.ErrorContains(t, call(t, fns, tenant, "list", `$params: {resource: {apiVersion: "v1", kind: "Secret"}, filter: namespace: "vault"}`), "never granted")
	require.Empty(t, ran, "nothing is read when refused")
}

// --legacy-cross-namespace-reads lifts the query and ql read checks too.
func TestQueryLegacyReads(t *testing.T) {
	cli := scopeTestClient(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "vela-system"}})
	prev := renderscope.DefaultGrants
	renderscope.DefaultGrants = renderscope.NewGrants(func() client.Reader { return cli }, 0)
	t.Cleanup(func() { renderscope.DefaultGrants = prev })
	var ran []string
	fns := confineQuery(map[string]cuexruntime.ProviderFn{
		"listResourcesInApp": cuexruntime.NativeProviderFn(func(_ context.Context, v cue.Value) (cue.Value, error) {
			ran = append(ran, "listResourcesInApp")
			return v, nil
		}),
		"collectLogsInPod": cuexruntime.NativeProviderFn(func(_ context.Context, v cue.Value) (cue.Value, error) {
			ran = append(ran, "collectLogsInPod")
			return v, nil
		}),
	}, false)
	steps := []workflowv1alpha1.WorkflowStep{{WorkflowStepBase: workflowv1alpha1.WorkflowStepBase{Name: "s", Type: "mine"}}}
	ctx := stepCtx(cli, "s", steps, map[string]*v1beta1.WorkflowStepDefinition{"mine": stepDef("mine", "team-a")})
	tree := `$params: app: {name: "core", namespace: "vela-system"}`
	logs := `$params: {namespace: "vela-system", pod: "p", options: container: "c"}`
	require.ErrorContains(t, call(t, fns, ctx, "listResourcesInApp", tree), "--legacy-cross-namespace-reads=audit or on")

	prevMode := renderscope.LegacyCrossNamespaceReads
	renderscope.LegacyCrossNamespaceReads = legacy.Audit
	t.Cleanup(func() { renderscope.LegacyCrossNamespaceReads = prevMode })
	require.NoError(t, call(t, fns, ctx, "listResourcesInApp", tree))
	require.NoError(t, call(t, fns, ctx, "collectLogsInPod", logs))
	require.Equal(t, []string{"listResourcesInApp", "collectLogsInPod"}, ran)
}

// The query and ql packages include the legacy kube providers, writes among them. A hand-written
// call to one is checked as what it is: an unscoped apply is a write, so the read flag never
// lifts it.
func TestQueryKubeWritesAreWrites(t *testing.T) {
	var ran []string
	fns := confineQuery(map[string]cuexruntime.ProviderFn{
		"apply": cuexruntime.NativeProviderFn(func(_ context.Context, v cue.Value) (cue.Value, error) {
			ran = append(ran, "apply")
			return v, nil
		}),
	}, true)
	renderscope.SetScopeRequired(true)
	t.Cleanup(func() { renderscope.SetScopeRequired(false) })
	prev := renderscope.LegacyCrossNamespaceReads
	renderscope.LegacyCrossNamespaceReads = legacy.Audit
	t.Cleanup(func() { renderscope.LegacyCrossNamespaceReads = prev })

	err := call(t, fns, context.Background(), "apply", `$params: {cluster: "", value: {apiVersion: "v1", kind: "ConfigMap", metadata: {name: "c", namespace: "vela-system"}}}`)
	require.ErrorContains(t, err, "--legacy-cross-namespace-writes")
	require.Empty(t, ran)
}

// Each query package's reads are checked where its providers decode them: the legacy ql
// providers at the top level of the call, the query providers under $params.
func TestQueryChecksTheShapeItsProviderReads(t *testing.T) {
	cli := scopeTestClient(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "vela-system"}})
	prev := renderscope.DefaultGrants
	renderscope.DefaultGrants = renderscope.NewGrants(func() client.Reader { return cli }, 0)
	t.Cleanup(func() { renderscope.DefaultGrants = prev })
	recording := func() map[string]cuexruntime.ProviderFn {
		return map[string]cuexruntime.ProviderFn{
			"listAppliedResources": cuexruntime.NativeProviderFn(func(_ context.Context, v cue.Value) (cue.Value, error) { return v, nil }),
			"collectLogsInPod":     cuexruntime.NativeProviderFn(func(_ context.Context, v cue.Value) (cue.Value, error) { return v, nil }),
		}
	}
	legacyFns, fns := confineQuery(recording(), true), confineQuery(recording(), false)
	steps := []workflowv1alpha1.WorkflowStep{{WorkflowStepBase: workflowv1alpha1.WorkflowStepBase{Name: "s", Type: "mine"}}}
	ctx := stepCtx(cli, "s", steps, map[string]*v1beta1.WorkflowStepDefinition{"mine": stepDef("mine", "team-a")})

	own := `app: {name: "shop", namespace: "team-a"}`
	other := `app: {name: "core", namespace: "vela-system"}`
	require.NoError(t, call(t, legacyFns, ctx, "listAppliedResources", own), "ql: the Application's own namespace")
	require.NoError(t, call(t, fns, ctx, "listAppliedResources", "$params: "+own), "query: the Application's own namespace")
	require.ErrorContains(t, call(t, legacyFns, ctx, "listAppliedResources", other+"\n$params: "+own), "readable-from",
		"ql: the top level is what its provider reads")
	require.ErrorContains(t, call(t, fns, ctx, "listAppliedResources", own+"\n$params: "+other), "readable-from",
		"query: $params is what its provider reads")
	require.ErrorContains(t, call(t, legacyFns, ctx, "collectLogsInPod",
		`namespace: "vela-system", pod: "p", options: container: "c"`+"\n"+`$params: {namespace: "team-a", pod: "p"}`), "never granted")
}

// A step write goes to the cluster its object's app.oam.dev/cluster label names, as dispatch
// sends it, and is checked for that cluster.
func TestStepWriteCheckedForItsClusterLabel(t *testing.T) {
	live := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "labelled", Namespace: "team-a",
		Labels: map[string]string{"app.oam.dev/cluster": "edge"}}}
	cli := scopeTestClient(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "vela-system"}}, live)
	prev := renderscope.DefaultGrants
	renderscope.DefaultGrants = renderscope.NewGrants(func() client.Reader { return cli }, 0)
	t.Cleanup(func() { renderscope.DefaultGrants = prev })
	steps := []workflowv1alpha1.WorkflowStep{{WorkflowStepBase: workflowv1alpha1.WorkflowStepBase{Name: "tenant", Type: "mine"}}}
	tenant := stepCtx(cli, "tenant", steps, map[string]*v1beta1.WorkflowStepDefinition{"mine": stepDef("mine", "team-a")})
	var ran []string
	fns := confineKube(recordingKube(&ran), false)
	labelled := func(cluster string) string {
		return `{apiVersion: "v1", kind: "ConfigMap", metadata: {name: "x", namespace: "team-a", labels: "app.oam.dev/cluster": "` + cluster + `"}}`
	}

	require.NoError(t, call(t, fns, tenant, "apply", `$params: value: `+labelled("local")), "labelled for the hub")
	require.NoError(t, call(t, fns, tenant, "apply", `$params: value: `+labelled("")))
	require.NoError(t, call(t, fns, tenant, "patch",
		`$params: {value: {apiVersion: "v1", kind: "ConfigMap", metadata: {name: "x", namespace: "team-a"}}, patch: data: a: "b", cluster: ""}`))
	require.ErrorContains(t, call(t, fns, tenant, "apply", `$params: value: `+labelled("edge")), "hub cluster")
	require.ErrorContains(t, call(t, fns, tenant, "apply-in-parallel", `$params: value: [`+labelled("edge")+`]`), "hub cluster")
	require.ErrorContains(t, call(t, fns, tenant, "delete", `$params: value: `+labelled("edge")), "hub cluster")
	require.ErrorContains(t, call(t, fns, tenant, "patch",
		`$params: {value: {apiVersion: "v1", kind: "ConfigMap", metadata: {name: "x", namespace: "team-a"}}, patch: metadata: labels: "app.oam.dev/cluster": "edge", cluster: ""}`),
		"hub cluster", "a patch that sets the label")
	require.ErrorContains(t, call(t, fns, tenant, "patch",
		`$params: {value: {apiVersion: "v1", kind: "ConfigMap", metadata: {name: "labelled", namespace: "team-a"}}, patch: data: a: "b", cluster: ""}`),
		"hub cluster", "an object that already carries the label")
}

// unreadableConfigMaps fails every ConfigMap read, as an unreachable cluster does.
type unreadableConfigMaps struct{ client.Client }

func (c unreadableConfigMaps) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if u, ok := obj.(*unstructured.Unstructured); ok && u.GetKind() == "ConfigMap" {
		return errors.New("the cluster cannot be reached")
	}
	return c.Client.Get(ctx, key, obj, opts...)
}

// A patch whose target cannot be read, to learn the cluster it is dispatched to, is refused;
// a patch of an object that does not exist yet is decided for the cluster it names.
func TestAPatchWhoseTargetCannotBeReadIsRefused(t *testing.T) {
	base := scopeTestClient(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "vela-system"}})
	prev := renderscope.DefaultGrants
	renderscope.DefaultGrants = renderscope.NewGrants(func() client.Reader { return base }, 0)
	t.Cleanup(func() { renderscope.DefaultGrants = prev })
	steps := []workflowv1alpha1.WorkflowStep{{WorkflowStepBase: workflowv1alpha1.WorkflowStepBase{Name: "tenant", Type: "mine"}}}
	defs := map[string]*v1beta1.WorkflowStepDefinition{"mine": stepDef("mine", "team-a")}
	var ran []string
	fns := confineKube(recordingKube(&ran), false)
	patch := `$params: {value: {apiVersion: "v1", kind: "ConfigMap", metadata: {name: "x", namespace: "team-a"}}, patch: data: a: "b", cluster: ""}`

	require.NoError(t, call(t, fns, stepCtx(base, "tenant", steps, defs), "patch", patch), "an object not there yet")
	require.ErrorContains(t, call(t, fns, stepCtx(unreadableConfigMaps{base}, "tenant", steps, defs), "patch", patch),
		"the cluster cannot be reached")
}

// Reading another Application's resources through a read grant reads each of its objects in
// that namespace as the grant decides it: a type the grant excepts, or a Secret, is refused.
// The rendering Application's own tree, and objects elsewhere, are read as before.
func TestTreeReadAppliesTheGrantToEachObject(t *testing.T) {
	cli := scopeTestClient(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "shared", Annotations: map[string]string{
		renderscope.AnnotationReadableFrom: "team-a", renderscope.AnnotationReadableExcept: "ConfigMap.v1"}}})
	prev := renderscope.DefaultGrants
	renderscope.DefaultGrants = renderscope.NewGrants(func() client.Reader { return cli }, 0)
	t.Cleanup(func() { renderscope.DefaultGrants = prev })
	returning := func(list string) map[string]cuexruntime.ProviderFn {
		fn := cuexruntime.NativeProviderFn(func(_ context.Context, v cue.Value) (cue.Value, error) {
			return v.FillPath(cue.ParsePath("$returns.list"), v.Context().CompileString(list)), nil
		})
		legacyFn := cuexruntime.NativeProviderFn(func(_ context.Context, v cue.Value) (cue.Value, error) {
			return v.FillPath(cue.ParsePath("list"), v.Context().CompileString(list)), nil
		})
		return map[string]cuexruntime.ProviderFn{"listResourcesInApp": fn, "listAppliedResources": fn, "legacy": legacyFn}
	}
	obj := func(kind, ns string) string {
		return `{cluster: "", object: {apiVersion: "v1", kind: "` + kind + `", metadata: {name: "x", namespace: "` + ns + `"}}}`
	}
	applied := func(kind, ns, cluster string) string {
		return `{name: "x", namespace: "` + ns + `", kind: "` + kind + `", apiVersion: "v1", cluster: "` + cluster + `"}`
	}
	steps := []workflowv1alpha1.WorkflowStep{{WorkflowStepBase: workflowv1alpha1.WorkflowStepBase{Name: "s", Type: "mine"}}}
	ctx := stepCtx(cli, "s", steps, map[string]*v1beta1.WorkflowStepDefinition{"mine": stepDef("mine", "team-a")})
	tree := func(ns string) string { return `$params: app: {name: "shop", namespace: "` + ns + `"}` }

	ok := confineQuery(returning("["+obj("Deployment", "shared")+", "+obj("ConfigMap", "elsewhere")+"]"), false)
	require.NoError(t, call(t, ok, ctx, "listResourcesInApp", tree("shared")), "types the grant covers, and objects in other namespaces")
	own := confineQuery(returning("["+obj("Secret", "team-a")+", "+applied("ConfigMap", "team-a", "")+"]"), false)
	require.NoError(t, call(t, own, ctx, "listResourcesInApp", tree("team-a")), "the Application's own tree")
	spoke := confineQuery(returning("["+applied("ConfigMap", "shared", "edge")+"]"), false)
	require.NoError(t, call(t, spoke, ctx, "listAppliedResources", tree("shared")), "objects on another cluster")

	excepted := confineQuery(returning("["+obj("ConfigMap", "shared")+"]"), false)
	require.ErrorContains(t, call(t, excepted, ctx, "listResourcesInApp", tree("shared")), "ConfigMap")
	secret := confineQuery(returning("["+applied("Secret", "shared", "local")+"]"), false)
	require.ErrorContains(t, call(t, secret, ctx, "listAppliedResources", tree("shared")), "Secret")
	legacyFns := confineQuery(map[string]cuexruntime.ProviderFn{"listResourcesInApp": returning("[" + obj("ConfigMap", "shared") + "]")["legacy"]}, true)
	require.ErrorContains(t, call(t, legacyFns, ctx, "listResourcesInApp", `app: {name: "shop", namespace: "shared"}`), "ConfigMap")
}

// A filtered delete removes whatever its list matches, so a step's filtered delete is also
// checked as a list read of that namespace, whatever tier the step is: an Application outside
// vela-system deletes only where it may read. An Application in vela-system deletes as before.
func TestFilteredDeleteIsCheckedAsARead(t *testing.T) {
	cli := scopeTestClient(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "vela-system"}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "shared", Annotations: map[string]string{renderscope.AnnotationReadableFrom: "team-a"}}})
	prev := renderscope.DefaultGrants
	renderscope.DefaultGrants = renderscope.NewGrants(func() client.Reader { return cli }, 0)
	t.Cleanup(func() { renderscope.DefaultGrants = prev })
	steps := []workflowv1alpha1.WorkflowStep{{WorkflowStepBase: workflowv1alpha1.WorkflowStepBase{Name: "clean", Type: "clean-jobs"}}}
	defs := map[string]*v1beta1.WorkflowStepDefinition{"clean-jobs": stepDef("clean-jobs", "vela-system")}
	var ran []string
	fns := confineKube(recordingKube(&ran), false)
	del := func(ns string) string {
		return `$params: {value: {apiVersion: "v1", kind: "ConfigMap", metadata: {name: "x", namespace: "` + ns + `"}}, filter: {namespace: "` + ns + `", matchingLabels: a: "b"}}`
	}
	tenantApp := stepCtx(cli, "clean", steps, defs)
	require.NoError(t, call(t, fns, tenantApp, "delete", del("team-a")), "its own namespace")
	require.NoError(t, call(t, fns, tenantApp, "delete", del("shared")), "a namespace it may read")
	require.ErrorContains(t, call(t, fns, tenantApp, "delete", del("vela-system")), "readable-from")
	require.NoError(t, call(t, fns, tenantApp, "delete", `$params: value: {apiVersion: "v1", kind: "ConfigMap", metadata: {name: "x", namespace: "vela-system"}}`),
		"a delete by name is a platform step's write, as before")

	systemApp := renderscope.WithAppNamespace(tenantApp, "vela-system")
	require.NoError(t, call(t, fns, systemApp, "delete", del("team-b")), "an Application in vela-system")
}

// A provider reads its parameters with encoding/json, which matches keys case-insensitively, so
// a key spelled differently from a parameter's name could be what the provider acts on. Such a
// key is refused at every level the checks read, whatever its value, and the call never runs.
func TestStepCallRefusesCaseVariantParameterKeys(t *testing.T) {
	cli := scopeTestClient(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "vela-system"}})
	prev := renderscope.DefaultGrants
	renderscope.DefaultGrants = renderscope.NewGrants(func() client.Reader { return cli }, 0)
	t.Cleanup(func() { renderscope.DefaultGrants = prev })
	var ran []string
	kube, legacyKube := confineKube(recordingKube(&ran), false), confineKube(recordingKube(&ran), true)
	recordingQuery := func() map[string]cuexruntime.ProviderFn {
		fns := map[string]cuexruntime.ProviderFn{}
		for _, do := range []string{"listAppliedResources", "searchEvents", "collectLogsInPod"} {
			do := do
			fns[do] = cuexruntime.NativeProviderFn(func(_ context.Context, v cue.Value) (cue.Value, error) {
				ran = append(ran, do)
				return v, nil
			})
		}
		return fns
	}
	query, ql := confineQuery(recordingQuery(), false), confineQuery(recordingQuery(), true)
	steps := []workflowv1alpha1.WorkflowStep{{WorkflowStepBase: workflowv1alpha1.WorkflowStepBase{Name: "s", Type: "mine"}}}
	ctx := stepCtx(cli, "s", steps, map[string]*v1beta1.WorkflowStepDefinition{"mine": stepDef("mine", "team-a")})
	cm := func(ns string) string {
		return `{apiVersion: "v1", kind: "ConfigMap", metadata: {name: "x", namespace: "` + ns + `"}}`
	}

	for _, tc := range []struct {
		name string
		fns  map[string]cuexruntime.ProviderFn
		do   string
		call string
	}{
		{"APP", ql, "listAppliedResources", `app: {name: "shop", namespace: "team-a"}, APP: {name: "core", namespace: "vela-system"}`},
		{"App alone", ql, "listAppliedResources", `App: {name: "core", namespace: "vela-system"}`},
		{"$PARAMS", query, "listAppliedResources", `$params: app: {name: "shop", namespace: "team-a"}, $PARAMS: app: {name: "core", namespace: "vela-system"}`},
		{"nested NAMESPACE", query, "listAppliedResources", `$params: app: {name: "shop", namespace: "team-a", NAMESPACE: "vela-system"}`},
		{"nested Namespace", ql, "listAppliedResources", `app: {name: "shop", namespace: "team-a", Namespace: "vela-system"}`},
		{"log Namespace", query, "collectLogsInPod", `$params: {namespace: "team-a", Namespace: "vela-system", pod: "p"}`},
		{"events Cluster", query, "searchEvents", `$params: {value: ` + cm("team-a") + `, Cluster: "edge"}`},
		{"VALUE read", kube, "read", `$params: {value: ` + cm("team-a") + `, VALUE: ` + cm("vela-system") + `}`},
		{"VALUE apply", kube, "apply", `$params: {value: ` + cm("team-a") + `, VALUE: ` + cm("vela-system") + `}`},
		{"Value delete", kube, "delete", `$params: {value: ` + cm("team-a") + `, Value: ` + cm("vela-system") + `}`},
		{"$PARAMS apply", kube, "apply", `$params: value: ` + cm("team-a") + `, $PARAMS: value: ` + cm("vela-system")},
		{"Cluster apply", kube, "apply", `$params: {value: ` + cm("team-a") + `, Cluster: "edge"}`},
		{"filter Namespace", kube, "list", `$params: {resource: {apiVersion: "v1", kind: "ConfigMap"}, filter: {namespace: "team-a", Namespace: "vela-system"}}`},
		{"op Value", legacyKube, "apply", `value: ` + cm("team-a") + `, Value: ` + cm("vela-system")},
		{"op CLUSTER", legacyKube, "read", `value: ` + cm("team-a") + `, CLUSTER: "edge"`},
		{"folded rune", query, "collectLogsInPod", `$params: {namespace: "team-a", "nameſpace": "vela-system", pod: "p"}`},
	} {
		ran = nil
		err := call(t, tc.fns, ctx, tc.do, tc.call)
		require.ErrorContains(t, err, "only in case", tc.name)
		require.Empty(t, ran, tc.name)
	}

	ran = nil
	require.NoError(t, call(t, kube, ctx, "apply", `$params: value: `+cm("team-a")), "exact keys run as before")
	require.NoError(t, call(t, query, ctx, "listAppliedResources", `$params: app: {name: "shop", namespace: "team-a"}`))
	require.NoError(t, call(t, legacyKube, ctx, "read", `value: {apiVersion: "v1", kind: "ConfigMap", metadata: {name: "x", namespace: "team-a", Labels: {}}}`),
		"an object's own fields are the API server's to read, exactly as written")
	require.Equal(t, []string{"apply", "listAppliedResources", "read"}, ran)
}

func TestPlatformPackagesAreForPlatformSteps(t *testing.T) {
	steps := []workflowv1alpha1.WorkflowStep{
		{WorkflowStepBase: workflowv1alpha1.WorkflowStepBase{Name: "tenant", Type: "mine"}},
		{WorkflowStepBase: workflowv1alpha1.WorkflowStepBase{Name: "platform", Type: "fleet"}},
	}
	defs := map[string]*v1beta1.WorkflowStepDefinition{"mine": stepDef("mine", "team-a"), "fleet": stepDef("fleet", "vela-system")}
	c := cuex.NewCompilerWithInternalPackages(WorkflowPackages()...)
	info := func(step string) error {
		v, err := c.CompileString(stepCtx(scopeTestClient(), step, steps, defs), "import \"vela/platform\"\nr: platform.#Info & {$params: {}}")
		if err != nil {
			return err
		}
		return v.Validate(cue.Concrete(true))
	}
	require.NoError(t, info("platform"))
	require.ErrorContains(t, info("tenant"), "WorkflowStepDefinition mine (namespace team-a) may not call vela/platform")
	require.ErrorContains(t, info("unheard-of"), "may not call vela/platform", "a step of no known definition")
	_, err := c.CompileString(stepCtx(scopeTestClient(), "tenant", steps, defs), "import \"vela/cluster\"\nr: cluster.#List & {$params: {}}")
	require.ErrorContains(t, err, "WorkflowStepDefinition mine (namespace team-a) may not call vela/cluster")
}
