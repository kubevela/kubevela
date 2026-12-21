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

package accessrules

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kubevela/pkg/multicluster"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8sschema "k8s.io/apimachinery/pkg/runtime/schema"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/record"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	configv1alpha1 "github.com/oam-dev/kubevela/apis/config.oam.dev/v1alpha1"
	"github.com/oam-dev/kubevela/pkg/oam/renderscope"
)

func config(namespace, name, template, props string) *configv1alpha1.Config {
	return &configv1alpha1.Config{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
		Spec: configv1alpha1.ConfigSpec{
			TemplateRef: &configv1alpha1.ConfigTemplateReference{Name: template},
			Properties:  &runtime.RawExtension{Raw: []byte(props)},
		},
	}
}

func fakeClient(t *testing.T, objs ...client.Object) client.Client {
	t.Helper()
	scheme := runtime.NewScheme()
	require.NoError(t, clientgoscheme.AddToScheme(scheme))
	require.NoError(t, configv1alpha1.AddToScheme(scheme))
	return fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).Build()
}

const readNamespaces = `{"rules":[{"name":"ns","namespaces":{"names":["team-*"]},"read":["Namespace.v1"],"report":true}]}`

func TestStore(t *testing.T) {
	ctx := context.Background()
	good := config("vela-system", "good", TemplateClusterScopedAccess, readNamespaces)
	broken := config("vela-system", "broken", TemplateClusterScopedAccess, `{"rules":[{"name":"r","namespaces":{"names":["*"]},"read":["Namespace.v1"]}]}`)
	outside := config("team-a", "outside", TemplateClusterScopedAccess, `{"rules":[{"name":"r","namespaces":{"names":["team-a"]},"write":["ClusterRole.v1.rbac.authorization.k8s.io"]}]}`)
	otherTemplate := config("vela-system", "other", TemplateClusterScopedAccess, `{"rules":[{"name":"r","namespaces":{"names":["team-a"]},"write":["ClusterRole.v1.rbac.authorization.k8s.io"]}]}`)
	otherTemplate.Spec.TemplateRef.Namespace = "team-a"
	cli := fakeClient(t, good, broken, outside, otherTemplate)

	events := record.NewFakeRecorder(10)
	s := NewStore(func() client.Reader { return cli }, 10*time.Second, events)
	clock := time.Date(2027, 1, 15, 0, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return clock }
	teamA := renderscope.Namespace{Name: "team-a"}

	require.True(t, s.ClusterScoped(ctx, renderscope.Read, teamA, coreKind("Namespace")))
	require.False(t, s.ClusterScoped(ctx, renderscope.Write, teamA, clusterRole), "an admin template outside vela-system, or a same-named template elsewhere, grants nothing")
	require.Len(t, events.Events, 3, "a Warning for the broken Config and the one outside vela-system, then the reported use")
	for range 2 {
		e := <-events.Events
		require.True(t, strings.HasPrefix(e, "Warning AccessRuleIgnored"), e)
	}
	require.Contains(t, <-events.Events, "Normal AccessRuleUsed rule ns allowed read: cluster-scoped Namespace for team-a")

	t.Run("reports a use, at most once a minute, and counts each", func(t *testing.T) {
		before := testutil.ToFloat64(grantsTotal.WithLabelValues("vela-system/good", "ns", "read"))
		require.True(t, s.ClusterScoped(ctx, renderscope.Read, teamA, coreKind("Namespace")))
		require.Equal(t, before+1, testutil.ToFloat64(grantsTotal.WithLabelValues("vela-system/good", "ns", "read")))
		require.Empty(t, events.Events, "the first use was already recorded")
		clock = clock.Add(time.Minute)
		require.True(t, s.ClusterScoped(ctx, renderscope.Read, teamA, coreKind("Namespace")))
		require.Len(t, events.Events, 1)
		require.Contains(t, <-events.Events, "Normal AccessRuleUsed")
	})

	t.Run("a change applies after the TTL", func(t *testing.T) {
		require.NoError(t, cli.Delete(ctx, good))
		require.True(t, s.ClusterScoped(ctx, renderscope.Read, teamA, coreKind("Namespace")), "cached")
		clock = clock.Add(11 * time.Second)
		require.False(t, s.ClusterScoped(ctx, renderscope.Read, teamA, coreKind("Namespace")))
	})

	t.Run("an expired rule is reported once", func(t *testing.T) {
		require.NoError(t, cli.Create(ctx, config("vela-system", "old", TemplateClusterScopedAccess,
			`{"rules":[{"name":"old","namespaces":{"names":["team-a"]},"read":["Namespace.v1"],"expires":"2027-01-01"}]}`)))
		clock = clock.Add(11 * time.Second)
		require.False(t, s.ClusterScoped(ctx, renderscope.Read, teamA, coreKind("Namespace")))
		clock = clock.Add(11 * time.Second)
		require.False(t, s.ClusterScoped(ctx, renderscope.Read, teamA, coreKind("Namespace")))
		require.Len(t, events.Events, 1)
		require.Contains(t, <-events.Events, "rule old has expired")
	})

	t.Run("a changed Config is parsed again, an unchanged one is not", func(t *testing.T) {
		require.NoError(t, cli.Create(ctx, config("vela-system", "changing", TemplateClusterScopedAccess, readNamespaces)))
		clock = clock.Add(11 * time.Second)
		require.True(t, s.ClusterScoped(ctx, renderscope.Read, teamA, coreKind("Namespace")))
		<-events.Events // reported use
		clock = clock.Add(11 * time.Second)
		require.True(t, s.ClusterScoped(ctx, renderscope.Read, teamA, coreKind("Namespace")))
		require.Empty(t, events.Events, "the broken Config is not parsed, nor warned about, again")

		changed := &configv1alpha1.Config{}
		require.NoError(t, cli.Get(ctx, client.ObjectKey{Namespace: "vela-system", Name: "changing"}, changed))
		changed.Spec.Properties.Raw = []byte(`{"rules":[{"name":"ns","namespaces":{"names":["team-b"]},"read":["Namespace.v1"]}]}`)
		require.NoError(t, cli.Update(ctx, changed))
		clock = clock.Add(11 * time.Second)
		require.False(t, s.ClusterScoped(ctx, renderscope.Read, teamA, coreKind("Namespace")))
		require.True(t, s.ClusterScoped(ctx, renderscope.Read, renderscope.Namespace{Name: "team-b"}, coreKind("Namespace")))
	})

	t.Run("no store grants nothing", func(t *testing.T) {
		var none *Store
		require.Nil(t, none.Rules(ctx))
		require.False(t, none.ClusterScoped(ctx, renderscope.Read, teamA, coreKind("Namespace")))
		require.False(t, none.CrossNamespace(ctx, renderscope.Read, teamA, renderscope.Namespace{Name: "team-b"}, coreKind("ConfigMap")))
		require.False(t, none.RefObjects(ctx, teamA, coreKind("PersistentVolume")))
		require.False(t, none.ConfigRead(ctx, teamA, renderscope.Namespace{Name: "team-b"}, "dns", ""))
		require.Nil(t, none.ClusterScopedGained(ctx, teamA, renderscope.Namespace{Name: "team-b"}, nil))
	})
}

func coreKind(kind string) k8sschema.GroupKind { return k8sschema.GroupKind{Kind: kind} }

func TestStoreKeepsRulesWhenAListFails(t *testing.T) {
	ctx := context.Background()
	good := fakeClient(t, config("vela-system", "good", TemplateClusterScopedAccess, readNamespaces))
	failing := interceptor.NewClient(good.(client.WithWatch), interceptor.Funcs{
		List: func(context.Context, client.WithWatch, client.ObjectList, ...client.ListOption) error {
			return errors.New("apiserver unreachable")
		},
	})
	var mu sync.Mutex
	reader := client.Reader(good)
	s := NewStore(func() client.Reader { mu.Lock(); defer mu.Unlock(); return reader }, 10*time.Second, nil)
	clock := time.Date(2027, 1, 15, 0, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return clock }
	teamA := renderscope.Namespace{Name: "team-a"}

	require.True(t, s.ClusterScoped(ctx, renderscope.Read, teamA, coreKind("Namespace")))
	mu.Lock()
	reader = failing
	mu.Unlock()
	clock = clock.Add(11 * time.Second)
	require.True(t, s.ClusterScoped(ctx, renderscope.Read, teamA, coreKind("Namespace")), "the last rules stand")
	clock = clock.Add(maxStale)
	require.False(t, s.ClusterScoped(ctx, renderscope.Read, teamA, coreKind("Namespace")), "but not past maxStale")
	mu.Lock()
	reader = good
	mu.Unlock()
	clock = clock.Add(11 * time.Second)
	require.True(t, s.ClusterScoped(ctx, renderscope.Read, teamA, coreKind("Namespace")), "a list that works again restores them")

	none := NewStore(func() client.Reader { return nil }, time.Second, nil)
	require.False(t, none.ClusterScoped(ctx, renderscope.Read, teamA, coreKind("Namespace")), "no client, no rules")
}

func TestStoreIgnoresPropertiesFrom(t *testing.T) {
	ctx := context.Background()
	cfg := config("vela-system", "indirect", TemplateClusterScopedAccess, readNamespaces)
	cfg.Spec.PropertiesFrom = &configv1alpha1.PropertiesReference{SecretRef: configv1alpha1.SecretKeySelector{Name: "rules"}}
	events := record.NewFakeRecorder(5)
	s := NewStore(func() client.Reader { return fakeClient(t, cfg) }, time.Second, events)
	require.False(t, s.ClusterScoped(ctx, renderscope.Read, renderscope.Namespace{Name: "team-a"}, coreKind("Namespace")))
	require.Len(t, events.Events, 1)
	require.Contains(t, <-events.Events, "Warning AccessRuleIgnored takes its rules from spec.properties only")
}

// TestStoreThroughGrants runs namespace-access and namespace-sharing rules
// through renderscope.Grants with the real Store, as the controller wires
// them, so Namespace labels and annotations come from the API.
func TestStoreThroughGrants(t *testing.T) {
	ctx := context.Background()
	namespace := func(name string, labels, annotations map[string]string) *corev1.Namespace {
		return &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: name, Labels: labels, Annotations: annotations}}
	}
	cli := fakeClient(t,
		namespace("monitoring", nil, nil),
		namespace("team-a", map[string]string{"tenant": "true"}, nil),
		namespace("team-b", nil, nil),
		namespace("team-a-preview", nil, nil),
		namespace("locked", map[string]string{"tenant": "true"}, map[string]string{AnnotationIsolated: "true"}),
		config("vela-system", "platform", TemplateNamespaceAccess,
			`{"rules":[{"name":"monitoring","namespaces":{"matchLabels":{"tenant":"true"}},"readableFrom":{"namespaces":{"names":["monitoring"]}},"report":true}]}`),
		config("team-a", "sharing", TemplateNamespaceSharing,
			`{"readableBy":{"namespaces":{"names":["team-b"]}},"writableBy":{"namespaces":{"names":["team-a-preview"]}}}`),
	)
	events := record.NewFakeRecorder(10)
	store := NewStore(func() client.Reader { return cli }, 10*time.Second, events)
	g := renderscope.NewGrants(func() client.Reader { return cli }, time.Minute)
	g.Rules = store
	deployment := k8sschema.GroupKind{Group: "apps", Kind: "Deployment"}

	before := testutil.ToFloat64(grantsTotal.WithLabelValues("vela-system/platform", "monitoring", "read"))
	require.NoError(t, g.Allowed(ctx, renderscope.Read, "monitoring", "team-a", deployment), "a rule matching the target's labels")
	require.Equal(t, before+1, testutil.ToFloat64(grantsTotal.WithLabelValues("vela-system/platform", "monitoring", "read")))
	require.Contains(t, <-events.Events, "Normal AccessRuleUsed rule monitoring allowed read: Deployment.apps in team-a for monitoring")
	require.Error(t, g.Allowed(ctx, renderscope.Write, "monitoring", "team-a", deployment), "read does not grant write")
	require.Error(t, g.Allowed(ctx, renderscope.Read, "monitoring", "team-b", deployment), "team-b has no label")

	require.NoError(t, g.Allowed(ctx, renderscope.Read, "team-b", "team-a", deployment), "readableBy")
	require.NoError(t, g.Allowed(ctx, renderscope.Write, "team-a-preview", "team-a", deployment), "writableBy")
	require.Error(t, g.Allowed(ctx, renderscope.Read, "team-a", "team-b", deployment), "sharing opens its own namespace only")

	for _, tc := range []struct {
		access renderscope.Access
		gk     k8sschema.GroupKind
	}{
		{renderscope.Read, coreKind("Secret")},
		{renderscope.Read, renderscope.PodLogs},
		{renderscope.Write, coreKind("Secret")},
		{renderscope.Write, coreKind("ServiceAccount")},
		{renderscope.Write, k8sschema.GroupKind{Group: "rbac.authorization.k8s.io", Kind: "RoleBinding"}},
	} {
		consumer := "monitoring"
		if tc.access == renderscope.Write {
			consumer = "team-a-preview"
		}
		require.ErrorContains(t, g.Allowed(ctx, tc.access, consumer, "team-a", tc.gk), "never granted", "%s %s", tc.access, tc.gk)
	}

	require.ErrorContains(t, g.Allowed(ctx, renderscope.Read, "monitoring", "locked", deployment), "is isolated")
	err := g.Allowed(ctx, renderscope.Read, "vela-system", "locked", deployment)
	require.Error(t, err, "Allowed needs a grant; vela-system's own access is CheckRead's")
	require.NotContains(t, err.Error(), "is isolated", "isolation never refuses vela-system")
	require.Error(t, g.Allowed(ctx, renderscope.Read, "missing", "team-a", deployment), "a consumer Namespace that cannot be read gains nothing")
}

// TestStoreConcurrentUse is for go test -race: checks from many goroutines
// while the rules are listed again and a Config changes.
func TestStoreConcurrentUse(t *testing.T) {
	ctx := context.Background()
	cli := fakeClient(t,
		config("vela-system", "cluster", TemplateClusterScopedAccess, readNamespaces),
		config("vela-system", "objects", TemplateNamespaceAccess,
			`{"rules":[{"name":"r","namespaces":{"names":["team-a"]},"readableFrom":{"namespaces":{"names":["team-b"]}},"report":true}],
			  "configs":{"rules":[{"name":"c","namespaces":{"names":["team-a"]},"readableFrom":{"names":["team-b"]},"templates":["dns"],"report":true}]}}`))
	var mu sync.Mutex
	clock := time.Date(2027, 1, 15, 0, 0, 0, 0, time.UTC)
	s := NewStore(func() client.Reader { return cli }, 10*time.Second, record.NewFakeRecorder(10000))
	s.now = func() time.Time { mu.Lock(); defer mu.Unlock(); return clock }
	a, b := renderscope.Namespace{Name: "team-a"}, renderscope.Namespace{Name: "team-b"}

	var wg sync.WaitGroup
	for range 32 {
		wg.Go(func() {
			for range 50 {
				require.True(t, s.ClusterScoped(ctx, renderscope.Read, a, coreKind("Namespace")))
				require.True(t, s.CrossNamespace(ctx, renderscope.Read, b, a, coreKind("ConfigMap")))
				require.True(t, s.ConfigRead(ctx, b, a, "dns", ""))
				require.False(t, s.RefObjects(ctx, a, coreKind("PersistentVolume")))
				require.Nil(t, s.ClusterScopedGained(ctx, b, a, nil), "team-b holds the same rule")
			}
		})
	}
	wg.Go(func() {
		for i := range 20 {
			mu.Lock()
			clock = clock.Add(11 * time.Second)
			mu.Unlock()
			cfg := &configv1alpha1.Config{}
			if err := cli.Get(ctx, client.ObjectKey{Namespace: "vela-system", Name: "cluster"}, cfg); err == nil {
				cfg.Labels = map[string]string{"i": strings.Repeat("x", i+1)}
				_ = cli.Update(ctx, cfg)
			}
		}
	})
	wg.Wait()
}

// TestStoreReadsTheHub: a check made while dispatching to a managed cluster
// carries that cluster in its context, and the client follows it; rules are
// always the hub's.
func TestStoreReadsTheHub(t *testing.T) {
	var clusters []string
	cli := interceptor.NewClient(fakeClient(t, config("vela-system", "good", TemplateClusterScopedAccess, readNamespaces)).(client.WithWatch),
		interceptor.Funcs{List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			cluster, _ := multicluster.ClusterFrom(ctx)
			clusters = append(clusters, cluster)
			return c.List(ctx, list, opts...)
		}})
	s := NewStore(func() client.Reader { return cli }, time.Second, nil)
	ctx := multicluster.WithCluster(context.Background(), "spoke")
	require.True(t, s.ClusterScoped(ctx, renderscope.Read, renderscope.Namespace{Name: "team-a"}, coreKind("Namespace")))
	require.Len(t, clusters, 1)
	require.True(t, multicluster.IsLocal(clusters[0]), "listed on cluster %q", clusters[0])
}

// TestBrokenLimitClosesSharing: a namespace-access Config that does not parse
// grants nothing, and since it may have limited sharing, sharing is off until
// it is fixed.
func TestBrokenLimitClosesSharing(t *testing.T) {
	ctx := context.Background()
	sharing := config("team-a", "sharing", TemplateNamespaceSharing,
		`{"readableBy":{"namespaces":{"names":["team-b"]}},"configs":[{"namespaces":{"names":["team-b"]},"templates":["dns"]}]}`)
	a, b := renderscope.Namespace{Name: "team-a"}, renderscope.Namespace{Name: "team-b"}
	cm := coreKind("ConfigMap")

	for name, broken := range map[string]*configv1alpha1.Config{
		"does not parse": config("vela-system", "limits", TemplateNamespaceAccess, `{"sharing":{"enabled":false},"typo":1}`),
		"propertiesFrom": func() *configv1alpha1.Config {
			c := config("vela-system", "limits", TemplateNamespaceAccess, `{"sharing":{"enabled":false}}`)
			c.Spec.PropertiesFrom = &configv1alpha1.PropertiesReference{SecretRef: configv1alpha1.SecretKeySelector{Name: "x"}}
			return c
		}(),
	} {
		t.Run(name, func(t *testing.T) {
			events := record.NewFakeRecorder(5)
			s := NewStore(func() client.Reader { return fakeClient(t, sharing, broken) }, time.Second, events)
			require.False(t, s.CrossNamespace(ctx, renderscope.Read, b, a, cm))
			require.False(t, s.ConfigRead(ctx, b, a, "dns", ""))
			require.Contains(t, <-events.Events, "namespace-sharing is off until it is fixed")
		})
	}
	t.Run("a namespace-access Config outside vela-system leaves sharing alone", func(t *testing.T) {
		misplaced := config("team-x", "limits", TemplateNamespaceAccess, `{"sharing":{"enabled":false}}`)
		s := NewStore(func() client.Reader { return fakeClient(t, sharing, misplaced) }, time.Second, nil)
		require.True(t, s.CrossNamespace(ctx, renderscope.Read, b, a, cm), "only vela-system's Configs are rules, limits included")
		require.True(t, s.ConfigRead(ctx, b, a, "dns", ""))
	})
	t.Run("a broken cluster-scoped-access Config leaves sharing alone", func(t *testing.T) {
		broken := config("vela-system", "cs", TemplateClusterScopedAccess, `{"typo":1}`)
		s := NewStore(func() client.Reader { return fakeClient(t, sharing, broken) }, time.Second, nil)
		require.True(t, s.CrossNamespace(ctx, renderscope.Read, b, a, cm))
	})
}

func TestExpiryWarnedAgainAfterAnExtension(t *testing.T) {
	ctx := context.Background()
	cli := fakeClient(t, config("vela-system", "c", TemplateClusterScopedAccess,
		`{"rules":[{"name":"r","namespaces":{"names":["team-a"]},"read":["Namespace.v1"],"expires":"2027-01-01"}]}`))
	events := record.NewFakeRecorder(10)
	s := NewStore(func() client.Reader { return cli }, 10*time.Second, events)
	clock := time.Date(2027, 1, 15, 0, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return clock }
	teamA := renderscope.Namespace{Name: "team-a"}
	set := func(expires string) {
		cfg := &configv1alpha1.Config{}
		require.NoError(t, cli.Get(ctx, client.ObjectKey{Namespace: "vela-system", Name: "c"}, cfg))
		cfg.Spec.Properties.Raw = []byte(`{"rules":[{"name":"r","namespaces":{"names":["team-a"]},"read":["Namespace.v1"],"expires":"` + expires + `"}]}`)
		require.NoError(t, cli.Update(ctx, cfg))
		clock = clock.Add(11 * time.Second)
	}

	require.False(t, s.ClusterScoped(ctx, renderscope.Read, teamA, coreKind("Namespace")))
	require.Contains(t, <-events.Events, "rule r has expired")
	set("2027-02-01")
	require.True(t, s.ClusterScoped(ctx, renderscope.Read, teamA, coreKind("Namespace")))
	clock = time.Date(2027, 2, 2, 0, 0, 0, 0, time.UTC)
	require.False(t, s.ClusterScoped(ctx, renderscope.Read, teamA, coreKind("Namespace")))
	require.Len(t, events.Events, 1, "warned again once the extension runs out")
	require.Contains(t, <-events.Events, "rule r has expired")
}

// TestReportedUsesArePruned: a use reported long enough ago is due again, so
// the record of it is dropped when the rules are listed again.
func TestReportedUsesArePruned(t *testing.T) {
	s := NewStore(func() client.Reader { return fakeClient(t) }, time.Second, nil)
	clock := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return clock }
	s.used(context.Background(), &Source{Config: "vela-system/c", Rule: "r", Report: true}, "read", "x")
	require.Len(t, s.reported, 1)
	clock = clock.Add(reportEvery)
	s.Rules(context.Background())
	require.Empty(t, s.reported)
}

// While the Configs cannot be listed, the store lists at most once a TTL,
// with rules or without, so an outage is not met with a list per check.
func TestStoreListsOnceATTLWhileListsFail(t *testing.T) {
	ctx := context.Background()
	var lists int
	failing := interceptor.NewClient(fakeClient(t).(client.WithWatch), interceptor.Funcs{
		List: func(context.Context, client.WithWatch, client.ObjectList, ...client.ListOption) error {
			lists++
			return errors.New("apiserver unreachable")
		},
	})
	s := NewStore(func() client.Reader { return failing }, 10*time.Second, nil)
	clock := time.Date(2027, 1, 15, 0, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return clock }
	teamA := renderscope.Namespace{Name: "team-a"}

	for i := 0; i < 3; i++ {
		require.False(t, s.ClusterScoped(ctx, renderscope.Read, teamA, coreKind("Namespace")))
	}
	require.Equal(t, 1, lists)
	clock = clock.Add(11 * time.Second)
	s.ClusterScoped(ctx, renderscope.Read, teamA, coreKind("Namespace"))
	require.Equal(t, 2, lists)
}
