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

package renderscope

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/kubevela/pkg/multicluster"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/oam-dev/kubevela/pkg/legacy"
)

var (
	configMap = schema.GroupKind{Kind: "ConfigMap"}
	secret    = schema.GroupKind{Kind: "Secret"}
	cert      = schema.GroupKind{Group: "cert-manager.io", Kind: "Certificate"}
	role      = schema.GroupKind{Group: "rbac.authorization.k8s.io", Kind: "Role"}
)

func TestTierOf(t *testing.T) {
	require.Equal(t, TierPlatform, TierOf("vela-system"))
	require.Equal(t, TierTenant, TierOf("team-a"))
	require.Equal(t, TierTenant, TierOf(""))
}

func TestScopeInContext(t *testing.T) {
	_, ok := From(context.Background())
	require.False(t, ok)
	ctx := WithAppNamespace(context.Background(), "team-a")
	ctx = WithDefinition(ctx, DefinitionRef{Kind: "ComponentDefinition", Name: "web", Namespace: "vela-system"})
	s, ok := From(ctx)
	require.True(t, ok)
	require.Equal(t, Scope{AppNamespace: "team-a", Definition: DefinitionRef{Kind: "ComponentDefinition", Name: "web", Namespace: "vela-system"}, Tier: TierPlatform}, s)
	s, _ = From(WithDefinition(ctx, DefinitionRef{Kind: "TraitDefinition", Name: "t", Namespace: "team-a"}))
	require.Equal(t, TierTenant, s.Tier)
	require.Equal(t, "team-a", s.AppNamespace)
}

func TestProvenanceStampAndFailClosed(t *testing.T) {
	obj := &unstructured.Unstructured{}
	p, ok := FromObject(obj)
	require.False(t, ok, "no stamp")
	require.Equal(t, TierTenant, p.Tier)
	require.True(t, p.Tenant())

	// A template that writes the annotation itself is overwritten by Stamp.
	obj.SetAnnotations(map[string]string{AnnotationProvenance: `{"tier":"platform"}`, "keep": "me"})
	Stamp(obj, Provenance{Definition: DefinitionRef{Kind: "ComponentDefinition", Name: "web", Namespace: "team-a"}, Tier: TierTenant,
		Origin: Origin{Kind: "ConfigMap", Namespace: "team-a"}})
	p, ok = FromObject(obj)
	require.True(t, ok)
	require.Equal(t, TierTenant, p.Tier)
	require.Equal(t, "team-a", p.Origin.Namespace)

	obj.SetAnnotations(map[string]string{AnnotationProvenance: `not json`})
	p, ok = FromObject(obj)
	require.False(t, ok)
	require.True(t, p.Tenant())
	obj.SetAnnotations(map[string]string{AnnotationProvenance: `{"tier":"root"}`})
	_, ok = FromObject(obj)
	require.False(t, ok, "an unknown tier does not parse")

	Stamp(obj, Provenance{Definition: DefinitionRef{Name: "web", Namespace: "vela-system"}, Tier: TierPlatform})
	p, _ = FromObject(obj)
	require.False(t, p.Tenant())
	AddPatcher(obj, Patcher{DefinitionRef: DefinitionRef{Kind: "TraitDefinition", Name: "t", Namespace: "team-a"}, Tier: TierTenant})
	p, _ = FromObject(obj)
	require.True(t, p.Tenant(), "one tenant patcher makes the object tenant")
	require.Len(t, p.PatchedBy, 1)

	Strip(obj)
	require.Empty(t, obj.GetAnnotations())
}

func TestParseGroupKinds(t *testing.T) {
	got, err := ParseGroupKinds(" ConfigMap.v1, Certificate.v1.cert-manager.io,Secret.v1.core, Foo.v1.Example.COM ")
	require.NoError(t, err)
	require.Equal(t, map[schema.GroupKind]struct{}{
		{Kind: "configmap"}: {}, {Group: "cert-manager.io", Kind: "certificate"}: {}, {Kind: "secret"}: {}, {Group: "example.com", Kind: "foo"}: {},
	}, got)
	// kind and group are checked as the API server checks a CRD's kind and group
	for _, bad := range []string{"ConfigMap", "ConfigMap.1", "ConfigMap.v1.a/b", ".v1", "Kind:x.v1", "Deployment.v1.",
		"Secret.v1.", "Config Map.v1", "X.v1.Cert_Manager.io", "Certificate.v1.cert-manager.io.", "1Kind.v1"} {
		_, err := ParseGroupKinds(bad)
		require.Error(t, err, bad)
	}
}

func nsWith(name string, ann map[string]string) *corev1.Namespace {
	return &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: name, Annotations: ann}}
}

func grantsFor(objs ...client.Object) *Grants {
	scheme := runtime.NewScheme()
	_ = corev1.AddToScheme(scheme)
	cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).Build()
	return NewGrants(func() client.Reader { return cli }, time.Minute)
}

func TestGrants(t *testing.T) {
	ctx := context.Background()
	g := grantsFor(
		nsWith("plain", nil),
		nsWith("open", map[string]string{AnnotationReadableFrom: "*", AnnotationWritableFrom: "*"}),
		nsWith("reads", map[string]string{AnnotationReadableFrom: "team-b, team-a", AnnotationReadableExcept: "Certificate.v1.cert-manager.io"}),
		nsWith("writes", map[string]string{AnnotationWritableFrom: "team-a", AnnotationWritableExcept: "Deployment.v1.apps"}),
		nsWith("broken", map[string]string{AnnotationReadableFrom: "*", AnnotationReadableExcept: "Deployment"}),
		// a consumer annotating its own namespace opens it to others, not
		// others to it
		nsWith("team-a", map[string]string{AnnotationReadableFrom: "*"}),
	)
	require.NoError(t, g.Allowed(ctx, Read, "team-a", "team-a", secret), "own namespace, even Secrets")
	require.Error(t, g.Allowed(ctx, Read, "team-a", "plain", configMap), "no annotation, no access")
	require.Error(t, g.Allowed(ctx, Read, "team-a", "missing", configMap), "no namespace, no access")
	require.NoError(t, g.Allowed(ctx, Read, "team-a", "open", configMap))
	require.NoError(t, g.Allowed(ctx, Read, "team-a", "reads", configMap))
	require.Error(t, g.Allowed(ctx, Read, "team-c", "reads", configMap), "not listed")
	require.Error(t, g.Allowed(ctx, Read, "team-a", "reads", cert), "excepted")
	require.Error(t, g.Allowed(ctx, Write, "team-a", "reads", configMap), "a read grant does not allow writes")
	require.NoError(t, g.Allowed(ctx, Write, "team-a", "writes", configMap))
	require.Error(t, g.Allowed(ctx, Read, "team-a", "writes", configMap), "a write grant does not allow reads")
	require.Error(t, g.Allowed(ctx, Write, "team-a", "writes", schema.GroupKind{Group: "apps", Kind: "Deployment"}), "excepted in any version")
	require.Error(t, g.Allowed(ctx, Read, "team-a", "open", secret), "Secrets are never readable across namespaces")
	for _, gk := range []schema.GroupKind{role, {Group: "rbac.authorization.k8s.io", Kind: "RoleBinding"}, {Kind: "ServiceAccount"},
		{Group: "networking.k8s.io", Kind: "NetworkPolicy"}, {Kind: "ResourceQuota"}, {Kind: "LimitRange"}, secret} {
		require.Error(t, g.Allowed(ctx, Write, "team-a", "open", gk), "built-in write exclusion %v", gk)
	}
	require.Error(t, g.Allowed(ctx, Read, "team-a", "broken", configMap), "an unreadable except list grants nothing")
	require.Error(t, g.Allowed(ctx, Read, "team-b", "plain", configMap))
}

func TestGrantsAreCachedForTTL(t *testing.T) {
	ctx := context.Background()
	ns := nsWith("target", nil)
	g := grantsFor(ns)
	clock := time.Unix(0, 0)
	g.now = func() time.Time { return clock }
	require.Error(t, g.Allowed(ctx, Read, "team-a", "target", configMap))
	cli := g.Reader().(client.Client)
	require.NoError(t, cli.Get(ctx, client.ObjectKeyFromObject(ns), ns))
	ns.Annotations = map[string]string{AnnotationReadableFrom: "team-a"}
	require.NoError(t, cli.Update(ctx, ns))
	require.Error(t, g.Allowed(ctx, Read, "team-a", "target", configMap), "still cached")
	clock = clock.Add(2 * time.Minute)
	require.NoError(t, g.Allowed(ctx, Read, "team-a", "target", configMap), "expired")
}

func withGrants(t *testing.T, objs ...client.Object) {
	prev := DefaultGrants
	DefaultGrants = grantsFor(objs...)
	t.Cleanup(func() { DefaultGrants = prev })
}

func withMode(t *testing.T, m *legacy.Mode, v legacy.Mode) {
	prev := *m
	*m = v
	t.Cleanup(func() { *m = prev })
}

func TestCheckRead(t *testing.T) {
	withGrants(t, nsWith("shared", map[string]string{AnnotationReadableFrom: "team-a"}), nsWith("vela-system", nil))
	tenant := WithDefinition(WithAppNamespace(context.Background(), "team-a"), DefinitionRef{Kind: "SourceDefinition", Name: "s", Namespace: "team-a"})
	platform := WithDefinition(WithAppNamespace(context.Background(), "team-a"), DefinitionRef{Kind: "SourceDefinition", Name: "s", Namespace: "vela-system"})
	get := func(ns string, gk schema.GroupKind) Target {
		return Target{Namespace: ns, Name: "x", GroupKind: gk, Namespaced: true}
	}
	for name, ctx := range map[string]context.Context{"tenant": tenant, "platform": platform} {
		require.NoError(t, CheckRead(ctx, get("team-a", configMap)), name)
		require.NoError(t, CheckRead(ctx, get("team-a", secret)), name)
		require.NoError(t, CheckRead(ctx, Target{Namespace: "team-a", GroupKind: configMap, Namespaced: true, List: true}), name)
		require.NoError(t, CheckRead(ctx, get("shared", configMap)), name)
		err := CheckRead(ctx, get("vela-system", secret))
		require.ErrorContains(t, err, "a Namespace grant never covers Secrets", name)
		require.ErrorContains(t, CheckRead(ctx, get("vela-system", configMap)), "definition.oam.dev/readable-from", name)
		require.ErrorContains(t, CheckRead(ctx, Target{GroupKind: configMap, Namespaced: true, List: true}), "every namespace", name)
		require.ErrorContains(t, CheckRead(ctx, Target{Name: "n", GroupKind: schema.GroupKind{Kind: "PersistentVolume"}}), "cluster-scoped", name)
		// A Namespace object is read as part of the namespace it names: the
		// Application's own, or one whose read grant lists it.
		nsObj := func(n string) Target { return Target{Name: n, GroupKind: schema.GroupKind{Kind: "Namespace"}} }
		require.NoError(t, CheckRead(ctx, nsObj("team-a")), name)
		require.NoError(t, CheckRead(ctx, nsObj("shared")), name)
		require.ErrorContains(t, CheckRead(ctx, nsObj("vela-system")), "definition.oam.dev/readable-from", name)
		require.ErrorContains(t, CheckRead(ctx, Target{GroupKind: schema.GroupKind{Kind: "Namespace"}, List: true}), "cluster-scoped", name)
		require.ErrorContains(t, CheckRead(ctx, Target{Cluster: "edge", Namespace: "team-a", Name: "x", GroupKind: configMap, Namespaced: true}), "hub cluster", name)
		require.ErrorContains(t, CheckRead(ctx, get("", configMap)), "name the namespace", name)
	}
	require.ErrorContains(t, CheckRead(context.Background(), get("team-a", configMap)), "no Application namespace", "unscoped")

	t.Run("legacy", func(t *testing.T) {
		require.ErrorContains(t, CheckRead(tenant, get("vela-system", secret)), "--legacy-cross-namespace-reads=audit or on")
		withMode(t, &LegacyCrossNamespaceReads, legacy.Audit)
		require.NoError(t, CheckRead(tenant, get("vela-system", secret)))
		require.ErrorContains(t, CheckWrite(tenant, get("vela-system", configMap)), "--legacy-cross-namespace-writes", "flags are separate")
	})
}

func TestCheckWrite(t *testing.T) {
	withGrants(t, nsWith("shared", map[string]string{AnnotationWritableFrom: "*"}), nsWith("vela-system", nil))
	tenant := WithDefinition(WithAppNamespace(context.Background(), "team-a"), DefinitionRef{Kind: "WorkflowStepDefinition", Name: "s", Namespace: "team-a"})
	platform := WithDefinition(WithAppNamespace(context.Background(), "team-a"), DefinitionRef{Kind: "WorkflowStepDefinition", Name: "s", Namespace: "vela-system"})
	put := func(ns string, gk schema.GroupKind) Target {
		return Target{Namespace: ns, Name: "x", GroupKind: gk, Namespaced: true}
	}
	require.NoError(t, CheckWrite(platform, put("vela-system", schema.GroupKind{Kind: "ResourceQuota"})), "platform tier is not confined here")
	require.NoError(t, CheckWrite(platform, Target{Cluster: "edge", Name: "x", GroupKind: role}))
	require.NoError(t, CheckWrite(tenant, put("team-a", role)), "own namespace")
	require.NoError(t, CheckWrite(tenant, put("shared", configMap)))
	require.ErrorContains(t, CheckWrite(tenant, put("shared", role)), "never granted")
	require.ErrorContains(t, CheckWrite(tenant, put("vela-system", schema.GroupKind{Kind: "ResourceQuota"})), "never granted")
	require.ErrorContains(t, CheckWrite(tenant, put("vela-system", configMap)), "writable-from")
	require.ErrorContains(t, CheckWrite(tenant, Target{Name: "x", GroupKind: schema.GroupKind{Group: "rbac.authorization.k8s.io", Kind: "ClusterRoleBinding"}}), "cluster-scoped")
	require.ErrorContains(t, CheckWrite(tenant, Target{Cluster: "edge", Namespace: "team-a", Name: "x", GroupKind: configMap, Namespaced: true}), "hub cluster")
	require.ErrorContains(t, CheckWrite(tenant, Target{Name: "team-a", GroupKind: schema.GroupKind{Kind: "Namespace"}}), "cluster-scoped", "a Namespace is written as the cluster-scoped object it is")
	require.Error(t, CheckWrite(WithAppNamespace(context.Background(), "team-a"), put("vela-system", configMap)), "no definition recorded is tenant")

	p := Provenance{Definition: DefinitionRef{Kind: "ComponentDefinition", Name: "c", Namespace: "team-a"}, Tier: TierTenant}
	require.Error(t, CheckWriteFor(context.Background(), "team-a", p, put("vela-system", configMap)))
	require.NoError(t, CheckWriteFor(context.Background(), "team-a", p, put("team-a", configMap)))
	require.NoError(t, CheckWriteFor(context.Background(), "team-a", Provenance{Tier: TierPlatform}, put("vela-system", configMap)))

	withMode(t, &LegacyCrossNamespaceWrites, legacy.On)
	require.NoError(t, CheckWrite(tenant, put("vela-system", configMap)))
}

func TestCheckUnscoped(t *testing.T) {
	scoped := With(context.Background(), Scope{AppNamespace: "team-a"})
	unscoped := context.Background()

	SetScopeRequired(false)
	require.NoError(t, CheckUnscoped(unscoped, Read, "ConfigMap a/b"), "outside vela-core an unscoped call is allowed")
	require.NoError(t, CheckUnscoped(unscoped, Write, "ConfigMap a/b"))

	SetScopeRequired(true)
	t.Cleanup(func() { SetScopeRequired(false) })
	require.NoError(t, CheckUnscoped(scoped, Read, "ConfigMap a/b"), "a scoped call is the caller's to confine")
	err := CheckUnscoped(unscoped, Read, "ConfigMap a/b")
	require.ErrorContains(t, err, "kube read of ConfigMap a/b outside an Application render is not allowed in vela-core")
	require.ErrorContains(t, err, "--legacy-cross-namespace-reads")
	require.ErrorContains(t, CheckUnscoped(unscoped, Write, "ConfigMap a/b"), "--legacy-cross-namespace-writes")

	withMode(t, &LegacyCrossNamespaceReads, legacy.Audit)
	require.NoError(t, CheckUnscoped(unscoped, Read, "ConfigMap a/b"), "the legacy reads flag keeps the old behaviour")
	require.Error(t, CheckUnscoped(unscoped, Write, "ConfigMap a/b"), "but not for writes")
	withMode(t, &LegacyCrossNamespaceWrites, legacy.On)
	require.NoError(t, CheckUnscoped(unscoped, Write, "ConfigMap a/b"))
}

func secretWith(ns, name string, ann map[string]string) *corev1.Secret {
	return &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, Annotations: ann},
		Data: map[string][]byte{"token": []byte("value")}}
}

func TestSecretGrants(t *testing.T) {
	withGrants(t,
		// a Namespace grant alone never covers Secrets
		nsWith("shared", map[string]string{AnnotationReadableFrom: "*"}),
		nsWith("vault", nil),
		secretWith("vault", "granted", map[string]string{AnnotationReadableFrom: "team-b, team-a"}),
		secretWith("vault", "other", map[string]string{AnnotationReadableFrom: "team-b"}),
		secretWith("vault", "star", map[string]string{AnnotationReadableFrom: "*"}),
		secretWith("vault", "plain", nil),
		secretWith("shared", "plain", nil),
	)
	tenant := WithDefinition(WithAppNamespace(context.Background(), "team-a"), DefinitionRef{Kind: "WorkflowStepDefinition", Name: "s", Namespace: "team-a"})
	platform := WithDefinition(WithAppNamespace(context.Background(), "team-a"), DefinitionRef{Kind: "SourceDefinition", Name: "s", Namespace: "vela-system"})
	get := func(ns, name string) Target {
		return Target{Namespace: ns, Name: name, GroupKind: secret, Namespaced: true}
	}

	for tier, ctx := range map[string]context.Context{"tenant": tenant, "platform": platform} {
		require.NoError(t, CheckRead(ctx, get("vault", "granted")), tier+": the Secret lists the Application's namespace")
		require.ErrorContains(t, CheckRead(ctx, get("vault", "other")),
			"the Secret does not exist or its definition.oam.dev/readable-from annotation does not list namespace team-a", tier)
		require.ErrorContains(t, CheckRead(ctx, get("vault", "star")), "does not list namespace team-a", tier+": no wildcard")
		require.ErrorContains(t, CheckRead(ctx, get("vault", "plain")), "annotate the Secret itself with definition.oam.dev/readable-from: team-a", tier)
		require.ErrorContains(t, CheckRead(ctx, get("shared", "plain")), "a Namespace grant never covers Secrets", tier+": the namespace grant alone")
		require.ErrorContains(t, CheckRead(ctx, get("vault", "missing")),
			"the Secret does not exist or its definition.oam.dev/readable-from annotation does not list namespace team-a", tier+": fail closed")
		require.ErrorContains(t, CheckRead(ctx, Target{Namespace: "vault", GroupKind: secret, Namespaced: true, List: true}),
			"never granted across namespaces", tier+": a list")
		require.ErrorContains(t, CheckRead(ctx, Target{Cluster: "edge", Namespace: "vault", Name: "granted", GroupKind: secret, Namespaced: true}),
			"hub cluster", tier)
		require.ErrorContains(t, CheckWrite(tenant, get("vault", "granted")), "never granted", "a read grant is not a write grant")
	}
}

// A refusal does not tell a missing Secret from one that does not list the namespace, so it
// cannot be used to learn which Secrets exist in a namespace that never granted anything.
func TestSecretGrantRefusalIsTheSameMissingOrUnlisted(t *testing.T) {
	g := grantsFor(secretWith("vault", "other", map[string]string{AnnotationReadableFrom: "team-b"}))
	ctx := context.Background()
	missing := g.SecretAllowed(ctx, "team-a", "vault", "missing")
	unlisted := g.SecretAllowed(ctx, "team-a", "vault", "other")
	require.Error(t, missing)
	require.Error(t, unlisted)
	require.Equal(t, unlisted.Error(), missing.Error())
	require.Equal(t, "the Secret does not exist or its definition.oam.dev/readable-from annotation does not list namespace team-a", missing.Error())
}

func TestSecretGrantsAreCachedForTTL(t *testing.T) {
	s := secretWith("vault", "x", map[string]string{AnnotationReadableFrom: "team-a"})
	scheme := runtime.NewScheme()
	_ = corev1.AddToScheme(scheme)
	cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(nsWith("vault", nil), s).Build()
	g := NewGrants(func() client.Reader { return cli }, time.Minute)
	now := time.Now()
	g.now = func() time.Time { return now }
	ctx := context.Background()
	require.NoError(t, g.SecretAllowed(ctx, "team-a", "vault", "x"))

	s.Annotations = nil
	require.NoError(t, cli.Update(ctx, s))
	require.NoError(t, g.SecretAllowed(ctx, "team-a", "vault", "x"), "cached")
	now = now.Add(2 * time.Minute)
	require.Error(t, g.SecretAllowed(ctx, "team-a", "vault", "x"), "a revocation applies after the TTL")
}

// --legacy-cross-namespace-reads lifts the Secret rule, per-Secret grant
// included, as it lifts every read rule.
func TestSecretGrantsLegacyReads(t *testing.T) {
	withGrants(t, nsWith("vault", nil), secretWith("vault", "plain", nil))
	tenant := WithDefinition(WithAppNamespace(context.Background(), "team-a"), DefinitionRef{Kind: "WorkflowStepDefinition", Name: "s", Namespace: "team-a"})
	get := Target{Namespace: "vault", Name: "plain", GroupKind: secret, Namespaced: true}
	require.ErrorContains(t, CheckRead(tenant, get), "--legacy-cross-namespace-reads=audit or on")
	withMode(t, &LegacyCrossNamespaceReads, legacy.Audit)
	require.NoError(t, CheckRead(tenant, get), "an ungranted Secret")
	require.NoError(t, CheckRead(tenant, Target{Namespace: "vault", GroupKind: secret, Namespaced: true, List: true}), "a list of Secrets")
}

// Cluster-scoped access has its own legacy switch, apart from cross-namespace access: lifting
// one never lifts the other.
func TestClusterScopedAccessHasItsOwnLegacyFlag(t *testing.T) {
	withGrants(t, nsWith("vela-system", nil))
	tenant := WithDefinition(WithAppNamespace(context.Background(), "team-a"), DefinitionRef{Kind: "WorkflowStepDefinition", Name: "s", Namespace: "team-a"})
	pv := Target{Name: "pv", GroupKind: schema.GroupKind{Kind: "PersistentVolume"}}
	crb := Target{Name: "x", GroupKind: schema.GroupKind{Group: "rbac.authorization.k8s.io", Kind: "ClusterRoleBinding"}}
	other := Target{Namespace: "vela-system", Name: "x", GroupKind: configMap, Namespaced: true}

	require.ErrorContains(t, CheckRead(tenant, pv), "--legacy-cluster-scoped-reads=audit or on")
	require.ErrorContains(t, CheckWrite(tenant, crb), "--legacy-cluster-scoped-writes=audit or on")

	t.Run("cross-namespace lifted", func(t *testing.T) {
		withMode(t, &LegacyCrossNamespaceReads, legacy.On)
		withMode(t, &LegacyCrossNamespaceWrites, legacy.On)
		require.NoError(t, CheckRead(tenant, other))
		require.NoError(t, CheckWrite(tenant, other))
		require.Error(t, CheckRead(tenant, pv), "cluster-scoped reads stay refused")
		require.Error(t, CheckWrite(tenant, crb), "cluster-scoped writes stay refused")
	})
	t.Run("cluster-scoped lifted", func(t *testing.T) {
		withMode(t, &LegacyClusterScopedReads, legacy.Audit)
		withMode(t, &LegacyClusterScopedWrites, legacy.Audit)
		require.NoError(t, CheckRead(tenant, pv))
		require.NoError(t, CheckWrite(tenant, crb))
		require.Error(t, CheckRead(tenant, other), "cross-namespace reads stay refused")
		require.Error(t, CheckWrite(tenant, other), "cross-namespace writes stay refused")
	})
}

// On a managed cluster, the namespaces the Application's topology places into there are the
// Application's own: reads and tenant writes in them are allowed, Secrets included. Anything
// else on that cluster stays refused, and grants, read on the hub, never apply there.
func TestPlacementNamespacesAreOwnOnTheirCluster(t *testing.T) {
	withGrants(t, nsWith("shared", map[string]string{AnnotationReadableFrom: "team-a", AnnotationWritableFrom: "team-a"}))
	base := WithPlacements(WithAppNamespace(context.Background(), "team-a"), map[string][]string{"spoke-1": {"service-x"}})
	tenant := WithDefinition(base, DefinitionRef{Kind: "WorkflowStepDefinition", Name: "s", Namespace: "team-a"})
	platform := WithDefinition(base, DefinitionRef{Kind: "SourceDefinition", Name: "s", Namespace: "vela-system"})
	on := func(cluster, ns string, gk schema.GroupKind) Target {
		return Target{Cluster: cluster, Namespace: ns, Name: "x", GroupKind: gk, Namespaced: true}
	}

	for name, ctx := range map[string]context.Context{"tenant": tenant, "platform": platform} {
		require.NoError(t, CheckRead(ctx, on("spoke-1", "service-x", configMap)), name)
		require.NoError(t, CheckRead(ctx, on("spoke-1", "service-x", secret)), name, "a Secret in a placement namespace is the Application's own")
		require.NoError(t, CheckRead(ctx, Target{Cluster: "spoke-1", Namespace: "service-x", GroupKind: configMap, Namespaced: true, List: true}), name)
		require.ErrorContains(t, CheckRead(ctx, on("spoke-1", "service-y", configMap)), "spoke-1", name, "another namespace on that cluster")
		require.ErrorContains(t, CheckRead(ctx, on("spoke-1", "shared", configMap)), "spoke-1", name, "hub grants do not apply on a spoke")
		require.Error(t, CheckRead(ctx, on("spoke-2", "service-x", configMap)), name, "the same namespace on another cluster")
		require.Error(t, CheckRead(ctx, Target{Cluster: "spoke-1", GroupKind: configMap, Namespaced: true, List: true}), name, "every namespace")
		require.ErrorContains(t, CheckRead(ctx, Target{Cluster: "spoke-1", Name: "pv", GroupKind: schema.GroupKind{Kind: "PersistentVolume"}}),
			"--legacy-cluster-scoped-reads", name, "cluster-scoped on a spoke is refused under the cluster-scoped flag")
	}
	require.NoError(t, CheckWrite(tenant, on("spoke-1", "service-x", configMap)), "a tenant step writes its placement namespace")
	require.Error(t, CheckWrite(tenant, on("spoke-1", "service-y", configMap)))
	require.Error(t, CheckRead(WithAppNamespace(context.Background(), "team-a"), on("spoke-1", "service-x", configMap)),
		"without recorded placements a spoke is refused, as before")
}

// A type the client cannot map is marked Unmapped, and a refusal of it says the scope is
// unknown rather than calling it cluster-scoped.
func TestUnmappedTargets(t *testing.T) {
	mapper := meta.NewDefaultRESTMapper(nil)
	mapper.Add(schema.GroupVersionKind{Version: "v1", Kind: "ConfigMap"}, meta.RESTScopeNamespace)
	scheme := runtime.NewScheme()
	_ = corev1.AddToScheme(scheme)
	cli := fake.NewClientBuilder().WithScheme(scheme).WithRESTMapper(mapper).Build()
	obj := func(kind, ns string) *unstructured.Unstructured {
		u := &unstructured.Unstructured{}
		u.SetAPIVersion("example.com/v1")
		if kind == "ConfigMap" {
			u.SetAPIVersion("v1")
		}
		u.SetKind(kind)
		u.SetNamespace(ns)
		u.SetName("x")
		return u
	}

	mapped := TargetOf(cli, "", obj("ConfigMap", "team-a"))
	require.False(t, mapped.Unmapped)
	require.True(t, mapped.Namespaced)
	unmapped := TargetOf(cli, "", obj("Widget", "team-a"))
	require.True(t, unmapped.Unmapped)
	require.True(t, unmapped.Namespaced, "named namespace, so the namespace rule applies")
	require.True(t, TargetOf(nil, "", obj("ConfigMap", "team-a")).Unmapped, "no client to ask")

	withGrants(t)
	tenant := WithDefinition(WithAppNamespace(context.Background(), "team-a"), DefinitionRef{Kind: "SourceDefinition", Name: "s", Namespace: "team-a"})
	list := ListTargetOf(cli, "", obj("Widget", ""), "")
	require.True(t, list.Unmapped)
	err := CheckRead(tenant, list)
	require.ErrorContains(t, err, "SourceDefinition s (namespace team-a) may not read list Widget.example.com in every namespace: cannot tell whether Widget.example.com is namespaced")
	require.NotContains(t, err.Error(), "cluster-scoped objects")
}

// A refusal about a Namespace object names it once, as the cluster-scoped object it is.
func TestNamespaceRefusalNamesItOnce(t *testing.T) {
	withGrants(t, nsWith("vela-system", nil))
	tenant := WithDefinition(WithAppNamespace(context.Background(), "team-a"), DefinitionRef{Kind: "SourceDefinition", Name: "s", Namespace: "team-a"})
	nsObj := Target{Name: "vela-system", GroupKind: schema.GroupKind{Kind: "Namespace"}}
	err := CheckRead(tenant, nsObj)
	require.ErrorContains(t, err, "may not read Namespace vela-system: ")
	require.NotContains(t, err.Error(), "vela-system/vela-system")
	require.ErrorContains(t, CheckWrite(tenant, nsObj), "may not write Namespace vela-system: ")
}

// WithReader names the reader in a refusal, and never scopes a context that
// had no scope: that would confine reads the caller left unconfined.
func TestWithReader(t *testing.T) {
	src := DefinitionRef{Kind: "SourceDefinition", Name: "vela-addon"}
	bare := context.Background()
	_, ok := From(WithReader(bare, src))
	require.False(t, ok, "no scope is created")

	ctx := WithDefinition(WithAppNamespace(bare, "team-a"),
		DefinitionRef{Kind: "ComponentDefinition", Name: "web", Namespace: "vela-system"})
	ctx = WithReader(ctx, src)
	s, ok := From(ctx)
	require.True(t, ok)
	require.Equal(t, TierPlatform, s.Tier, "the tier stays the consumer's")
	cli := fake.NewClientBuilder().WithObjects(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "kube-system"}}).Build()
	reason, _, _ := refusalReason(ctx, NewGrants(func() client.Reader { return cli }, 0), Read,
		Target{Namespace: "kube-system", Name: "x", GroupKind: configMap, Namespaced: true})
	require.True(t, strings.HasPrefix(reason, "SourceDefinition vela-addon, resolved for ComponentDefinition web (namespace vela-system), for an Application in team-a may not read ConfigMap kube-system/x"), reason)
}

// The system definition namespace and kube-* namespaces on a managed cluster are an
// Application's own only when they are its namespace on the hub.
func TestPlacementSystemNamespacesStaySystem(t *testing.T) {
	withGrants(t)
	placements := map[string][]string{"spoke-1": {"service-x", "vela-system", "kube-system", "kube-public"}}
	on := func(ns string) Target {
		return Target{Cluster: "spoke-1", Namespace: ns, Name: "x", GroupKind: secret, Namespaced: true}
	}
	tenant := WithDefinition(WithPlacements(WithAppNamespace(context.Background(), "team-a"), placements),
		DefinitionRef{Kind: "WorkflowStepDefinition", Name: "s", Namespace: "team-a"})
	require.NoError(t, CheckRead(tenant, on("service-x")))
	require.NoError(t, CheckWrite(tenant, on("service-x")))
	for _, ns := range []string{"vela-system", "kube-system", "kube-public"} {
		require.ErrorContains(t, CheckRead(tenant, on(ns)), "spoke-1", ns)
		require.ErrorContains(t, CheckWrite(tenant, on(ns)), "spoke-1", ns)
	}

	system := WithDefinition(WithPlacements(WithAppNamespace(context.Background(), "vela-system"), placements),
		DefinitionRef{Kind: "WorkflowStepDefinition", Name: "s", Namespace: "vela-system"})
	require.NoError(t, CheckRead(system, on("vela-system")), "an Application in vela-system placed into vela-system")
}

// A refusal record in a context is set by a refused check made with it, and only then.
func TestRefusalRecord(t *testing.T) {
	withGrants(t)
	ctx, refused := WithRefusalRecord(WithAppNamespace(context.Background(), "team-a"))
	own := Target{Namespace: "team-a", Name: "x", GroupKind: configMap, Namespaced: true}
	require.NoError(t, CheckRead(ctx, own))
	require.False(t, refused.Load())
	require.Error(t, CheckRead(ctx, Target{Namespace: "vela-system", Name: "x", GroupKind: configMap, Namespaced: true}))
	require.True(t, refused.Load())
}

// An Application in the system definition namespace reads what it may already
// write: cluster-scoped objects, every namespace, other clusters. A tenant
// Application rendered by the same system definition stays confined.
func TestSystemApplicationReads(t *testing.T) {
	withGrants(t, nsWith("team-a", nil), nsWith("vela-system", nil))
	def := DefinitionRef{Kind: "WorkflowStepDefinition", Name: "annotate-namespaces", Namespace: "vela-system"}
	system := WithDefinition(WithAppNamespace(context.Background(), "vela-system"), def)
	tenant := WithDefinition(WithAppNamespace(context.Background(), "team-a"), def)
	listNamespaces := Target{GroupKind: schema.GroupKind{Kind: "Namespace"}, List: true}
	for _, target := range []Target{
		listNamespaces,
		{Name: "team-a", GroupKind: schema.GroupKind{Kind: "Namespace"}},
		{Name: "pv", GroupKind: schema.GroupKind{Kind: "PersistentVolume"}},
		{GroupKind: configMap, Namespaced: true, List: true},
		{Namespace: "team-a", Name: "x", GroupKind: secret, Namespaced: true},
		{Cluster: "edge", Namespace: "team-a", Name: "x", GroupKind: configMap, Namespaced: true},
	} {
		require.NoError(t, CheckRead(system, target), target.describe())
	}
	require.ErrorContains(t, CheckRead(tenant, listNamespaces), "cluster-scoped")
	require.ErrorContains(t, CheckRead(tenant, Target{Namespace: "vela-system", Name: "x", GroupKind: configMap, Namespaced: true}), "readable-from")
}

// fakeRules grants what its maps list.
type fakeRules struct {
	cross   map[string]bool // access/consumer/target
	cluster map[string]bool // access/app/kind
}

func (f fakeRules) CrossNamespace(_ context.Context, access Access, consumer, target Namespace, _ schema.GroupKind) bool {
	return f.cross[string(access)+"/"+consumer.Name+"/"+target.Name]
}

func (f fakeRules) ClusterScoped(_ context.Context, access Access, app Namespace, gk schema.GroupKind) bool {
	return f.cluster[string(access)+"/"+app.Name+"/"+gk.Kind]
}

func TestRuleGrants(t *testing.T) {
	withGrants(t, nsWith("team-a", nil), nsWith("ruled", nil), nsWith("plain", nil))
	DefaultGrants.Rules = fakeRules{
		cross:   map[string]bool{"read/team-a/ruled": true, "write/team-a/ruled": true},
		cluster: map[string]bool{"read/team-a/Namespace": true, "write/team-a/ClusterRole": true},
	}
	tenant := WithDefinition(WithAppNamespace(context.Background(), "team-a"), DefinitionRef{Kind: "WorkflowStepDefinition", Name: "s", Namespace: "team-a"})
	get := func(ns string, gk schema.GroupKind) Target {
		return Target{Namespace: ns, Name: "x", GroupKind: gk, Namespaced: true}
	}

	require.NoError(t, CheckRead(tenant, get("ruled", configMap)))
	require.NoError(t, CheckWrite(tenant, get("ruled", configMap)))
	require.ErrorContains(t, CheckRead(tenant, get("plain", configMap)), "namespace-access rule")
	require.ErrorContains(t, CheckRead(tenant, get("ruled", secret)), "never covers Secrets", "a rule never covers Secrets")
	require.ErrorContains(t, CheckWrite(tenant, get("ruled", role)), "never granted", "nor the built-in write exclusions")

	require.NoError(t, CheckRead(tenant, Target{GroupKind: schema.GroupKind{Kind: "Namespace"}, List: true}), "cluster-scoped read by rule")
	require.ErrorContains(t, CheckRead(tenant, Target{GroupKind: schema.GroupKind{Kind: "Namespace"}, List: true, Unmapped: true}),
		"cannot tell whether", "a rule names cluster-scoped kinds: one the cluster cannot place is not one")
	err := CheckRead(tenant, Target{Name: "pv", GroupKind: schema.GroupKind{Kind: "PersistentVolume"}})
	require.ErrorContains(t, err, "cluster-scoped-access rule")
	require.ErrorContains(t, err, RestartAfterGrant)
	require.Error(t, CheckWrite(tenant, Target{Name: "x", GroupKind: schema.GroupKind{Group: "rbac.authorization.k8s.io", Kind: "ClusterRole"}}),
		"a tenant definition's cluster-scoped write is not lifted here; dispatch decides the Application's")
}

func TestIsolatedNamespace(t *testing.T) {
	locked := map[string]string{AnnotationIsolated: "true", AnnotationReadableFrom: "*", AnnotationWritableFrom: "*"}
	shared := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "s", Namespace: "locked", Annotations: map[string]string{AnnotationReadableFrom: "team-a"}}}
	withGrants(t, nsWith("team-a", nil), nsWith("locked", locked), shared)
	DefaultGrants.Rules = fakeRules{cross: map[string]bool{"read/team-a/locked": true}}
	tenant := WithDefinition(WithAppNamespace(context.Background(), "team-a"), DefinitionRef{Kind: "WorkflowStepDefinition", Name: "s", Namespace: "team-a"})
	get := func(ns string, gk schema.GroupKind) Target {
		return Target{Namespace: ns, Name: "x", GroupKind: gk, Namespaced: true}
	}

	require.ErrorContains(t, CheckRead(tenant, get("locked", configMap)), "is isolated")
	require.ErrorContains(t, CheckWrite(tenant, get("locked", configMap)), "is isolated")
	require.ErrorContains(t, CheckRead(tenant, Target{Namespace: "locked", Name: "s", GroupKind: secret, Namespaced: true}), "is isolated")
	require.ErrorContains(t, CheckRead(tenant, Target{Name: "locked", GroupKind: schema.GroupKind{Kind: "Namespace"}}), "is isolated")

	withMode(t, &LegacyCrossNamespaceReads, legacy.On)
	withMode(t, &LegacyCrossNamespaceWrites, legacy.On)
	require.ErrorContains(t, CheckRead(tenant, get("locked", configMap)), "is isolated", "the legacy flags do not lift it")
	require.ErrorContains(t, CheckWrite(tenant, get("locked", configMap)), "is isolated")

	inside := WithDefinition(WithAppNamespace(context.Background(), "locked"), DefinitionRef{Kind: "WorkflowStepDefinition", Name: "s", Namespace: "locked"})
	require.NoError(t, CheckRead(inside, get("locked", configMap)), "its own Applications")
	require.NoError(t, CheckRead(inside, get("team-a", configMap)), "inbound only: with the flag on, it still reads out")
	system := WithAppNamespace(context.Background(), "vela-system")
	require.NoError(t, CheckRead(system, get("locked", configMap)), "vela-system Applications still reach it")
	require.NoError(t, CheckWriteFor(context.Background(), "vela-system",
		Provenance{Definition: DefinitionRef{Name: "t", Namespace: "team-a"}, Tier: TierTenant}, get("locked", configMap)),
		"vela-system Applications still reach it, through a tenant definition too, with the flag on")
}

// TestGrantsReadTheHub: a render for a component placed on a managed cluster
// carries that cluster in its context; grants, isolation and Secret grants
// are always read from the hub's objects.
func TestGrantsReadTheHub(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = corev1.AddToScheme(scheme)
	shared := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "s", Namespace: "open", Annotations: map[string]string{AnnotationReadableFrom: "team-a"}}}
	base := fake.NewClientBuilder().WithScheme(scheme).WithObjects(nsWith("open", map[string]string{AnnotationReadableFrom: "team-a"}), shared).Build()
	var clusters []string
	cli := interceptor.NewClient(base, interceptor.Funcs{Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
		cluster, _ := multicluster.ClusterFrom(ctx)
		clusters = append(clusters, cluster)
		return c.Get(ctx, key, obj, opts...)
	}})
	g := NewGrants(func() client.Reader { return cli }, time.Minute)
	ctx := multicluster.WithCluster(context.Background(), "spoke")
	require.NoError(t, g.Allowed(ctx, Read, "team-a", "open", configMap))
	require.NoError(t, g.SecretAllowed(ctx, "team-a", "open", "s"))
	require.NotEmpty(t, clusters)
	for _, c := range clusters {
		require.True(t, multicluster.IsLocal(c), "read on cluster %q", c)
	}
}

// TestSecretGrantNeedsTheNamespace: whether a namespace is isolated is read
// from its Namespace, so a Secret grant into a namespace that cannot be read
// is refused rather than taken as not isolated.
func TestSecretGrantNeedsTheNamespace(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = corev1.AddToScheme(scheme)
	shared := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "s", Namespace: "locked", Annotations: map[string]string{AnnotationReadableFrom: "team-a"}}}
	base := fake.NewClientBuilder().WithScheme(scheme).WithObjects(nsWith("locked", map[string]string{AnnotationIsolated: "true"}), shared).Build()
	cli := interceptor.NewClient(base, interceptor.Funcs{Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
		if _, ok := obj.(*corev1.Namespace); ok {
			return errors.New("apiserver unreachable")
		}
		return c.Get(ctx, key, obj, opts...)
	}})
	g := NewGrants(func() client.Reader { return cli }, time.Minute)
	require.ErrorContains(t, g.SecretAllowed(context.Background(), "team-a", "locked", "s"), "apiserver unreachable")
}

// TestLegacyFlagsNeedTheNamespace: the legacy cross-namespace flags never lift
// isolation, so with the Namespace unreadable a read or write into it is refused
// whatever the flags say, as for a Namespace that says it is isolated.
func TestLegacyFlagsNeedTheNamespace(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = corev1.AddToScheme(scheme)
	base := fake.NewClientBuilder().WithScheme(scheme).WithObjects(nsWith("locked", map[string]string{AnnotationIsolated: "true"})).Build()
	cli := interceptor.NewClient(base, interceptor.Funcs{Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
		if _, ok := obj.(*corev1.Namespace); ok {
			return errors.New("apiserver unreachable")
		}
		return c.Get(ctx, key, obj, opts...)
	}})
	prev := DefaultGrants
	DefaultGrants = NewGrants(func() client.Reader { return cli }, time.Minute)
	t.Cleanup(func() { DefaultGrants = prev })
	withMode(t, &LegacyCrossNamespaceReads, legacy.On)
	withMode(t, &LegacyCrossNamespaceWrites, legacy.On)
	tenant := WithDefinition(WithAppNamespace(context.Background(), "team-a"), DefinitionRef{Kind: "WorkflowStepDefinition", Name: "s", Namespace: "team-a"})
	target := Target{Namespace: "locked", Name: "x", GroupKind: configMap, Namespaced: true}

	require.ErrorContains(t, CheckRead(tenant, target), "apiserver unreachable")
	require.ErrorContains(t, CheckWrite(tenant, target), "apiserver unreachable")
}

// A namespace grant never covers Config CRs: reading another namespace's
// Configs is Config sharing, its own permission, through config.#ReadConfig.
func TestANamespaceGrantNeverCoversConfigs(t *testing.T) {
	withGrants(t, nsWith("shared", map[string]string{AnnotationReadableFrom: "*"}))
	tenant := WithDefinition(WithAppNamespace(context.Background(), "team-a"), DefinitionRef{Kind: "WorkflowStepDefinition", Name: "s", Namespace: "team-a"})
	config := schema.GroupKind{Group: "config.oam.dev", Kind: "Config"}

	require.NoError(t, CheckRead(tenant, Target{Namespace: "shared", Name: "cm", GroupKind: schema.GroupKind{Kind: "ConfigMap"}, Namespaced: true}),
		"the grant covers other kinds")
	require.ErrorContains(t, CheckRead(tenant, Target{Namespace: "shared", Name: "dns", GroupKind: config, Namespaced: true}),
		"Config.config.oam.dev is never granted across namespaces")
	require.ErrorContains(t, CheckRead(tenant, Target{Namespace: "shared", GroupKind: config, Namespaced: true, List: true}),
		"never granted across namespaces", "a list")
}

// Any app.oam.dev/isolated value but empty or false isolates, so a typo locks
// the namespace rather than leaving it open.
func TestIsolatedValue(t *testing.T) {
	for v, want := range map[string]bool{"": false, "false": false, "False": false, "0": false,
		"true": true, "True": true, "TRUE": true, "1": true, "yes": true} {
		require.Equal(t, want, IsolatedValue(v), v)
	}
}
