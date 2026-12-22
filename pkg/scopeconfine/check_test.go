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
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	configv1alpha1 "github.com/oam-dev/kubevela/apis/config.oam.dev/v1alpha1"
	"github.com/oam-dev/kubevela/pkg/accessrules"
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

	require.Error(t, resourcekeeper.CheckAdmission(context.Background(), "team-a", []*unstructured.Unstructured{crb()}))
	require.NoError(t, resourcekeeper.CheckAdmission(context.Background(), "team-a", []*unstructured.Unstructured{deployment("team-a")}))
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
	require.Error(t, check(noClient, "team-a", app("crds")), "a Namespace whose grant cannot be read")
	require.NoError(t, check(noClient, "team-a", app("team-a")), "its own namespace")
}

// rulesFrom is an access-rule Store over cfgs, read with a fake client.
func rulesFrom(t *testing.T, cfgs ...*configv1alpha1.Config) *accessrules.Store {
	t.Helper()
	scheme := runtime.NewScheme()
	require.NoError(t, clientgoscheme.AddToScheme(scheme))
	require.NoError(t, configv1alpha1.AddToScheme(scheme))
	b := fake.NewClientBuilder().WithScheme(scheme)
	for _, c := range cfgs {
		b = b.WithObjects(c)
	}
	cli := b.Build()
	return accessrules.NewStore(func() client.Reader { return cli }, time.Second, nil)
}

func clusterScopedRule(props string) *configv1alpha1.Config {
	return &configv1alpha1.Config{
		ObjectMeta: metav1.ObjectMeta{Name: "crossplane", Namespace: oam.SystemDefinitionNamespace},
		Spec: configv1alpha1.ConfigSpec{
			TemplateRef: &configv1alpha1.ConfigTemplateReference{Name: accessrules.TemplateClusterScopedAccess},
			Properties:  &runtime.RawExtension{Raw: []byte(props)},
		},
	}
}

func TestClusterScopedAccessRules(t *testing.T) {
	withModes(t, legacy.Off, legacy.Off)
	c := checker(t,
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "team-a", Labels: map[string]string{"crossplane": "true"}}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "team-b"}})
	c.Rules = rulesFrom(t, clusterScopedRule(`{"rules":[{"name":"crossplane","namespaces":{"matchLabels":{"crossplane":"true"}},
		"write":["ClusterRoleBinding.v1.rbac.authorization.k8s.io"]}]}`))

	require.NoError(t, check(c, "team-a", crb()), "allowed by the rule")
	err := check(c, "team-b", crb())
	require.ErrorContains(t, err, "cluster-scoped-access rule")
	require.ErrorContains(t, check(c, "team-a", obj("rbac.authorization.k8s.io/v1", "ClusterRole", "", "x")), "neither its Namespace nor an access rule")

	t.Run("an Application in another namespace gains nothing", func(t *testing.T) {
		app := obj("core.oam.dev/v1beta1", "Application", "team-a", "climb")
		require.ErrorContains(t, check(c, "team-b", app), "access rule crossplane")
		require.NoError(t, check(c, "team-a", obj("core.oam.dev/v1beta1", "Application", "team-a", "own")))
	})
	t.Run("an Application gains nothing it holds already, whichever way it holds it", func(t *testing.T) {
		crbKind := "ClusterRoleBinding.v1.rbac.authorization.k8s.io"
		c := checker(t,
			&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "by-rule", Labels: map[string]string{"crossplane": "true"}}},
			&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "by-annotation", Annotations: map[string]string{AnnotationAllowedClusterScopedTypes: crbKind}}},
			&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "readers", Labels: map[string]string{"readers": "true"}}},
			&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "plain"}})
		c.Rules = rulesFrom(t, clusterScopedRule(`{"rules":[
			{"name":"crossplane","namespaces":{"matchLabels":{"crossplane":"true"}},"write":["`+crbKind+`"]},
			{"name":"readers","namespaces":{"matchLabels":{"readers":"true"}},"read":["StorageClass.v1.storage.k8s.io"]}]}`))
		app := func(ns string) *unstructured.Unstructured { return obj("core.oam.dev/v1beta1", "Application", ns, "x") }
		require.NoError(t, check(c, "by-annotation", app("by-rule")), "the annotation holds what the rule gives")
		require.NoError(t, check(c, "by-rule", app("by-annotation")), "the rule holds what the annotation gives")
		require.ErrorContains(t, check(c, "plain", app("by-rule")), "access rule crossplane")
		require.ErrorContains(t, check(c, "plain", app("by-annotation")), "which Namespace plain does not")
		require.ErrorContains(t, check(c, "plain", app("readers")), "access rule readers", "a read is gained too")
	})
	t.Run("an admin rule outside vela-system grants nothing", func(t *testing.T) {
		cfg := clusterScopedRule(`{"rules":[{"name":"r","namespaces":{"names":["team-b"]},"write":["ClusterRoleBinding.v1.rbac.authorization.k8s.io"]}]}`)
		cfg.Namespace = "team-b"
		c2 := checker(t, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "team-b"}})
		c2.Rules = rulesFrom(t, cfg)
		require.Error(t, check(c2, "team-b", crb()))
	})
}

// TestANamespaceWriteChangesNoGrant: a Namespace's grant and isolation
// annotations say what other namespaces may do, so an Application outside the
// system namespace that may write Namespaces writes them as they are: it sets
// none, changes none and drops none it applied, whichever grant let it write
// the Namespace and whatever the legacy flags say. It may isolate one.
func TestANamespaceWriteChangesNoGrant(t *testing.T) {
	withModes(t, legacy.On, legacy.On)
	owner := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "team-a", Annotations: map[string]string{
		AnnotationAllowedClusterScopedTypes: "Namespace.v1",
	}}}
	other := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "other", Annotations: map[string]string{
		renderscope.AnnotationIsolated:       "true",
		renderscope.AnnotationReadableExcept: "team-a",
		oam.AnnotationLastAppliedConfig:      `{"metadata":{"annotations":{"app.oam.dev/isolated":"true"}}}`,
	}}}
	c := checker(t, owner, other)
	ns := func(name string, ann map[string]string) *unstructured.Unstructured {
		u := obj("v1", "Namespace", "", name)
		u.SetAnnotations(ann)
		return u
	}

	require.NoError(t, check(c, "team-a", ns("sub", nil)), "a new Namespace with no grant")
	require.NoError(t, check(c, "team-a", ns("sub", map[string]string{renderscope.AnnotationIsolated: "true"})), "isolating one")
	require.NoError(t, check(c, "team-a", ns("team-a", map[string]string{AnnotationAllowedClusterScopedTypes: "Namespace.v1"})),
		"a grant written as it is")
	require.NoError(t, check(c, "team-a", ns("other", map[string]string{renderscope.AnnotationIsolated: "true", "note": "x"})),
		"other annotations, and the grants it applied kept")

	for name, write := range map[string]*unstructured.Unstructured{
		"granting itself a kind":          ns("team-a", map[string]string{AnnotationAllowedClusterScopedTypes: "Namespace.v1,ClusterRole.v1.rbac.authorization.k8s.io"}),
		"granting a new Namespace a kind": ns("sub", map[string]string{AnnotationAllowedClusterScopedTypes: "ClusterRole.v1.rbac.authorization.k8s.io"}),
		"opening another namespace":       ns("other", map[string]string{renderscope.AnnotationIsolated: "true", renderscope.AnnotationReadableFrom: "team-a"}),
		"narrowing an exception":          ns("other", map[string]string{renderscope.AnnotationIsolated: "true", renderscope.AnnotationReadableExcept: ""}),
		"lifting isolation":               ns("other", map[string]string{renderscope.AnnotationIsolated: "false"}),
		"dropping isolation it applied":   ns("other", nil),
	} {
		require.ErrorContains(t, check(c, "team-a", write), "may not change", name)
		require.ErrorContains(t, c.CheckRendered(context.Background(), "team-a", []*unstructured.Unstructured{write}), "may not change", name)
	}
	require.NoError(t, check(c, oam.SystemDefinitionNamespace, ns("team-a", map[string]string{AnnotationAllowedClusterScopedTypes: "*"})),
		"the system namespace's Applications are not confined")
}

// A tenant isolates only its own namespace or one it creates, never another
// tenant's or a system namespace, and lifting isolation stays an administrator's.
func TestATenantIsolatesOnlyItsOwnNamespace(t *testing.T) {
	withModes(t, legacy.On, legacy.On)
	grant := map[string]string{AnnotationAllowedClusterScopedTypes: "Namespace.v1"}
	c := checker(t,
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "team-a", Annotations: grant}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "team-c"}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "kube-system"}},
	)
	isolated := func(name string, extra map[string]string) *unstructured.Unstructured {
		u := obj("v1", "Namespace", "", name)
		ann := map[string]string{renderscope.AnnotationIsolated: "true"}
		for k, v := range extra {
			ann[k] = v
		}
		u.SetAnnotations(ann)
		return u
	}

	require.NoError(t, check(c, "team-a", isolated("team-a", grant)), "its own namespace")
	require.NoError(t, check(c, "team-a", isolated("team-a-sub", nil)), "a namespace it creates")
	for _, name := range []string{"team-c", "kube-system"} {
		require.ErrorContains(t, check(c, "team-a", isolated(name, nil)), "may not change annotation app.oam.dev/isolated on Namespace "+name)
	}
}

// The guard reads the Namespace as it is now, not as the checker cached it: a
// grant an administrator has just removed is not written back.
func TestTheGrantGuardReadsTheNamespaceLive(t *testing.T) {
	withModes(t, legacy.On, legacy.On)
	granted := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "team-a", Annotations: map[string]string{
		AnnotationAllowedClusterScopedTypes: "Namespace.v1,ClusterRole.v1.rbac.authorization.k8s.io",
	}}}
	cached := fake.NewClientBuilder().WithObjects(granted.DeepCopy()).Build()
	live := fake.NewClientBuilder().WithObjects(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "team-a", Annotations: map[string]string{
		AnnotationAllowedClusterScopedTypes: "Namespace.v1",
	}}}).Build()
	c := NewChecker(scopes(nil), func() client.Reader { return cached }, time.Minute)
	c.LiveReader = func() client.Reader { return live }

	write := obj("v1", "Namespace", "", "team-a")
	write.SetAnnotations(granted.Annotations)
	require.ErrorContains(t, check(c, "team-a", write), "may not change annotation "+AnnotationAllowedClusterScopedTypes)
}

// An isolated hub namespace takes no object from another namespace's
// Application, whatever placed it there: a topology, an override or a
// component that names the namespace.
func TestNoDispatchIntoAnIsolatedNamespace(t *testing.T) {
	withModes(t, legacy.On, legacy.On)
	c := checker(t,
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "team-a"}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "payments", Annotations: map[string]string{renderscope.AnnotationIsolated: "true"}}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "open"}})

	require.ErrorContains(t, check(c, "team-a", deployment("payments")), "namespace payments is isolated")
	require.ErrorContains(t, c.CheckRendered(context.Background(), "team-a", []*unstructured.Unstructured{deployment("payments")}), "namespace payments is isolated")
	app := obj("core.oam.dev/v1beta1", "Application", "payments", "web")
	require.ErrorContains(t, check(c, "team-a", app), "namespace payments is isolated", "an Application too")
	require.ErrorContains(t, c.CheckRendered(context.Background(), "team-a", []*unstructured.Unstructured{app}), "namespace payments is isolated")
	require.NoError(t, check(c, "payments", deployment("payments")), "its own Applications")
	require.NoError(t, check(c, "team-a", deployment("open")))
	require.NoError(t, check(c, oam.SystemDefinitionNamespace, deployment("payments")), "Applications in vela-system")
	onCluster := deployment("payments")
	oam.SetCluster(onCluster, "edge")
	require.NoError(t, check(c, "team-a", onCluster), "isolation is the hub namespace's")
}

// A tenant Application may not set a Namespace label an access rule selects
// namespaces on, so it cannot match itself into a rule.
func TestANamespaceWriteSetsNoRuleLabel(t *testing.T) {
	withModes(t, legacy.On, legacy.On)
	grant := map[string]string{AnnotationAllowedClusterScopedTypes: "Namespace.v1"}
	c := checker(t, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "team-a", Annotations: grant, Labels: map[string]string{"tier": "tenant"}}})
	c.Rules = rulesFrom(t, clusterScopedRule(`{"rules":[{"name":"platform","namespaces":{"matchLabels":{"team":"platform"}},
		"write":["ClusterRole.v1.rbac.authorization.k8s.io"]}]}`))
	ns := func(name string, labels map[string]string) *unstructured.Unstructured {
		u := obj("v1", "Namespace", "", name)
		u.SetAnnotations(grant)
		u.SetLabels(labels)
		return u
	}

	require.NoError(t, check(c, "team-a", ns("team-a", map[string]string{"tier": "tenant", "istio-injection": "enabled"})), "labels no rule selects on")
	require.ErrorContains(t, check(c, "team-a", ns("team-a", map[string]string{"team": "platform"})), "may not set label team on Namespace team-a")
	sub := obj("v1", "Namespace", "", "team-a-sub")
	sub.SetLabels(map[string]string{"team": "platform"})
	require.ErrorContains(t, check(c, "team-a", sub), "may not set label team", "a Namespace it creates")
}

// A grant annotation the tenant does not render is carried into its write, so
// a full update (a replace strategy) keeps it as a patch would.
func TestANamespaceWriteKeepsTheGrantsItDoesNotRender(t *testing.T) {
	withModes(t, legacy.On, legacy.On)
	c := checker(t, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "team-a", Annotations: map[string]string{
		AnnotationAllowedClusterScopedTypes:  "Namespace.v1",
		renderscope.AnnotationWritableExcept: "ConfigMap.v1",
	}}})
	write := obj("v1", "Namespace", "", "team-a")
	write.SetAnnotations(map[string]string{AnnotationAllowedClusterScopedTypes: "Namespace.v1", "note": "x"})
	require.NoError(t, check(c, "team-a", write))
	require.Equal(t, "ConfigMap.v1", write.GetAnnotations()[renderscope.AnnotationWritableExcept])
	require.Equal(t, "x", write.GetAnnotations()["note"])
}

// A label an access rule selects on that the tenant leaves out is carried into
// its write, as the grant annotations are.
func TestANamespaceWriteKeepsTheRuleLabelsItDoesNotRender(t *testing.T) {
	withModes(t, legacy.On, legacy.On)
	grant := map[string]string{AnnotationAllowedClusterScopedTypes: "Namespace.v1"}
	c := checker(t, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "team-a", Annotations: grant,
		Labels: map[string]string{"team": "payments", "other": "y"}}})
	c.Rules = rulesFrom(t, clusterScopedRule(`{"rules":[{"name":"payments","namespaces":{"matchLabels":{"team":"payments"}},
		"read":["ClusterRole.v1.rbac.authorization.k8s.io"]}]}`))
	write := obj("v1", "Namespace", "", "team-a")
	write.SetAnnotations(grant)
	write.SetLabels(map[string]string{"note": "x"})
	require.NoError(t, check(c, "team-a", write))
	require.Equal(t, map[string]string{"team": "payments", "note": "x"}, write.GetLabels())
}
