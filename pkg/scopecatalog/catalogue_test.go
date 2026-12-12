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

package scopecatalog

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

var (
	widget  = schema.GroupKind{Group: "example.com", Kind: "Widget"}
	gadget  = schema.GroupKind{Group: "example.com", Kind: "Gadget"}
	missing = schema.GroupKind{Group: "example.com", Kind: "Missing"}
)

// fakeDiscovery returns kinds per cluster and counts the calls.
type fakeDiscovery struct {
	mu    sync.Mutex
	kinds map[string]map[schema.GroupKind]Entry
	err   error
	calls map[string]int
}

func (f *fakeDiscovery) discover(_ context.Context, cluster string) (map[schema.GroupKind]Entry, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.calls == nil {
		f.calls = map[string]int{}
	}
	f.calls[cluster]++
	if f.err != nil {
		return nil, f.err
	}
	return maps.Clone(f.kinds[cluster]), nil
}

func (f *fakeDiscovery) set(cluster string, gk schema.GroupKind, e Entry) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.kinds == nil {
		f.kinds = map[string]map[schema.GroupKind]Entry{}
	}
	if f.kinds[cluster] == nil {
		f.kinds[cluster] = map[schema.GroupKind]Entry{}
	}
	f.kinds[cluster][gk] = e
}

func (f *fakeDiscovery) count(cluster string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[cluster]
}

type clock struct{ t time.Time }

func (c *clock) now() time.Time          { return c.t }
func (c *clock) advance(d time.Duration) { c.t = c.t.Add(d) }
func newClock() *clock                   { return &clock{t: time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)} }
func newStore(d *fakeDiscovery, w client.Client, c *clock) *Store {
	s := NewStore(d.discover, w, "vela-system")
	s.now = c.now
	return s
}

func TestBuiltInKindsAreKnownWithoutDiscovery(t *testing.T) {
	d := &fakeDiscovery{err: errors.New("unreachable")}
	s := newStore(d, nil, newClock())
	ctx := context.Background()

	for gk, namespaced := range map[schema.GroupKind]bool{
		{Kind: "Namespace"}: false,
		{Kind: "Node"}:      false,
		{Group: "rbac.authorization.k8s.io", Kind: "ClusterRoleBinding"}:  false,
		{Group: "apiextensions.k8s.io", Kind: "CustomResourceDefinition"}: false,
		{Kind: "ConfigMap"}:                                       true,
		{Group: "apps", Kind: "Deployment"}:                       true,
		{Group: "rbac.authorization.k8s.io", Kind: "RoleBinding"}: true,
	} {
		got, known := s.Lookup(ctx, "local", gk)
		require.True(t, known, gk.String())
		require.Equal(t, namespaced, got, gk.String())
	}
	require.Zero(t, d.count("local"), "built-in kinds need no discovery")
}

func TestLookupDiscoversEachClusterSeparately(t *testing.T) {
	d := &fakeDiscovery{}
	d.set("local", widget, Entry{Namespaced: true})
	d.set("east", widget, Entry{Namespaced: false})
	s := newStore(d, nil, newClock())
	ctx := context.Background()

	ns, known := s.Lookup(ctx, "local", widget)
	require.True(t, known)
	require.True(t, ns)
	ns, known = s.Lookup(ctx, "east", widget)
	require.True(t, known)
	require.False(t, ns, "the same kind can have another scope on another cluster")

	_, known = s.Lookup(ctx, "", widget)
	require.True(t, known, "an empty cluster is the hub")
	require.Equal(t, 1, d.count("local"), "the hub is discovered once")
}

func TestAMissRefreshesAtMostOncePerMissInterval(t *testing.T) {
	d := &fakeDiscovery{}
	d.set("east", widget, Entry{Namespaced: true})
	c := newClock()
	s := newStore(d, nil, c)
	ctx := context.Background()

	s.Lookup(ctx, "east", widget)
	require.Equal(t, 1, d.count("east"))

	_, known := s.Lookup(ctx, "east", missing)
	require.False(t, known)
	require.Equal(t, 2, d.count("east"), "a miss refreshes")
	s.Lookup(ctx, "east", missing)
	require.Equal(t, 2, d.count("east"), "a second miss within the interval does not")

	c.advance(s.MissInterval + time.Second)
	d.set("east", missing, Entry{Namespaced: false})
	ns, known := s.Lookup(ctx, "east", missing)
	require.True(t, known, "a kind installed since is found after the interval")
	require.False(t, ns)
}

func TestEntriesRefreshAfterInterval(t *testing.T) {
	d := &fakeDiscovery{}
	d.set("east", widget, Entry{Namespaced: true, CRDUID: "a"})
	c := newClock()
	s := newStore(d, nil, c)
	ctx := context.Background()
	s.Lookup(ctx, "east", widget)

	// deleted and recreated with the other scope
	d.set("east", widget, Entry{Namespaced: false, CRDUID: "b"})
	ns, _ := s.Lookup(ctx, "east", widget)
	require.True(t, ns, "within the interval the cached scope holds")

	c.advance(s.Interval + time.Second)
	ns, known := s.Lookup(ctx, "east", widget)
	require.True(t, known)
	require.False(t, ns, "a CRD recreated with another scope is picked up on refresh")
}

func TestARemovedKindIsKeptUntilItsCRDChanges(t *testing.T) {
	d := &fakeDiscovery{}
	d.set("east", widget, Entry{Namespaced: true, CRDUID: "a"})
	d.set("east", gadget, Entry{Namespaced: false, CRDUID: "g"})
	c := newClock()
	s := newStore(d, nil, c)
	ctx := context.Background()
	s.Lookup(ctx, "east", widget)

	d.mu.Lock()
	delete(d.kinds["east"], gadget)
	d.mu.Unlock()
	c.advance(s.Interval + time.Second)
	ns, known := s.Lookup(ctx, "east", gadget)
	require.True(t, known, "a CRD's scope cannot change without a new uid, so a kind seen once stays known")
	require.False(t, ns)
}

func TestFailedDiscoveryKeepsWhatWasKnown(t *testing.T) {
	d := &fakeDiscovery{}
	d.set("east", widget, Entry{Namespaced: true})
	c := newClock()
	s := newStore(d, nil, c)
	ctx := context.Background()
	s.Lookup(ctx, "east", widget)

	d.mu.Lock()
	d.err = errors.New("cluster unreachable")
	d.mu.Unlock()
	c.advance(s.Interval + time.Second)
	ns, known := s.Lookup(ctx, "east", widget)
	require.True(t, known)
	require.True(t, ns)
	_, known = s.Lookup(ctx, "east", missing)
	require.False(t, known, "an unknown kind stays unknown: the caller decides, and dispatch fails closed")
}

func TestRefreshWritesOneConfigMapPerCluster(t *testing.T) {
	d := &fakeDiscovery{}
	d.set("local", widget, Entry{Namespaced: true, CRDUID: "w"})
	d.set("east", gadget, Entry{Namespaced: false})
	w := fake.NewClientBuilder().Build()
	s := newStore(d, w, newClock())
	ctx := context.Background()

	require.NoError(t, s.Refresh(ctx, "local"))
	require.NoError(t, s.Refresh(ctx, "east"))

	cm := &corev1.ConfigMap{}
	require.NoError(t, w.Get(ctx, client.ObjectKey{Namespace: "vela-system", Name: ConfigMapName("local")}, cm))
	require.Equal(t, "true", cm.Labels[LabelCatalogue])
	require.Equal(t, "local", cm.Data[KeyCluster])
	var kinds map[string]Entry
	require.NoError(t, json.Unmarshal([]byte(cm.Data[KeyKinds]), &kinds))
	require.Equal(t, Entry{Namespaced: true, CRDUID: "w"}, kinds["Widget.example.com"])

	require.NoError(t, w.Get(ctx, client.ObjectKey{Namespace: "vela-system", Name: ConfigMapName("east")}, cm))
	kinds = nil
	require.NoError(t, json.Unmarshal([]byte(cm.Data[KeyKinds]), &kinds))
	require.Equal(t, Entry{Namespaced: false}, kinds["Gadget.example.com"])
	_, onEast := kinds["Widget.example.com"]
	require.False(t, onEast, "each cluster's ConfigMap holds that cluster's kinds")

	// a second refresh updates the same ConfigMap
	d.set("east", widget, Entry{Namespaced: true})
	require.NoError(t, s.Refresh(ctx, "east"))
	require.NoError(t, w.Get(ctx, client.ObjectKey{Namespace: "vela-system", Name: ConfigMapName("east")}, cm))
	kinds = nil
	require.NoError(t, json.Unmarshal([]byte(cm.Data[KeyKinds]), &kinds))
	require.Len(t, kinds, 2)
}

func TestRunRefreshesEveryListedCluster(t *testing.T) {
	d := &fakeDiscovery{}
	d.set("local", widget, Entry{Namespaced: true})
	d.set("east", widget, Entry{Namespaced: true})
	s := NewStore(d.discover, nil, "vela-system")
	s.Interval = 20 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		s.Run(ctx, func(context.Context) ([]string, error) { return []string{"local", "east"}, nil })
		close(done)
	}()
	require.Eventually(t, func() bool { return d.count("local") >= 2 && d.count("east") >= 2 }, 5*time.Second, 10*time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not stop when its context was cancelled")
	}
}

func TestConfigMapNameIsAValidName(t *testing.T) {
	require.Equal(t, "scope-catalogue-local", ConfigMapName(""))
	require.Equal(t, "scope-catalogue-east-1", ConfigMapName("east-1"))
	for _, cluster := range []string{"", "local", "east-1", "prod.eu-west-1"} {
		require.Empty(t, validation.IsDNS1123Subdomain(ConfigMapName(cluster)), cluster)
	}
}

// A kind's scope is kept while its CRD is the same one: only a CRD with another uid, or a kind
// whose CRD the catalogue cannot see, takes the scope discovery now reports.
func TestAKindKeepsItsScopeWhileItsCRDIsTheSame(t *testing.T) {
	d := &fakeDiscovery{}
	d.set("local", widget, Entry{Namespaced: false, CRDUID: "u1"})
	d.set("local", gadget, Entry{Namespaced: false})
	s := newStore(d, nil, newClock())
	ctx := context.Background()
	require.NoError(t, s.Refresh(ctx, "local"))

	d.set("local", widget, Entry{Namespaced: true, CRDUID: "u1"})
	d.set("local", gadget, Entry{Namespaced: true})
	require.NoError(t, s.Refresh(ctx, "local"))
	ns, _ := s.Lookup(ctx, "local", widget)
	require.False(t, ns, "the same CRD keeps its scope")
	ns, _ = s.Lookup(ctx, "local", gadget)
	require.True(t, ns, "without a CRD uid, discovery decides")

	d.set("local", widget, Entry{Namespaced: true, CRDUID: "u2"})
	require.NoError(t, s.Refresh(ctx, "local"))
	ns, _ = s.Lookup(ctx, "local", widget)
	require.True(t, ns, "a recreated CRD takes its new scope")
}

// The first lookup on a cluster discovers it once, even for a kind it does not have.
func TestAFirstLookupDiscoversOnce(t *testing.T) {
	d := &fakeDiscovery{}
	d.set("east", widget, Entry{Namespaced: true})
	s := newStore(d, nil, newClock())
	_, known := s.Lookup(context.Background(), "east", missing)
	require.False(t, known)
	require.Equal(t, 1, d.count("east"))
}

// A cluster no longer listed leaves nothing behind, its refresh lock included.
func TestAForgottenClusterDropsItsLock(t *testing.T) {
	d := &fakeDiscovery{}
	d.set("east", widget, Entry{Namespaced: true})
	s := newStore(d, nil, newClock())
	ctx := context.Background()
	require.NoError(t, s.Refresh(ctx, "east"))
	s.forgetUnlisted(ctx, nil, nil)
	s.mu.Lock()
	defer s.mu.Unlock()
	require.NotContains(t, s.clusters, "east")
	require.NotContains(t, s.refreshing, "east")
}

// Run with no interval set falls back to the default rather than failing.
func TestRunWithoutAnInterval(t *testing.T) {
	s := newStore(&fakeDiscovery{}, nil, newClock())
	s.Interval = 0
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.Run(ctx, func(context.Context) ([]string, error) { return nil, nil })
	}()
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not stop")
	}
}

func TestALookupNeverWrites(t *testing.T) {
	d := &fakeDiscovery{}
	d.set("east", widget, Entry{Namespaced: true})
	w := fake.NewClientBuilder().Build()
	s := newStore(d, w, newClock())
	ctx := context.Background()

	_, known := s.Lookup(ctx, "east", widget)
	require.True(t, known)
	list := &corev1.ConfigMapList{}
	require.NoError(t, w.List(ctx, list))
	require.Empty(t, list.Items, "only the leader's scheduled refresh writes ConfigMaps")
}

// A cluster that is detached stops being listed, and its catalogue goes with it, including
// one written before a restart. A list that fails removes nothing, and the hub's catalogue
// is never removed.
func TestForgetUnlistedRemovesTheCatalogueOfADetachedCluster(t *testing.T) {
	d := &fakeDiscovery{}
	d.set("local", widget, Entry{Namespaced: true})
	d.set("east", widget, Entry{Namespaced: true})
	d.set("west", gadget, Entry{Namespaced: false})
	w := fake.NewClientBuilder().Build()
	s := newStore(d, w, newClock())
	ctx := context.Background()
	exists := func(cluster string) bool {
		return w.Get(ctx, client.ObjectKey{Namespace: "vela-system", Name: ConfigMapName(cluster)}, &corev1.ConfigMap{}) == nil
	}
	for _, c := range []string{"local", "east", "west"} {
		require.NoError(t, s.Refresh(ctx, c))
	}
	other := &corev1.ConfigMap{}
	other.Namespace, other.Name = "vela-system", "scope-catalogue-unlabelled"
	require.NoError(t, w.Create(ctx, other))

	s.forgetUnlisted(ctx, nil, errors.New("cannot list clusters"))
	require.True(t, exists("west"), "a failed list removes nothing")

	s.forgetUnlisted(ctx, []string{"east"}, nil)
	require.False(t, exists("west"), "the detached cluster's catalogue is removed")
	require.True(t, exists("east"))
	require.True(t, exists("local"), "the hub's catalogue is kept")
	require.NoError(t, w.Get(ctx, client.ObjectKeyFromObject(other), &corev1.ConfigMap{}), "only catalogue ConfigMaps are removed")
	s.mu.Lock()
	_, remembered := s.clusters["west"]
	s.mu.Unlock()
	require.False(t, remembered, "and so is what the store remembered of it")

	restarted := newStore(d, w, newClock())
	restarted.forgetUnlisted(ctx, []string{}, nil)
	require.False(t, exists("east"), "a catalogue written before a restart is removed too")
	require.True(t, exists("local"))
}

// A first discovery that fails is tried once more in the same lookup, as a miss is.
func TestAFailedFirstDiscoveryIsRetried(t *testing.T) {
	d := &flakyDiscovery{fakeDiscovery: &fakeDiscovery{}, failures: 1}
	d.set("east", widget, Entry{Namespaced: true})
	s := NewStore(d.discover, nil, "vela-system")
	ns, known := s.Lookup(context.Background(), "east", widget)
	require.True(t, known)
	require.True(t, ns)
	require.Equal(t, 2, d.count("east"))
}

type flakyDiscovery struct {
	*fakeDiscovery
	failures int
}

func (f *flakyDiscovery) discover(ctx context.Context, cluster string) (map[schema.GroupKind]Entry, error) {
	f.mu.Lock()
	fail := f.failures > 0
	if fail {
		f.failures--
		if f.calls == nil {
			f.calls = map[string]int{}
		}
		f.calls[cluster]++
	}
	f.mu.Unlock()
	if fail {
		return nil, errors.New("unreachable")
	}
	return f.fakeDiscovery.discover(ctx, cluster)
}

// Lookup and Run agree on the interval: with none set, a fresh catalogue is not discovered again.
func TestLookupWithoutAnIntervalUsesTheDefault(t *testing.T) {
	d := &fakeDiscovery{}
	d.set("east", widget, Entry{Namespaced: true})
	c := newClock()
	s := newStore(d, nil, c)
	s.Interval = 0
	ctx := context.Background()
	_, _ = s.Lookup(ctx, "east", widget)
	c.advance(time.Minute)
	_, _ = s.Lookup(ctx, "east", widget)
	require.Equal(t, 1, d.count("east"))
}

// A refresh still running keeps its lock when its cluster is forgotten, so a second refresh of
// that cluster waits for it.
func TestARunningRefreshKeepsItsLock(t *testing.T) {
	s := newStore(&fakeDiscovery{}, nil, newClock())
	held := &sync.Mutex{}
	held.Lock()
	defer held.Unlock()
	s.mu.Lock()
	s.refreshing["east"] = held
	s.refreshing["west"] = &sync.Mutex{}
	s.mu.Unlock()
	s.forgetUnlisted(context.Background(), nil, nil)
	s.mu.Lock()
	defer s.mu.Unlock()
	require.Same(t, held, s.refreshing["east"])
	require.NotContains(t, s.refreshing, "west")
}
