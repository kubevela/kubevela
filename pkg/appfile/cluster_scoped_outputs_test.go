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
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	oamcommon "github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/legacy"
	"github.com/oam-dev/kubevela/pkg/oam/renderscope"
	"github.com/oam-dev/kubevela/pkg/oam/util"
	"github.com/oam-dev/kubevela/pkg/scopeconfine"
	"github.com/oam-dev/kubevela/pkg/utils/common"
)

const (
	crbOutput = `output: {apiVersion: "rbac.authorization.k8s.io/v1", kind: "ClusterRoleBinding", metadata: name: "x"}`
	crbType   = "ClusterRoleBinding.v1.rbac.authorization.k8s.io"
)

func annotated(o client.Object, ann map[string]string) client.Object {
	o.SetAnnotations(ann)
	return o
}

// renderClusterScoped renders an Application in appNS with one component of
// type compType and the traits named, with the controller's scope check in
// place, and returns every rendered object.
func renderClusterScoped(t *testing.T, appNS, compType string, traits []string, nsAnnotations map[string]string, defs ...client.Object) ([]*unstructured.Unstructured, error) {
	t.Helper()
	mapper := meta.NewDefaultRESTMapper(nil)
	mapper.Add(schema.GroupVersionKind{Version: "v1", Kind: "ConfigMap"}, meta.RESTScopeNamespace)
	mapper.Add(schema.GroupVersionKind{Group: "rbac.authorization.k8s.io", Version: "v1", Kind: "ClusterRoleBinding"}, meta.RESTScopeRoot)
	objs := append([]client.Object{&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: appNS, Annotations: nsAnnotations}}}, defs...)
	if appNS != "vela-system" {
		objs = append(objs, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "vela-system"}})
	}
	cli := fake.NewClientBuilder().WithScheme(common.Scheme).WithRESTMapper(mapper).WithObjects(objs...).Build()
	singleton.KubeClient.Set(cli)
	t.Cleanup(func() { singleton.KubeClient.Reload() })

	scope := func(_ context.Context, _ string, gk schema.GroupKind) (bool, bool) {
		switch gk {
		case schema.GroupKind{Kind: "ConfigMap"}, schema.GroupKind{Group: "core.oam.dev", Kind: "Application"}:
			return true, true
		case schema.GroupKind{Group: "rbac.authorization.k8s.io", Kind: "ClusterRoleBinding"},
			schema.GroupKind{Group: "apiextensions.k8s.io", Kind: "CustomResourceDefinition"}:
			return false, true
		}
		return false, false
	}
	prev := scopeconfine.Default
	scopeconfine.Default = scopeconfine.NewChecker(scope, func() client.Reader { return cli }, time.Second)
	t.Cleanup(func() { scopeconfine.Default = prev })

	comp := oamcommon.ApplicationComponent{Name: "web", Type: compType}
	for _, tr := range traits {
		comp.Traits = append(comp.Traits, oamcommon.ApplicationTrait{Type: tr})
	}
	app := &v1beta1.Application{
		ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: appNS},
		Spec:       v1beta1.ApplicationSpec{Components: []oamcommon.ApplicationComponent{comp}},
	}
	ctx := util.SetNamespaceInCtx(context.Background(), appNS)
	af, err := NewApplicationParser(cli).GenerateAppFile(ctx, app)
	require.NoError(t, err)
	manifests, err := af.GenerateComponentManifests()
	if err != nil {
		return nil, err
	}
	var out []*unstructured.Unstructured
	for _, m := range manifests {
		if m.ComponentOutput != nil {
			out = append(out, m.ComponentOutput)
		}
		out = append(out, m.ComponentOutputsAndTraits...)
	}
	return out, nil
}

func withDefinitionGrants(t *testing.T, on bool) {
	t.Helper()
	prev := scopeconfine.EnableDefinitionGrants
	scopeconfine.EnableDefinitionGrants = on
	t.Cleanup(func() { scopeconfine.EnableDefinitionGrants = prev })
}

// dispatchAdmits runs the dispatch check on objs as the controller would.
func dispatchAdmits(owner string, objs []*unstructured.Unstructured) error {
	return scopeconfine.Default.Check(context.Background(), owner, objs)
}

func TestAPlatformDefinitionsClusterScopedOutputNeedsAGrant(t *testing.T) {
	withDefinitionGrants(t, false)
	platformCRB := tenantCompDef("c", "vela-system", crbOutput)

	_, err := renderClusterScoped(t, "team-a", "c", nil, nil, platformCRB)
	require.ErrorContains(t, err, "--legacy-cluster-scoped-writes", "refused when the Application is rendered, before dispatch")

	_, err = renderClusterScoped(t, "vela-system", "c", nil, nil, platformCRB)
	require.NoError(t, err, "an Application in the system namespace is not confined")

	objs, err := renderClusterScoped(t, "team-a", "c", nil,
		map[string]string{scopeconfine.AnnotationAllowedClusterScopedTypes: crbType}, platformCRB)
	require.NoError(t, err, "the Application's Namespace allows the kind")
	require.NoError(t, dispatchAdmits("team-a", objs))
}

func TestASystemDefinitionGrantsTheKindsItLists(t *testing.T) {
	granting := annotated(tenantCompDef("c", "vela-system", crbOutput),
		map[string]string{scopeconfine.AnnotationDefinitionAllowedClusterScopedTypes: crbType})

	withDefinitionGrants(t, false)
	_, err := renderClusterScoped(t, "team-a", "c", nil, nil, granting)
	require.ErrorContains(t, err, "--legacy-cluster-scoped-writes", "the definition's grant is ignored without --enable-definition-cluster-scoped-types")

	withDefinitionGrants(t, true)
	objs, err := renderClusterScoped(t, "team-a", "c", nil, nil, granting)
	require.NoError(t, err)
	require.Len(t, objs, 1)
	require.Contains(t, objs[0].GetAnnotations(), scopeconfine.AnnotationClusterScopedGrant, "marked for dispatch")
	require.NoError(t, dispatchAdmits("team-a", objs))
	require.NotContains(t, objs[0].GetAnnotations(), scopeconfine.AnnotationClusterScopedGrant, "and the mark never reaches the cluster")

	other := annotated(tenantCompDef("c", "vela-system", crbOutput),
		map[string]string{scopeconfine.AnnotationDefinitionAllowedClusterScopedTypes: "ClusterRole.v1.rbac.authorization.k8s.io"})
	_, err = renderClusterScoped(t, "team-a", "c", nil, nil, other)
	require.ErrorContains(t, err, "--legacy-cluster-scoped-writes", "only the kinds it lists")

	tenant := annotated(tenantCompDef("c", "team-a", crbOutput),
		map[string]string{scopeconfine.AnnotationDefinitionAllowedClusterScopedTypes: crbType})
	_, err = renderClusterScoped(t, "team-a", "c", nil, nil, tenant)
	require.ErrorContains(t, err, "cluster-scoped", "a definition outside the system namespace cannot grant itself")
}

func TestASystemTraitGrantsItsOwnOutputs(t *testing.T) {
	withDefinitionGrants(t, true)
	comp := tenantCompDef("c", "vela-system", cmIn(""))
	trait := annotated(tenantTraitDef("t", "vela-system", `outputs: b: {apiVersion: "rbac.authorization.k8s.io/v1", kind: "ClusterRoleBinding", metadata: name: "x"}`),
		map[string]string{scopeconfine.AnnotationDefinitionAllowedClusterScopedTypes: crbType})
	objs, err := renderClusterScoped(t, "team-a", "c", []string{"t"}, nil, comp, trait)
	require.NoError(t, err)
	require.NoError(t, dispatchAdmits("team-a", objs))
}

// A mark a template writes itself is never taken for a grant: dispatch refuses the object, and
// a granting definition's render replaces it with its own.
func TestATemplateCannotForgeTheMark(t *testing.T) {
	withDefinitionGrants(t, true)
	forged := `output: {apiVersion: "rbac.authorization.k8s.io/v1", kind: "ClusterRoleBinding", metadata: {name: "x", annotations: "app.oam.dev/cluster-scoped-grant": "0123"}}`
	granting := annotated(tenantCompDef("c", "vela-system", forged),
		map[string]string{scopeconfine.AnnotationDefinitionAllowedClusterScopedTypes: crbType})
	objs, err := renderClusterScoped(t, "team-a", "c", nil, nil, granting)
	require.NoError(t, err)
	require.NotEqual(t, "0123", objs[0].GetAnnotations()[scopeconfine.AnnotationClusterScopedGrant], "the render's own mark")
	require.NoError(t, dispatchAdmits("team-a", objs))

	planted := &unstructured.Unstructured{}
	planted.SetAPIVersion("rbac.authorization.k8s.io/v1")
	planted.SetKind("ClusterRoleBinding")
	planted.SetName("x")
	planted.SetAnnotations(map[string]string{scopeconfine.AnnotationClusterScopedGrant: "0123"})
	require.ErrorContains(t, dispatchAdmits("team-a", []*unstructured.Unstructured{planted}), "may not write ClusterRoleBinding",
		"dispatch refuses an object whose mark it did not write")
}

// A system definition that grants a kind its own output defines (a CRD and a resource of it in
// one render) keeps the grant, though the cluster does not know the kind yet.
func TestAGrantCoversAKindDefinedInTheSameRender(t *testing.T) {
	withDefinitionGrants(t, true)
	crdAndWidget := `output: {apiVersion: "example.com/v1", kind: "Widget", metadata: name: "w"}
outputs: crd: {apiVersion: "apiextensions.k8s.io/v1", kind: "CustomResourceDefinition", metadata: name: "widgets.example.com",
	spec: {group: "example.com", scope: "Cluster", names: {kind: "Widget", plural: "widgets"}}}`
	granting := annotated(tenantCompDef("c", "vela-system", crdAndWidget),
		map[string]string{scopeconfine.AnnotationDefinitionAllowedClusterScopedTypes: "Widget.v1.example.com,CustomResourceDefinition.v1.apiextensions.k8s.io"})
	objs, err := renderClusterScoped(t, "team-a", "c", nil, nil, granting)
	require.NoError(t, err)
	require.NoError(t, dispatchAdmits("team-a", objs))
}

func TestNoDefinitionWritesIntoTheSystemNamespaceForAnotherNamespace(t *testing.T) {
	_, err := renderClusterScoped(t, "team-a", "c", nil, nil, tenantCompDef("c", "vela-system", cmIn("vela-system")))
	require.ErrorContains(t, err, "reserved for the system")
	_, err = renderClusterScoped(t, "team-a", "c", nil, nil, tenantCompDef("c", "vela-system", cmIn("team-b")))
	require.NoError(t, err, "other namespaces are unchanged")

	prev := renderscope.LegacyCrossNamespaceWrites
	renderscope.LegacyCrossNamespaceWrites = legacy.Audit
	t.Cleanup(func() { renderscope.LegacyCrossNamespaceWrites = prev })
	_, err = renderClusterScoped(t, "team-a", "c", nil, nil, tenantCompDef("c", "vela-system", cmIn("vela-system")))
	require.NoError(t, err, "--legacy-cross-namespace-writes=audit")
}

func TestAnUnknownKindIsLeftToDispatch(t *testing.T) {
	_, err := renderClusterScoped(t, "team-a", "c", nil, nil,
		tenantCompDef("c", "vela-system", `output: {apiVersion: "example.com/v1", kind: "Widget", metadata: name: "w"}`))
	require.NoError(t, err, "the CRD may be installed by the time it is dispatched")
}

func TestASystemDefinitionGrantsWritesIntoTheSystemNamespace(t *testing.T) {
	appOut := `output: {apiVersion: "core.oam.dev/v1beta1", kind: "Application", metadata: {name: "crate-widget", namespace: "vela-system"}}`
	grant := map[string]string{scopeconfine.AnnotationDefinitionAllowedSystemNamespaceTypes: "Application.v1beta1.core.oam.dev"}

	objs, err := renderClusterScoped(t, "team-a", "crate", nil, nil, annotated(tenantCompDef("crate", "vela-system", appOut), grant))
	require.NoError(t, err, "a crate-like definition installs its Application into vela-system")
	require.NoError(t, dispatchAdmits("team-a", objs))

	_, err = renderClusterScoped(t, "team-a", "crate", nil, nil, tenantCompDef("crate", "vela-system", appOut))
	require.ErrorContains(t, err, "reserved for the system", "without the grant")

	_, err = renderClusterScoped(t, "team-a", "crate", nil, nil, annotated(tenantCompDef("crate", "team-a", appOut), grant))
	require.Error(t, err, "a definition outside the system namespace cannot grant itself")

	_, err = renderClusterScoped(t, "team-a", "crate", nil, nil, annotated(tenantCompDef("crate", "vela-system", cmIn("vela-system")), grant))
	require.ErrorContains(t, err, "reserved for the system", "only the kinds it lists")
}

// An object a system definition grants is marked only as that definition rendered it: an
// output a trait patches is not, so dispatch decides it by the usual rules.
func TestAGrantedOutputATraitPatchesIsNotMarked(t *testing.T) {
	appOut := `output: {apiVersion: "core.oam.dev/v1beta1", kind: "Application", metadata: {name: "crate-widget", namespace: "vela-system"}}`
	grant := map[string]string{scopeconfine.AnnotationDefinitionAllowedSystemNamespaceTypes: "Application.v1beta1.core.oam.dev"}
	crate := annotated(tenantCompDef("crate", "vela-system", appOut), grant)
	patching := tenantTraitDef("patching", "vela-system", `patch: spec: components: [{name: "x", type: "y"}]`)
	ownOutput := tenantTraitDef("cm", "vela-system", `outputs: extra: {apiVersion: "v1", kind: "ConfigMap", metadata: name: "extra"}`)

	_, err := renderClusterScoped(t, "team-a", "crate", []string{"patching"}, nil, crate, patching)
	require.ErrorContains(t, err, "reserved for the system", "patched by a trait")

	objs, err := renderClusterScoped(t, "team-a", "crate", []string{"cm"}, nil, crate, ownOutput)
	require.NoError(t, err, "a trait that only adds outputs of its own")
	require.NoError(t, dispatchAdmits("team-a", objs))

	_, err = renderClusterScoped(t, "vela-system", "crate", []string{"patching"}, nil, crate, patching)
	require.NoError(t, err, "an Application in vela-system")
}
