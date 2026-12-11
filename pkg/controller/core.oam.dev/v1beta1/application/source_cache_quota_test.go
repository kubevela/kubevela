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

package application

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	configv1alpha1 "github.com/oam-dev/kubevela/apis/config.oam.dev/v1alpha1"
	velaprocess "github.com/oam-dev/kubevela/pkg/cue/process"
	"github.com/oam-dev/kubevela/pkg/sources"
	"github.com/oam-dev/kubevela/pkg/utils/common"
)

// freshSourceCacheLedger gives the test its own ledger of recent writes. The ledger is
// process-wide, as one controller has one client, but each test brings a new fake client.
func freshSourceCacheLedger(t *testing.T) {
	t.Helper()
	prev := persistedSourceCacheLedger
	persistedSourceCacheLedger = newSourceCacheLedger()
	t.Cleanup(func() { persistedSourceCacheLedger = prev })
}

func withSourceCacheQuota(t *testing.T, q sourceCacheQuota) {
	t.Helper()
	freshSourceCacheLedger(t)
	prev := persistedSourceCacheQuota
	persistedSourceCacheQuota = q
	t.Cleanup(func() { persistedSourceCacheQuota = prev })
}

var quotaMeta = velaprocess.SourceCacheWriteMeta{TTL: time.Minute, SourceDefName: "atlas", SourceDefNamespace: "vela-system"}

func persisted(t *testing.T, cli client.Client, key string) bool {
	t.Helper()
	ns := sources.CacheNamespace()
	errSecret := cli.Get(context.Background(), types.NamespacedName{Namespace: ns, Name: key}, &corev1.Secret{})
	errConfig := cli.Get(context.Background(), types.NamespacedName{Namespace: ns, Name: key}, &configv1alpha1.Config{})
	if apierrors.IsNotFound(errSecret) && apierrors.IsNotFound(errConfig) {
		return false
	}
	require.NoError(t, errSecret)
	require.NoError(t, errConfig)
	return true
}

func valueOf(n int) map[string]interface{} {
	return map[string]interface{}{"v": strings.Repeat("x", n)}
}

// A value larger than the per-entry cap is not persisted: the write fails with an error naming
// the cap, and leaves neither half of the entry.
func TestConfigStoreRefusesAnOversizedEntry(t *testing.T) {
	r := require.New(t)
	freshSourceCacheLedger(t)
	cli := fake.NewClientBuilder().WithScheme(common.Scheme).Build()
	s := newConfigAPISourceCacheStore(cli, nil).forConsumer("tenant-a")

	err := s.Write(context.Background(), "atlas-big", "atlas", valueOf(maxPersistedSourceEntryBytes+1), quotaMeta)
	r.Error(err)
	r.True(errors.Is(err, errSourceCacheQuota), "a quota refusal: %v", err)
	r.Contains(err.Error(), fmt.Sprintf("limit is %d bytes", maxPersistedSourceEntryBytes))
	r.False(persisted(t, cli, "atlas-big"))

	r.NoError(s.Write(context.Background(), "atlas-small", "atlas", valueOf(100), quotaMeta))
	r.True(persisted(t, cli, "atlas-small"))

	// Exactly the cap is persisted: valueOf(n) is n bytes plus 8 of JSON ({"v":""}).
	atCap := valueOf(maxPersistedSourceEntryBytes - 8)
	raw, err := json.Marshal(atCap)
	r.NoError(err)
	r.Len(raw, maxPersistedSourceEntryBytes)
	r.NoError(s.Write(context.Background(), "atlas-at-cap", "atlas", atCap, quotaMeta))
	r.True(persisted(t, cli, "atlas-at-cap"))
	err = s.Write(context.Background(), "atlas-over-cap", "atlas", valueOf(maxPersistedSourceEntryBytes-7), quotaMeta)
	r.True(errors.Is(err, errSourceCacheQuota), "one byte over the cap: %v", err)
}

// One namespace persists at most its quota of entries: past it, a new entry is not persisted,
// while refreshing one it has, and writing from another namespace, still are.
func TestConfigStoreEnforcesTheEntryQuotaPerNamespace(t *testing.T) {
	r := require.New(t)
	withSourceCacheQuota(t, sourceCacheQuota{Entries: 3, Bytes: 1 << 20})
	cli := fake.NewClientBuilder().WithScheme(common.Scheme).Build()
	a := newConfigAPISourceCacheStore(cli, nil).forConsumer("tenant-a")
	b := newConfigAPISourceCacheStore(cli, nil).forConsumer("tenant-b")

	for i := 0; i < 3; i++ {
		r.NoError(a.Write(context.Background(), fmt.Sprintf("atlas-a%d", i), "atlas", valueOf(10), quotaMeta))
	}
	err := a.Write(context.Background(), "atlas-a3", "atlas", valueOf(10), quotaMeta)
	r.Error(err)
	r.True(errors.Is(err, errSourceCacheQuota), "a quota refusal: %v", err)
	r.Contains(err.Error(), `namespace "tenant-a"`)
	r.Contains(err.Error(), "3 entries")
	r.False(persisted(t, cli, "atlas-a3"), "an entry past the quota is not persisted")

	r.NoError(a.Write(context.Background(), "atlas-a0", "atlas", valueOf(20), quotaMeta), "refreshing an entry it has")
	r.NoError(b.Write(context.Background(), "atlas-b0", "atlas", valueOf(10), quotaMeta), "another namespace has its own quota")
	r.True(persisted(t, cli, "atlas-b0"))
}

// One namespace persists at most its quota of bytes, counted with the value being written and
// without the one it replaces.
func TestConfigStoreEnforcesTheByteQuotaPerNamespace(t *testing.T) {
	r := require.New(t)
	withSourceCacheQuota(t, sourceCacheQuota{Entries: 100, Bytes: 3000})
	cli := fake.NewClientBuilder().WithScheme(common.Scheme).Build()
	a := newConfigAPISourceCacheStore(cli, nil).forConsumer("tenant-a")

	r.NoError(a.Write(context.Background(), "atlas-a0", "atlas", valueOf(1000), quotaMeta))
	r.NoError(a.Write(context.Background(), "atlas-a1", "atlas", valueOf(1000), quotaMeta))
	err := a.Write(context.Background(), "atlas-a2", "atlas", valueOf(1000), quotaMeta)
	r.Error(err)
	r.True(errors.Is(err, errSourceCacheQuota), "a quota refusal: %v", err)
	r.Contains(err.Error(), "3000 bytes")
	r.False(persisted(t, cli, "atlas-a2"))

	// Replacing an entry with a smaller value frees room.
	r.NoError(a.Write(context.Background(), "atlas-a1", "atlas", valueOf(10), quotaMeta))
	r.NoError(a.Write(context.Background(), "atlas-a2", "atlas", valueOf(900), quotaMeta))
}

// The defaults are the documented constants.
func TestSourceCacheQuotaDefaults(t *testing.T) {
	require.Equal(t, sourceCacheQuota{Entries: maxPersistedSourceEntriesPerNamespace, Bytes: maxPersistedSourceBytesPerNamespace}, persistedSourceCacheQuota)
}

// staleListClient serves List from a snapshot taken before the test's writes, the way an
// informer-backed client can lag the writes this controller just made.
type staleListClient struct {
	client.Client
	snapshot configv1alpha1.ConfigList
}

func (c *staleListClient) List(_ context.Context, list client.ObjectList, _ ...client.ListOption) error {
	if l, ok := list.(*configv1alpha1.ConfigList); ok {
		c.snapshot.DeepCopyInto(l)
		return nil
	}
	return fmt.Errorf("unexpected list type %T", list)
}

// The quota holds even when the client's cache has not yet seen this controller's own writes:
// entries written moments ago count although List does not return them yet.
func TestConfigStoreQuotaCountsWritesTheCacheHasNotSeen(t *testing.T) {
	r := require.New(t)
	withSourceCacheQuota(t, sourceCacheQuota{Entries: 3, Bytes: 1 << 20})
	cli := &staleListClient{Client: fake.NewClientBuilder().WithScheme(common.Scheme).Build()}
	a := newConfigAPISourceCacheStore(cli, nil).forConsumer("tenant-stale")

	for i := 0; i < 3; i++ {
		r.NoError(a.Write(context.Background(), fmt.Sprintf("atlas-s%d", i), "atlas", valueOf(10), quotaMeta))
	}
	err := a.Write(context.Background(), "atlas-s3", "atlas", valueOf(10), quotaMeta)
	r.Error(err, "a fourth entry must be refused although the cache still lists none")
	r.True(errors.Is(err, errSourceCacheQuota), "a quota refusal: %v", err)
	r.False(persisted(t, cli.Client, "atlas-s3"))

	r.NoError(a.Write(context.Background(), "atlas-s0", "atlas", valueOf(10), quotaMeta), "refreshing an entry it has")
}

// Concurrent renders in one namespace cannot together persist more than its quota.
func TestConfigStoreQuotaHoldsUnderConcurrentWrites(t *testing.T) {
	r := require.New(t)
	withSourceCacheQuota(t, sourceCacheQuota{Entries: 5, Bytes: 1 << 20})
	cli := fake.NewClientBuilder().WithScheme(common.Scheme).Build()

	const writers, quota = 40, 5
	var (
		wg       sync.WaitGroup
		mu       sync.Mutex
		ok, quot int
		other    []error
	)
	for i := 0; i < writers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			s := newConfigAPISourceCacheStore(cli, nil).forConsumer("tenant-burst")
			err := s.Write(context.Background(), fmt.Sprintf("atlas-c%d", i), "atlas", valueOf(10), quotaMeta)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				ok++
			case errors.Is(err, errSourceCacheQuota):
				quot++
			default:
				other = append(other, err)
			}
		}(i)
	}
	wg.Wait()
	r.Empty(other, "only quota refusals")
	r.Equal(quota, ok, "exactly the quota is persisted")
	r.Equal(writers-quota, quot, "the rest are refused for the quota")
	var got configv1alpha1.ConfigList
	r.NoError(cli.List(context.Background(), &got, client.InNamespace(sources.CacheNamespace()),
		client.MatchingLabels{labelSourceCacheConsumerNamespace: "tenant-burst"}))
	r.Len(got.Items, quota, "persisted entries")
}

// slowWriteClient takes delay over every write, as an API server does, and can fail the
// Secret create for one key. List is served from an empty snapshot, as a lagging informer
// cache would, so only the ledger keeps the count.
type slowWriteClient struct {
	staleListClient
	delay   time.Duration
	failKey string
	// failAdoptKey fails the Secret update that sets that key's owner reference, the last
	// step of a write, after both halves of the entry exist.
	failAdoptKey string
}

func (c *slowWriteClient) Create(ctx context.Context, obj client.Object, opts ...client.CreateOption) error {
	time.Sleep(c.delay)
	if c.failKey != "" && obj.GetName() == c.failKey {
		return errors.New("injected create failure")
	}
	return c.staleListClient.Create(ctx, obj, opts...)
}

func (c *slowWriteClient) Update(ctx context.Context, obj client.Object, opts ...client.UpdateOption) error {
	time.Sleep(c.delay)
	if _, isSecret := obj.(*corev1.Secret); isSecret && c.failAdoptKey != "" && obj.GetName() == c.failAdoptKey {
		return errors.New("injected adopt failure")
	}
	return c.staleListClient.Update(ctx, obj, opts...)
}

func (c *slowWriteClient) Patch(ctx context.Context, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
	time.Sleep(c.delay)
	return c.staleListClient.Patch(ctx, obj, patch, opts...)
}

// The quota is checked and the entry reserved under the namespace's lock, but the API writes
// run outside it: concurrent writes in one namespace take about as long as one, and the quota
// still admits exactly as many entries as it allows.
func TestConfigStoreQuotaDoesNotSerialiseTheWrites(t *testing.T) {
	r := require.New(t)
	const quota, writers, delay = 5, 10, 100 * time.Millisecond
	withSourceCacheQuota(t, sourceCacheQuota{Entries: quota, Bytes: 1 << 20})
	cli := &slowWriteClient{staleListClient: staleListClient{Client: fake.NewClientBuilder().WithScheme(common.Scheme).Build()}, delay: delay}

	// One write alone, to measure what a write costs here.
	start := time.Now()
	r.NoError(newConfigAPISourceCacheStore(cli, nil).forConsumer("tenant-other").Write(context.Background(), "atlas-one", "atlas", valueOf(10), quotaMeta))
	one := time.Since(start)

	var (
		wg       sync.WaitGroup
		mu       sync.Mutex
		ok, quot int
	)
	start = time.Now()
	for i := 0; i < writers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			err := newConfigAPISourceCacheStore(cli, nil).forConsumer("tenant-par").Write(context.Background(), fmt.Sprintf("atlas-p%d", i), "atlas", valueOf(10), quotaMeta)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				ok++
			case errors.Is(err, errSourceCacheQuota):
				quot++
			default:
				t.Errorf("unexpected error: %v", err)
			}
		}(i)
	}
	wg.Wait()
	elapsed := time.Since(start)
	t.Logf("one write %v, %d concurrent writes %v", one, writers, elapsed)
	r.Equal(quota, ok, "exactly the quota is persisted")
	r.Equal(writers-quota, quot, "the rest are refused for the quota")
	r.Less(elapsed, 3*one, "the writes ran one after another (one write takes %v, %d took %v)", one, writers, elapsed)
}

// A write that fails after its reservation gives the reservation back, so the entry it did not
// persist does not hold a place in the quota.
func TestConfigStoreQuotaReleasesAFailedWritesReservation(t *testing.T) {
	r := require.New(t)
	withSourceCacheQuota(t, sourceCacheQuota{Entries: 1, Bytes: 1 << 20})
	cli := &slowWriteClient{staleListClient: staleListClient{Client: fake.NewClientBuilder().WithScheme(common.Scheme).Build()}, failKey: "atlas-f0"}
	s := newConfigAPISourceCacheStore(cli, nil).forConsumer("tenant-fail")

	err := s.Write(context.Background(), "atlas-f0", "atlas", valueOf(10), quotaMeta)
	r.Error(err)
	r.False(errors.Is(err, errSourceCacheQuota), "an API failure, not the quota: %v", err)
	r.NoError(s.Write(context.Background(), "atlas-f1", "atlas", valueOf(10), quotaMeta), "the failed write's place is free")
	err = s.Write(context.Background(), "atlas-f2", "atlas", valueOf(10), quotaMeta)
	r.True(errors.Is(err, errSourceCacheQuota), "and the quota still holds: %v", err)
}

// listedEntry is a source cache Config as the client's cache lists it, counted against
// namespace with the given recorded size.
func listedEntry(name, namespace, size string) configv1alpha1.Config {
	return configv1alpha1.Config{ObjectMeta: metav1.ObjectMeta{
		Name:        name,
		Namespace:   sources.CacheNamespace(),
		Labels:      map[string]string{labelSourceCacheConsumerNamespace: namespace},
		Annotations: map[string]string{annotationSourceCacheBytes: size},
	}}
}

// A recorded size outside 0 to the per-entry cap counts as the cap. Only the controller writes
// it, but a hand-edited huge value would otherwise overflow the sum and pass the check.
func TestConfigStoreQuotaClampsARecordedSize(t *testing.T) {
	r := require.New(t)
	withSourceCacheQuota(t, sourceCacheQuota{Entries: 100, Bytes: 2*maxPersistedSourceEntryBytes + 100<<10})
	huge := "9223372036854775807"
	cli := &staleListClient{
		Client: fake.NewClientBuilder().WithScheme(common.Scheme).Build(),
		snapshot: configv1alpha1.ConfigList{Items: []configv1alpha1.Config{
			listedEntry("atlas-h0", "tenant-clamp", huge),
			listedEntry("atlas-h1", "tenant-clamp", huge),
		}},
	}
	s := newConfigAPISourceCacheStore(cli, nil).forConsumer("tenant-clamp")

	err := s.Write(context.Background(), "atlas-h2", "atlas", valueOf(100<<10), quotaMeta)
	r.True(errors.Is(err, errSourceCacheQuota), "two entries at the cap leave less than 100 KiB: %v", err)
	r.Contains(err.Error(), fmt.Sprintf("holding %d bytes", 2*maxPersistedSourceEntryBytes))
	r.NoError(s.Write(context.Background(), "atlas-h3", "atlas", valueOf(50<<10), quotaMeta))
}

// Refreshing an entry with a larger value counts the larger value although the client's cache
// still lists the old size: otherwise every entry a namespace grows within the cache lag would
// count only its old size.
func TestConfigStoreQuotaCountsAGrownEntryBeforeTheCacheSeesIt(t *testing.T) {
	r := require.New(t)
	withSourceCacheQuota(t, sourceCacheQuota{Entries: 100, Bytes: 300 << 10})
	cli := &staleListClient{
		Client:   fake.NewClientBuilder().WithScheme(common.Scheme).Build(),
		snapshot: configv1alpha1.ConfigList{Items: []configv1alpha1.Config{listedEntry("atlas-g0", "tenant-grow", "10")}},
	}
	s := newConfigAPISourceCacheStore(cli, nil).forConsumer("tenant-grow")

	r.NoError(s.Write(context.Background(), "atlas-g0", "atlas", valueOf(200<<10), quotaMeta), "refreshing the entry with a larger value")
	err := s.Write(context.Background(), "atlas-g1", "atlas", valueOf(150<<10), quotaMeta)
	r.True(errors.Is(err, errSourceCacheQuota), "fits only if the refreshed entry still counted its listed size: %v", err)
	r.NoError(s.Write(context.Background(), "atlas-g2", "atlas", valueOf(50<<10), quotaMeta), "what is left still fits")
}

// ledgerAt is a fresh ledger whose clock the test moves.
func ledgerAt(start time.Time) (*sourceCacheLedger, *time.Time) {
	l := newSourceCacheLedger()
	now := start
	l.now = func() time.Time { return now }
	return l, &now
}

// A reservation counts for as long as its write is in flight, however long the API calls take,
// and then for recentWriteWindow from when the write completed.
func TestSourceCacheLedgerCountsAWriteInFlightUntilItCompletes(t *testing.T) {
	r := require.New(t)
	l, now := ledgerAt(time.Now())

	commit := l.reserve("tenant-slow", "atlas-k", 10)
	*now = now.Add(3 * recentWriteWindow)
	r.Equal(map[string]int64{"atlas-k": 10}, l.recentWrites("tenant-slow"), "a write still in flight counts")

	commit(true)
	*now = now.Add(recentWriteWindow - time.Second)
	r.Equal(map[string]int64{"atlas-k": 10}, l.recentWrites("tenant-slow"), "within the window from completion")
	*now = now.Add(2 * time.Second)
	r.Empty(l.recentWrites("tenant-slow"), "aged out once the window from completion has passed")

	rollback := l.reserve("tenant-slow", "atlas-f", 10)
	rollback(false)
	r.Empty(l.recentWrites("tenant-slow"), "a write that persisted nothing gives its reservation back")
}

// The ledger keeps nothing for a namespace that stopped writing: its expired reservations, and
// the namespace itself, are swept on a later write from any namespace.
func TestSourceCacheLedgerForgetsNamespacesThatStoppedWriting(t *testing.T) {
	r := require.New(t)
	l, now := ledgerAt(time.Now())
	for i := 0; i < 100; i++ {
		l.reserve(fmt.Sprintf("tenant-%d", i), "atlas-k", 10)(true)
	}
	pending := l.reserve("tenant-busy", "atlas-k", 10)
	r.Len(l.recent, 101)

	*now = now.Add(recentWriteWindow + time.Second)
	l.reserve("tenant-new", "atlas-k", 10)(true)
	r.Len(l.recent, 2, "only the namespace with a write in flight and the one that just wrote remain")
	r.Contains(l.recent, "tenant-busy")
	r.Contains(l.recent, "tenant-new")

	pending(true)
	*now = now.Add(recentWriteWindow + time.Second)
	r.Empty(l.recentWrites("tenant-busy"))
	r.Empty(l.recentWrites("tenant-new"))
	r.Empty(l.recent, "a namespace whose reservations all aged out is dropped")
}

// A write that fails after the entry reached the API server keeps its reservation: the entry
// exists, and counts once the client's cache lists it, so until then the ledger counts it.
func TestConfigStoreQuotaKeepsTheReservationOfAPersistedEntry(t *testing.T) {
	r := require.New(t)
	withSourceCacheQuota(t, sourceCacheQuota{Entries: 1, Bytes: 1 << 20})
	cli := &slowWriteClient{staleListClient: staleListClient{Client: fake.NewClientBuilder().WithScheme(common.Scheme).Build()}, failAdoptKey: "atlas-p0"}
	s := newConfigAPISourceCacheStore(cli, nil).forConsumer("tenant-adopt")

	err := s.Write(context.Background(), "atlas-p0", "atlas", valueOf(10), quotaMeta)
	r.Error(err)
	r.False(errors.Is(err, errSourceCacheQuota), "an API failure, not the quota: %v", err)
	r.True(persisted(t, cli.Client, "atlas-p0"), "both halves of the entry exist")
	err = s.Write(context.Background(), "atlas-p1", "atlas", valueOf(10), quotaMeta)
	r.True(errors.Is(err, errSourceCacheQuota), "the persisted entry still holds its place: %v", err)
}
