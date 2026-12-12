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

	"github.com/kubevela/pkg/util/singleton"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	oamcommon "github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	velaprocess "github.com/oam-dev/kubevela/pkg/cue/process"
	"github.com/oam-dev/kubevela/pkg/legacy"
	"github.com/oam-dev/kubevela/pkg/oam/renderscope"
	"github.com/oam-dev/kubevela/pkg/oam/util"
	"github.com/oam-dev/kubevela/pkg/utils/common"
)

func tenantCompDef(name, ns, output string) *v1beta1.ComponentDefinition {
	return &v1beta1.ComponentDefinition{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
		Spec:       v1beta1.ComponentDefinitionSpec{Schematic: &oamcommon.Schematic{CUE: &oamcommon.CUE{Template: output + "\nparameter: {}\n"}}},
	}
}

func tenantTraitDef(name, ns, tmpl string) *v1beta1.TraitDefinition {
	return &v1beta1.TraitDefinition{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
		Spec:       v1beta1.TraitDefinitionSpec{Schematic: &oamcommon.Schematic{CUE: &oamcommon.CUE{Template: tmpl + "\nparameter: {}\n"}}},
	}
}

// renderIn renders an Application in team-a with one component of type
// compType and the traits named, against defs.
func renderIn(t *testing.T, compType string, traits []string, defs ...client.Object) error {
	t.Helper()
	return renderPlacedIn(t, "", compType, traits, defs...)
}

// renderPlacedIn is renderIn with the render placed into placement, as a
// topology placing the component into another namespace does: context.namespace
// is placement while the Application stays in team-a. An empty placement
// renders into the Application's namespace.
func renderPlacedIn(t *testing.T, placement, compType string, traits []string, defs ...client.Object) error {
	t.Helper()
	mapper := meta.NewDefaultRESTMapper(nil)
	for _, k := range []string{"ConfigMap", "ResourceQuota", "Secret"} {
		mapper.Add(schema.GroupVersionKind{Version: "v1", Kind: k}, meta.RESTScopeNamespace)
	}
	mapper.Add(schema.GroupVersionKind{Group: "rbac.authorization.k8s.io", Version: "v1", Kind: "ClusterRoleBinding"}, meta.RESTScopeRoot)
	mapper.Add(schema.GroupVersionKind{Version: "v1", Kind: "Namespace"}, meta.RESTScopeRoot)
	objs := append([]client.Object{
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "vela-system"}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "shared", Annotations: map[string]string{renderscope.AnnotationWritableFrom: "team-a"}}},
	}, defs...)
	cli := fake.NewClientBuilder().WithScheme(common.Scheme).WithRESTMapper(mapper).WithObjects(objs...).Build()
	singleton.KubeClient.Set(cli)
	t.Cleanup(func() { singleton.KubeClient.Reload() })
	prev := renderscope.DefaultGrants
	renderscope.DefaultGrants = renderscope.NewGrants(func() client.Reader { return cli }, 0)
	t.Cleanup(func() { renderscope.DefaultGrants = prev })

	comp := oamcommon.ApplicationComponent{Name: "web", Type: compType}
	for _, tr := range traits {
		comp.Traits = append(comp.Traits, oamcommon.ApplicationTrait{Type: tr})
	}
	app := &v1beta1.Application{
		ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: "team-a"},
		Spec:       v1beta1.ApplicationSpec{Components: []oamcommon.ApplicationComponent{comp}},
	}
	ctx := util.SetNamespaceInCtx(context.Background(), "team-a")
	af, err := NewApplicationParser(cli).GenerateAppFile(ctx, app)
	require.NoError(t, err)
	if placement == "" {
		_, err = af.GenerateComponentManifests()
		return err
	}
	for _, c := range af.ParsedComponents {
		if _, err := af.GenerateComponentManifest(c, func(d *velaprocess.ContextData) { d.Namespace = placement }); err != nil {
			return err
		}
	}
	return nil
}

func cmIn(ns string) string {
	meta := `name: "cm"`
	if ns != "" {
		meta += `, namespace: "` + ns + `"`
	}
	return `output: {apiVersion: "v1", kind: "ConfigMap", metadata: {` + meta + `}}`
}

func TestTenantDefinitionsCannotChooseWhereObjectsGo(t *testing.T) {
	require.NoError(t, renderIn(t, "c", nil, tenantCompDef("c", "team-a", cmIn(""))), "no namespace")
	require.NoError(t, renderIn(t, "c", nil, tenantCompDef("c", "team-a", cmIn("team-a"))), "the Application's namespace")
	require.NoError(t, renderPlacedIn(t, "placed", "c", nil, tenantCompDef("c", "team-a", `output: {apiVersion: "v1", kind: "ConfigMap", metadata: {name: "cm", namespace: context.namespace}}`)), "the render's namespace")
	require.ErrorContains(t, renderIn(t, "c", nil, tenantCompDef("c", "team-a", cmIn("placed"))), "writable-from",
		"the same namespace when the render is not placed there")
	require.NoError(t, renderIn(t, "c", nil, tenantCompDef("c", "team-a", cmIn("shared"))), "a namespace whose write grant lists team-a")
	require.ErrorContains(t, renderIn(t, "c", nil, tenantCompDef("c", "team-a", cmIn("vela-system"))), "writable-from")
	require.ErrorContains(t, renderIn(t, "c", nil, tenantCompDef("c", "team-a",
		`output: {apiVersion: "v1", kind: "ResourceQuota", metadata: {name: "q", namespace: "shared"}}`)), "never granted")
	require.ErrorContains(t, renderIn(t, "c", nil, tenantCompDef("c", "team-a",
		`output: {apiVersion: "rbac.authorization.k8s.io/v1", kind: "ClusterRoleBinding", metadata: name: "x"}`)), "cluster-scoped")
	require.ErrorContains(t, renderIn(t, "c", nil, tenantCompDef("c", "team-a",
		`output: {apiVersion: "v1", kind: "ConfigMap", metadata: {name: "cm", labels: "app.oam.dev/cluster": "edge"}}`)), "app.oam.dev/cluster")

	// platform definitions keep today's behaviour
	require.NoError(t, renderIn(t, "c", nil, tenantCompDef("c", "vela-system", cmIn("vela-system"))))
	require.NoError(t, renderIn(t, "c", nil, tenantCompDef("c", "vela-system",
		`output: {apiVersion: "rbac.authorization.k8s.io/v1", kind: "ClusterRoleBinding", metadata: name: "x"}`)))

	// traits: their own outputs, and patches of the component's objects
	platformComp := tenantCompDef("c", "vela-system", cmIn(""))
	require.ErrorContains(t, renderIn(t, "c", []string{"t"}, platformComp,
		tenantTraitDef("t", "team-a", `outputs: q: {apiVersion: "v1", kind: "ConfigMap", metadata: {name: "q", namespace: "vela-system"}}`)), "TraitDefinition t")
	require.ErrorContains(t, renderIn(t, "c", []string{"t"}, platformComp,
		tenantTraitDef("t", "team-a", `patch: metadata: namespace: "vela-system"`)), "TraitDefinition t", "a tenant trait moving a platform component's object")
	require.NoError(t, renderIn(t, "c", []string{"t"}, platformComp,
		tenantTraitDef("t", "vela-system", `patch: metadata: namespace: "vela-system"`)), "a platform trait")
	require.NoError(t, renderIn(t, "c", []string{"t"}, platformComp,
		tenantTraitDef("t", "team-a", `outputs: q: {apiVersion: "v1", kind: "ConfigMap", metadata: name: "q"}`)))

	prev := renderscope.LegacyCrossNamespaceWrites
	renderscope.LegacyCrossNamespaceWrites = legacy.Audit
	t.Cleanup(func() { renderscope.LegacyCrossNamespaceWrites = prev })
	require.NoError(t, renderIn(t, "c", nil, tenantCompDef("c", "team-a", cmIn("vela-system"))), "--legacy-cross-namespace-writes=audit")
}

// A trait's patch reaches the component's workload and its patchOutputs the
// outputs, so each object counts only the traits that can reach it: a tenant
// trait that only patches the workload leaves a platform trait's own output
// platform tier, and a tenant trait that only patches outputs leaves the
// workload platform tier.
func TestTraitPatchersReachOnlyWhatTheyPatch(t *testing.T) {
	platformComp := tenantCompDef("c", "vela-system", cmIn("vela-system"))
	platformTrait := tenantTraitDef("p", "vela-system", `outputs: q: {apiVersion: "v1", kind: "ConfigMap", metadata: {name: "q", namespace: "vela-system"}}`)

	require.NoError(t, renderIn(t, "c", []string{"p", "t"}, tenantCompDef("c", "vela-system", cmIn("")), platformTrait,
		tenantTraitDef("t", "team-a", `patch: metadata: labels: a: "b"`)), "a patch-only tenant trait beside a platform trait's output")
	require.ErrorContains(t, renderIn(t, "c", []string{"p", "t"}, tenantCompDef("c", "vela-system", cmIn("")), platformTrait,
		tenantTraitDef("t", "team-a", `patch: metadata: namespace: "vela-system"`)), "TraitDefinition t", "the patch still makes the workload tenant tier")

	require.NoError(t, renderIn(t, "c", []string{"t"}, platformComp,
		tenantTraitDef("t", "team-a", `patchOutputs: q: metadata: labels: a: "b"`)), "a patchOutputs-only tenant trait beside a platform workload")
	require.ErrorContains(t, renderIn(t, "c", []string{"t"},
		tenantCompDef("c", "vela-system", cmIn("")+"\n"+`outputs: q: {apiVersion: "v1", kind: "ConfigMap", metadata: {name: "q", namespace: "vela-system"}}`),
		tenantTraitDef("t", "team-a", `patchOutputs: q: metadata: labels: a: "b"`)), "TraitDefinition t", "patchOutputs makes the component's outputs tenant tier")
	require.ErrorContains(t, renderIn(t, "c", []string{"p", "t"}, tenantCompDef("c", "vela-system", cmIn("")), platformTrait,
		tenantTraitDef("t", "team-a", `patchOutputs: q: metadata: labels: a: "b"`)), "TraitDefinition t",
		"patchOutputs reaches an earlier trait's outputs by name")

	withOutput := tenantCompDef("c", "vela-system", cmIn("")+"\n"+`outputs: q: {apiVersion: "v1", kind: "ConfigMap", metadata: {name: "q", namespace: "vela-system"}}`)
	require.NoError(t, renderIn(t, "c", []string{"t"}, withOutput,
		tenantTraitDef("t", "team-a", `patch: metadata: labels: tenant: "yes"`)), "a patch that reaches only the workload")
	require.ErrorContains(t, renderIn(t, "c", []string{"t"}, withOutput,
		tenantTraitDef("t", "team-a", `if true {patch: metadata: labels: tenant: "yes"}`)), "TraitDefinition t",
		"a trait whose patch fields cannot be decided counts for the component's outputs too")
}
