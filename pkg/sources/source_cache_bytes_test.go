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

package sources

import (
	"context"
	"encoding/json"
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	velaprocess "github.com/oam-dev/kubevela/pkg/cue/process"
)

// bigValue is a decoded source value of about n bytes.
func bigValue(n int) map[string]interface{} {
	return map[string]interface{}{"blob": strings.Repeat("x", n)}
}

// The shared source cache was bounded by entry count alone, so 512
// near-1-MiB values held well over the controller's memory limit.
func TestSharedSourceCacheIsBoundedInBytes(t *testing.T) {
	c := newByteLRU(512, 4<<20)
	store := &lruSourceCacheStore{delegate: &fakeSourceCacheStore{}, cache: c, ttl: time.Minute}
	for i := 0; i < 64; i++ {
		require.NoError(t, store.Write(context.Background(), fmt.Sprintf("key-%d", i), "http-get",
			bigValue(256<<10), velaprocess.SourceCacheWriteMeta{TTL: time.Minute}))
		require.LessOrEqual(t, c.Bytes(), int64(4<<20), "after %d writes", i+1)
	}
	require.Greater(t, c.Len(), 0)
	require.Less(t, c.Len(), 64, "the oldest entries were evicted on bytes")

	_, ok := c.Get("key-63")
	require.True(t, ok, "the newest entry is kept")
	_, ok = c.Get("key-0")
	require.False(t, ok, "the oldest entry is evicted")
}

func TestByteLRURefusesAnEntryLargerThanItsShare(t *testing.T) {
	c := newByteLRU(512, 4<<20)
	c.Add("small", bigValue(1<<10), estimateSize(bigValue(1<<10)), time.Time{})
	c.Add("huge", bigValue(1<<20), estimateSize(bigValue(1<<20)), time.Time{})
	_, ok := c.Get("huge")
	require.False(t, ok, "one value may not take more than 1/%d of the budget", maxEntryShare)
	_, ok = c.Get("small")
	require.True(t, ok, "and does not evict what is there")
}

func TestByteLRUReleasesExpiredEntriesWithoutALookup(t *testing.T) {
	c := newByteLRU(512, 4<<20)
	now := time.Now()
	c.now = func() time.Time { return now }
	c.Add("old", bigValue(1<<10), 2048, now.Add(time.Second))
	now = now.Add(byteLRUSweepInterval + 2*time.Second)
	c.Add("new", bigValue(1<<10), 2048, now.Add(time.Minute))
	require.Equal(t, 1, c.Len(), "the expired entry is released by the next write's sweep")
	require.Equal(t, int64(2048), c.Bytes())
}

func TestEstimateSizeGrowsWithTheValue(t *testing.T) {
	small := estimateSize(bigValue(10))
	large := estimateSize(bigValue(1 << 20))
	require.Greater(t, large, int64(1<<20))
	require.Less(t, small, int64(1<<10))
	nested := estimateSize(map[string]interface{}{"list": []interface{}{"a", float64(1), true, map[string]interface{}{"k": "v"}}})
	require.Greater(t, nested, int64(0))
}

// liveHeapOf decodes doc and returns the heap the decoded value keeps alive, measured as the
// smallest of a few attempts so an unrelated allocation elsewhere cannot inflate it.
func liveHeapOf(t *testing.T, doc []byte) (interface{}, int64) {
	t.Helper()
	var (
		best int64 = -1
		kept interface{}
	)
	for attempt := 0; attempt < 3; attempt++ {
		var ms runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&ms)
		before := ms.HeapAlloc
		var v interface{}
		require.NoError(t, json.Unmarshal(doc, &v))
		runtime.GC()
		runtime.ReadMemStats(&ms)
		n := int64(ms.HeapAlloc) - int64(before)
		runtime.KeepAlive(v)
		if best < 0 || n < best {
			best, kept = n, v
		}
	}
	return kept, best
}

// estimateSize is what every byte bound counts with, so it must not count less than the heap a
// decoded value holds. Maps were the gap: a non-empty map allocates its slot groups on the first
// insert, which a per-entry charge alone missed, so a value of many small maps counted under
// half its heap.
func TestEstimateSizeIsAtLeastTheLiveHeap(t *testing.T) {
	const target = 1 << 20
	nested := func() []byte {
		var b strings.Builder
		depth := 5000
		for i := 0; i < depth; i++ {
			b.WriteString(`{"a":`)
		}
		b.WriteString("0")
		for i := 0; i < depth; i++ {
			b.WriteString("}")
		}
		return []byte(b.String())
	}
	repeat := func(item string) []byte {
		n := target / (len(item) + 1)
		items := make([]string, n)
		for i := range items {
			items[i] = item
		}
		return []byte("[" + strings.Join(items, ",") + "]")
	}
	wide := func() string {
		fields := make([]string, 9)
		for i := range fields {
			fields[i] = fmt.Sprintf(`"k%d":%d`, i, i)
		}
		return "{" + strings.Join(fields, ",") + "}"
	}
	for name, doc := range map[string][]byte{
		"small maps":  repeat(`{"a":0}`),
		"nested maps": nested(),
		"empty maps":  repeat(`{}`),
		"wide maps":   repeat(wide()),
		"strings":     repeat(`"` + strings.Repeat("s", 30) + `"`),
	} {
		t.Run(name, func(t *testing.T) {
			v, heap := liveHeapOf(t, doc)
			est := estimateSize(v)
			t.Logf("%d bytes of JSON: estimate %d, live heap %d (%.2fx)", len(doc), est, heap, float64(est)/float64(heap))
			// A tenth of slack for what the runtime itself allocates meanwhile.
			require.GreaterOrEqual(t, est, heap*9/10, "the estimate counts less than the heap the value holds")
		})
	}
}

func TestPolicyCacheIsBoundedInBytes(t *testing.T) {
	policyCache.Clear()
	t.Cleanup(policyCache.Clear)
	for i := 0; i < 200; i++ {
		storeCachedPolicy(fmt.Sprintf("%d %s", i, strings.Repeat("p", 256<<10)), sourceCachePolicy{})
	}
	require.LessOrEqual(t, policyCache.Bytes(), int64(policyCacheMaxBytes))
}

func TestSetSharedSourceCacheMaxBytes(t *testing.T) {
	t.Cleanup(func() { SetSharedSourceCacheMaxBytes(0) })
	SetSharedSourceCacheMaxBytes(1 << 20)
	require.Equal(t, int64(1<<20), sharedSourceLRU.MaxBytes())
	SetSharedSourceCacheMaxBytes(0)
	require.Equal(t, int64(DefaultSourceCacheMaxBytes), sharedSourceLRU.MaxBytes(), "0 is the default")
}
