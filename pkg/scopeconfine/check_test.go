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

package scopeconfine

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/oam-dev/kubevela/pkg/legacy"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/oam/renderscope"
	"github.com/oam-dev/kubevela/pkg/resourcekeeper"
)

func obj(apiVersion, kind, namespace, name string) *unstructured.Unstructured {
	u := &unstructured.Unstructured{}
	u.SetAPIVersion(apiVersion)
	u.SetKind(kind)
	u.SetNamespace(namespace)
	u.SetName(name)
	return u
}

func deployment(ns string) *unstructured.Unstructured { return obj("apps/v1", "Deployment", ns, "web") }
func crb() *unstructured.Unstructured {
	return obj("rbac.authorization.k8s.io/v1", "ClusterRoleBinding", "", "team-a-admin")
}

// scopes answers like the catalogue: built-ins and the kinds listed, nothing else.
func scopes(extra map[schema.GroupKind]bool) func(context.Context, string, schema.GroupKind) (bool, bool) {
	known := map[schema.GroupKind]bool{
		{Group: "apps", Kind: "Deployment"}:                               true,
		{Kind: "ConfigMap"}:                                               true,
		{Group: "core.oam.dev", Kind: "Application"}:                      true,
		{Kind: "Namespace"}:                                               false,
		{Group: "rbac.authorization.k8s.io", Kind: "ClusterRoleBinding"}:  false,
		{Group: "rbac.authorization.k8s.io", Kind: "ClusterRole"}:         false,
		{Group: "apiextensions.k8s.io", Kind: "CustomResourceDefinition"}: false,
	}
	for k, v := range extra {
		known[k] = v
	}
	return func(_ context.Context, _ string, gk schema.GroupKind) (bool, bool) {
		ns, ok := known[gk]
		return ns, ok
	}
}

func checker(t *testing.T, namespaces ...*corev1.Namespace) *Checker {
	t.Helper()
	b := fake.NewClientBuilder()
	for _, ns := range namespaces {
		b = b.WithObjects(ns)
	}
	cli := b.Build()
	return NewChecker(scopes(nil), func() client.Reader { return cli }, time.Second)
}

func withModes(t *testing.T, crossNS, clusterScoped legacy.Mode) {
	t.Helper()
	prevNS, prevCS := renderscope.LegacyCrossNamespaceWrites, renderscope.LegacyClusterScopedWrites
	renderscope.LegacyCrossNamespaceWrites, renderscope.LegacyClusterScopedWrites = crossNS, clusterScoped
	t.Cleanup(func() { renderscope.LegacyCrossNamespaceWrites, renderscope.LegacyClusterScopedWrites = prevNS, prevCS })
}

func check(c *Checker, owner string, objs ...*unstructured.Unstructured) error {
	return c.Check(context.Background(), owner, objs)
}

func TestTheSystemNamespaceIsNeverATarget(t *testing.T) {
	withModes(t, legacy.Off, legacy.Off)
	c := checker(t)

	err := check(c, "team-a", deployment(oam.SystemDefinitionNamespace))
	require.Error(t, err)
	require.Contains(t, err.Error(), "Deployment.apps vela-system/web")
	require.Contains(t, err.Error(), "--legacy-cross-namespace-writes")

	require.NoError(t, check(c, "team-a", deployment("team-a")), "the Application's own namespace")
	require.NoError(t, check(c, "team-a", deployment("team-b")), "other namespaces are unchanged")
	require.NoError(t, check(c, oam.SystemDefinitionNamespace, deployment(oam.SystemDefinitionNamespace)),
		"an Application in the system namespace writes there")
}

func TestTheSystemNamespaceRuleFollowsItsLegacyFlag(t *testing.T) {
	for _, mode := range []legacy.Mode{legacy.Audit, legacy.On} {
		withModes(t, mode, legacy.Off)
		require.NoError(t, check(checker(t), "team-a", deployment(oam.SystemDefinitionNamespace)), string(mode))
	}
}

func TestApplicationsOutsideTheSystemNamespaceWriteNoClusterScopedObjects(t *testing.T) {
	withModes(t, legacy.Off, legacy.Off)
	c := checker(t)

	err := check(c, "team-a", crb())
	require.Error(t, err)
	require.Contains(t, err.Error(), "ClusterRoleBinding.rbac.authorization.k8s.io team-a-admin")
	require.Contains(t, err.Error(), "--legacy-cluster-scoped-writes")
	require.Contains(t, err.Error(), AnnotationAllowedClusterScopedTypes, "the refusal says how to grant it")

	require.NoError(t, check(c, oam.SystemDefinitionNamespace, crb()), "addons keep writing cluster-scoped objects")

	for _, mode := range []legacy.Mode{legacy.Audit, legacy.On} {
		withModes(t, legacy.Off, mode)
		require.NoError(t, check(c, "team-a", crb()), string(mode))
	}
}

func TestANamespaceGrantsListedClusterScopedKinds(t *testing.T) {
	withModes(t, legacy.Off, legacy.Off)
	granted := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "team-a", Annotations: map[string]string{
		AnnotationAllowedClusterScopedTypes: "ClusterRole.v1.rbac.authorization.k8s.io, Widget.v1.example.com",
	}}}
	wild := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "team-w", Annotations: map[string]string{
		AnnotationAllowedClusterScopedTypes: "*",
	}}}
	bad := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "team-x", Annotations: map[string]string{
		AnnotationAllowedClusterScopedTypes: "ClusterRole.v1.rbac.authorization.k8s.io,nonsense",
	}}}
	c := checker(t, granted, wild, bad)

	require.NoError(t, check(c, "team-a", obj("rbac.authorization.k8s.io/v1", "ClusterRole", "", "reader")))
	require.NoError(t, check(c, "team-a", obj("rbac.authorization.k8s.io/v2", "ClusterRole", "", "reader")), "any version")
	require.Error(t, check(c, "team-a", crb()), "only the kinds listed")
	require.Error(t, check(c, "team-b", obj("rbac.authorization.k8s.io/v1", "ClusterRole", "", "reader")), "only for that namespace")

	err := check(c, "team-w", crb())
	require.Error(t, err, "a wildcard grants nothing")
	require.Contains(t, err.Error(), "invalid")
	require.Error(t, check(c, "team-x", obj("rbac.authorization.k8s.io/v1", "ClusterRole", "", "reader")),
		"an annotation that does not parse grants nothing")
}

func TestAnUnknownKindIsTreatedAsClusterScoped(t *testing.T) {
	withModes(t, legacy.Off, legacy.Off)
	c := checker(t)

	err := check(c, "team-a", obj("example.com/v1", "Mystery", "team-a", "m"))
	require.Error(t, err, "a kind no cluster reports fails closed, whatever namespace it names")
	require.Contains(t, err.Error(), "unknown")
}

func TestAKindDefinedInTheSameBatchUsesThatDefinition(t *testing.T) {
	withModes(t, legacy.Off, legacy.Off)
	granted := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "team-a", Annotations: map[string]string{
		AnnotationAllowedClusterScopedTypes: "CustomResourceDefinition.v1.apiextensions.k8s.io",
	}}}
	c := checker(t, granted)
	def := obj("apiextensions.k8s.io/v1", "CustomResourceDefinition", "", "widgets.example.com")
	_ = unstructured.SetNestedField(def.Object, "example.com", "spec", "group")
	_ = unstructured.SetNestedField(def.Object, "Widget", "spec", "names", "kind")
	_ = unstructured.SetNestedField(def.Object, "Namespaced", "spec", "scope")

	require.NoError(t, check(c, "team-a", def, obj("example.com/v1", "Widget", "team-a", "w")),
		"a CRD and its namespaced resources in one Application")
	require.Error(t, check(c, "team-a", def, obj("example.com/v1", "Widget", oam.SystemDefinitionNamespace, "w")),
		"and the namespace rule still applies to them")
}

func TestAMarkFromThisProcessAllowsAClusterScopedObject(t *testing.T) {
	withModes(t, legacy.Off, legacy.Off)
	c := checker(t)

	marked := crb()
	Mark("team-a", marked)
	require.NoError(t, check(c, "team-a", marked))
	require.NotContains(t, marked.GetAnnotations(), AnnotationClusterScopedGrant, "the mark never reaches the cluster")

	forged := crb()
	forged.SetAnnotations(map[string]string{AnnotationClusterScopedGrant: "0123abcd"})
	require.Error(t, check(c, "team-a", forged), "a template or step cannot write a valid mark")
	require.NotContains(t, forged.GetAnnotations(), AnnotationClusterScopedGrant)

	other := crb()
	Mark("team-b", other)
	require.Error(t, check(c, "team-a", other), "a mark is for one owner")

	renamed := crb()
	Mark("team-a", renamed)
	renamed.SetName("something-else")
	require.Error(t, check(c, "team-a", renamed), "a mark is for one object")

	system := crb()
	system.SetAnnotations(map[string]string{AnnotationClusterScopedGrant: "x"})
	require.NoError(t, check(c, oam.SystemDefinitionNamespace, system))
	require.NotContains(t, system.GetAnnotations(), AnnotationClusterScopedGrant, "stripped for every owner")
}

func TestNoOwnerIsNotChecked(t *testing.T) {
	withModes(t, legacy.Off, legacy.Off)
	require.NoError(t, check(checker(t), "", obj("v1", "Namespace", "", "release-ns")),
		"Helm's namespace-creation probe names no owner")
}

func TestTheCheckRunsInTheAdmissionChain(t *testing.T) {
	withModes(t, legacy.Off, legacy.Off)
	restore := resourcekeeper.SetAdmissionCheck(checker(t).Check)
	defer restore()

	require.Error(t, resourcekeeper.RunAdmissionCheck(context.Background(), "team-a", []*unstructured.Unstructured{crb()}))
	require.NoError(t, resourcekeeper.RunAdmissionCheck(context.Background(), "team-a", []*unstructured.Unstructured{deployment("team-a")}))
}

func TestAMarkForTheSystemNamespaceAllowsThatObjectThere(t *testing.T) {
	withModes(t, legacy.Off, legacy.Off)
	c := checker(t)
	app := func() *unstructured.Unstructured {
		return obj("core.oam.dev/v1beta1", "Application", oam.SystemDefinitionNamespace, "crate-widget")
	}

	marked := app()
	MarkSystemNamespace("team-a", marked)
	require.NoError(t, check(c, "team-a", marked))
	require.NotContains(t, marked.GetAnnotations(), AnnotationClusterScopedGrant, "the mark never reaches the cluster")

	require.Error(t, check(c, "team-a", app()), "unmarked")

	clusterMark := app()
	Mark("team-a", clusterMark)
	require.Error(t, check(c, "team-a", clusterMark), "a cluster-scoped grant does not stand in for a system namespace one")

	nsMarked := crb()
	MarkSystemNamespace("team-a", nsMarked)
	require.Error(t, check(c, "team-a", nsMarked), "nor the reverse")

	renamed := app()
	MarkSystemNamespace("team-a", renamed)
	renamed.SetName("other")
	require.Error(t, check(c, "team-a", renamed), "a mark is for one object")
}

func TestASystemDefinitionGrantsSystemNamespaceKindsItLists(t *testing.T) {
	ann := map[string]string{AnnotationDefinitionAllowedSystemNamespaceTypes: "Application.v1beta1.core.oam.dev"}
	require.True(t, DefinitionGrantsSystemNamespace(ann, schema.GroupKind{Group: "core.oam.dev", Kind: "Application"}))
	require.False(t, DefinitionGrantsSystemNamespace(ann, schema.GroupKind{Group: "apps", Kind: "Deployment"}))
	require.False(t, DefinitionGrantsSystemNamespace(map[string]string{AnnotationDefinitionAllowedSystemNamespaceTypes: "*"},
		schema.GroupKind{Group: "core.oam.dev", Kind: "Application"}), "no wildcard")
	require.False(t, DefinitionGrantsSystemNamespace(nil, schema.GroupKind{Group: "core.oam.dev", Kind: "Application"}))
}

// A caller that creates CRDs before it is checked (Helm installs a chart's crds/ first) passes
// them as defined kinds: their resources are judged by those CRDs, not refused as unknown, and
// the CRDs themselves are not checked again here.
func TestKindsDefinedByTheCallerAreKnown(t *testing.T) {
	withModes(t, legacy.Off, legacy.Off)
	c := checker(t)
	def := obj("apiextensions.k8s.io/v1", "CustomResourceDefinition", "", "widgets.example.com")
	_ = unstructured.SetNestedField(def.Object, "example.com", "spec", "group")
	_ = unstructured.SetNestedField(def.Object, "Widget", "spec", "names", "kind")
	_ = unstructured.SetNestedField(def.Object, "Namespaced", "spec", "scope")
	widget := obj("example.com/v1", "Widget", "team-a", "w")

	require.Error(t, check(c, "team-a", widget), "unknown without the definition")
	ctx := WithDefinedKinds(context.Background(), []*unstructured.Unstructured{def})
	require.NoError(t, c.Check(ctx, "team-a", []*unstructured.Unstructured{widget}))
	require.Error(t, c.Check(ctx, "team-a", []*unstructured.Unstructured{obj("example.com/v1", "Widget", oam.SystemDefinitionNamespace, "w")}),
		"the namespace rule still applies to them")
}

// An Application written into another namespace is judged there by that namespace's grant, so
// one is refused where that grant allows a kind its writer's namespace does not.
func TestAnApplicationIsNotWrittenWhereItGainsAGrant(t *testing.T) {
	withModes(t, legacy.Off, legacy.Off)
	grant := func(name, kinds string) *corev1.Namespace {
		return &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: name, Annotations: map[string]string{AnnotationAllowedClusterScopedTypes: kinds}}}
	}
	c := checker(t, grant("team-a", "ClusterRole.v1.rbac.authorization.k8s.io"),
		grant("roles", "ClusterRole.v1.rbac.authorization.k8s.io"),
		grant("crds", "CustomResourceDefinition.v1.apiextensions.k8s.io"),
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "plain"}})
	app := func(ns string) *unstructured.Unstructured {
		return obj("core.oam.dev/v1beta1", "Application", ns, "child")
	}

	require.NoError(t, check(c, "team-a", app("team-a")), "its own namespace")
	require.NoError(t, check(c, "team-a", app("plain")), "a namespace that grants nothing")
	require.NoError(t, check(c, "team-a", app("roles")), "a namespace that grants what the writer's does")
	require.NoError(t, check(c, "team-a", deployment("crds")), "other kinds are unchanged")
	err := check(c, "team-a", app("crds"))
	require.ErrorContains(t, err, "customresourcedefinition")
	require.NoError(t, check(c, "team-b", app("plain")))
	require.Error(t, check(c, "team-b", app("roles")), "a writer whose namespace grants nothing")
	require.ErrorContains(t, err, renderscope.RestartAfterGrant, "a grant alone does not run the workflow again")

	noClient := NewChecker(scopes(nil), func() client.Reader { return nil }, time.Second)
	require.ErrorContains(t, check(noClient, "team-a", app("crds")), "--legacy-cross-namespace-writes=audit or on", "a Namespace whose grant cannot be read")
	require.NoError(t, check(noClient, "team-a", app("team-a")), "its own namespace")

	withModes(t, legacy.Audit, legacy.Off)
	require.NoError(t, check(noClient, "team-a", app("crds")), "--legacy-cross-namespace-writes=audit writes it as before")
}

// Marking and unmarking touch only the mark: an annotation whose value is not a string, which
// GetAnnotations would drop with all the others, is left as it was.
func TestAMarkLeavesOtherAnnotationsAlone(t *testing.T) {
	o := crb()
	require.NoError(t, unstructured.SetNestedField(o.Object, map[string]interface{}{"keep": "me", "count": int64(3)}, "metadata", "annotations"))
	Mark("team-a", o)
	ann, _, err := unstructured.NestedMap(o.Object, "metadata", "annotations")
	require.NoError(t, err)
	require.Equal(t, "me", ann["keep"])
	require.Equal(t, int64(3), ann["count"])
	require.Contains(t, ann, AnnotationClusterScopedGrant)
	require.True(t, hasMark("team-a", o).clusterScoped, "the mark verifies")

	Unmark(o)
	ann, _, err = unstructured.NestedMap(o.Object, "metadata", "annotations")
	require.NoError(t, err)
	require.Equal(t, map[string]interface{}{"keep": "me", "count": int64(3)}, ann)
}
