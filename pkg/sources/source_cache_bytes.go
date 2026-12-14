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
	"container/list"
	"sync"
	"time"
)

// maxEntryShare bounds one entry of a byteLRU to 1/maxEntryShare of its byte
// budget. A larger value is not cached at all: holding it would evict most of
// what other Applications share, for one consumer.
const maxEntryShare = 8

// byteLRUSweepInterval is how often a byteLRU releases its expired entries on
// an access, whichever key it is for. An expired entry otherwise stays until
// its own key is read again or it falls off the end, which a key never read
// again does only under pressure.
const byteLRUSweepInterval = 30 * time.Second

// byteLRU is a least-recently-used cache bounded by entry count and by an
// estimate of the bytes its values hold, whose entries may expire. It locks
// internally.
type byteLRU struct {
	mu         sync.Mutex
	ll         *list.List // front is the most recently used
	items      map[string]*list.Element
	maxEntries int
	maxBytes   int64
	bytes      int64
	lastSweep  time.Time
	now        func() time.Time
}

type byteLRUItem struct {
	key   string
	value interface{}
	size  int64
	// expiresAt is when the entry is released; zero never.
	expiresAt time.Time
}

//nolint:unparam // each cache sets its own entry cap; that two are equal today is chance
func newByteLRU(maxEntries int, maxBytes int64) *byteLRU {
	return &byteLRU{ll: list.New(), items: map[string]*list.Element{},
		maxEntries: maxEntries, maxBytes: maxBytes, now: time.Now}
}

// Get returns the value at key, unless it has expired.
func (c *byteLRU) Get(key string) (interface{}, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	c.sweep(now)
	el, ok := c.items[key]
	if !ok {
		return nil, false
	}
	it := el.Value.(*byteLRUItem)
	if !it.expiresAt.IsZero() && now.After(it.expiresAt) {
		c.remove(el)
		return nil, false
	}
	c.ll.MoveToFront(el)
	return it.value, true
}

// Add stores value at key, size being an estimate of the bytes it holds, and
// evicts the least recently used entries until the cache is within both its
// bounds. A value larger than its share of the budget is not stored, and
// replaces nothing: any previous value at key is dropped.
func (c *byteLRU) Add(key string, value interface{}, size int64, expiresAt time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sweep(c.now())
	if el, ok := c.items[key]; ok {
		c.remove(el)
	}
	if size > c.maxBytes/maxEntryShare {
		return
	}
	c.items[key] = c.ll.PushFront(&byteLRUItem{key: key, value: value, size: size, expiresAt: expiresAt})
	c.bytes += size
	c.evict()
}

// Remove drops the value at key.
func (c *byteLRU) Remove(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.items[key]; ok {
		c.remove(el)
	}
}

// Clear drops every value.
func (c *byteLRU) Clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ll.Init()
	c.items = map[string]*list.Element{}
	c.bytes = 0
}

// SetMaxBytes changes the byte budget, evicting down to it.
func (c *byteLRU) SetMaxBytes(n int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.maxBytes = n
	c.evict()
}

// MaxBytes is the byte budget.
func (c *byteLRU) MaxBytes() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.maxBytes
}

// Len is the number of entries held.
func (c *byteLRU) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ll.Len()
}

// Bytes is the estimated size of the entries held.
func (c *byteLRU) Bytes() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.bytes
}

func (c *byteLRU) evict() {
	for c.ll.Len() > 0 && (c.ll.Len() > c.maxEntries || c.bytes > c.maxBytes) {
		c.remove(c.ll.Back())
	}
}

func (c *byteLRU) remove(el *list.Element) {
	it := c.ll.Remove(el).(*byteLRUItem)
	delete(c.items, it.key)
	c.bytes -= it.size
}

// sweep releases the expired entries, at most once per byteLRUSweepInterval.
func (c *byteLRU) sweep(now time.Time) {
	if now.Sub(c.lastSweep) < byteLRUSweepInterval {
		return
	}
	c.lastSweep = now
	for el := c.ll.Front(); el != nil; {
		next := el.Next()
		if it := el.Value.(*byteLRUItem); !it.expiresAt.IsZero() && now.After(it.expiresAt) {
			c.remove(el)
		}
		el = next
	}
}

// estimateSize approximates the memory a decoded JSON value holds: its strings'
// bytes plus the headers of each string, slice, map entry and interface, and
// the slot groups each non-empty map allocates. It is an estimate for a budget,
// not an exact measure, and errs high.
func estimateSize(v interface{}) int64 {
	const iface, str, slice, mapBase, mapEntry = 16, 16, 24, 48, 32
	switch x := v.(type) {
	case string:
		return str + int64(len(x))
	case map[string]interface{}:
		n := int64(mapBase) + mapGroupBytes(len(x))
		for k, e := range x {
			n += mapEntry + str + int64(len(k)) + iface + estimateSize(e)
		}
		return n
	case []interface{}:
		n := int64(slice)
		for _, e := range x {
			n += iface + estimateSize(e)
		}
		return n
	case []string:
		n := int64(slice)
		for _, e := range x {
			n += str + int64(len(e))
		}
		return n
	}
	return iface
}

// mapGroup is one slot group of a map[string]interface{}: 8 control bytes and 8 slots of a
// string key and an interface value (16 bytes each).
const mapGroup = 8 + 8*(16+16)

// mapGroupBytes is what a map of n entries holds in slot groups. A map allocates its first
// group on its first insert, so a value made of many small maps holds more in groups than in
// entries. Past one group, a map's table keeps at most 7 of every 8 slots full and grows by
// doubling, so this counts the groups of the smallest power of two that holds n at that load.
func mapGroupBytes(n int) int64 {
	if n == 0 {
		return 0
	}
	if n <= 8 {
		return mapGroup
	}
	slots := 8
	for slots*7/8 < n {
		slots *= 2
	}
	return int64(slots/8) * mapGroup
}
