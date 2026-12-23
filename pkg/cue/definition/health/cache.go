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
package health

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"maps"
	"strings"
	"sync"

	"k8s.io/utils/lru"
)

const (
	// resultCacheSize bounds the remembered results, in bytes. Results are short,
	// so it holds tens of thousands. It has to hold one for every component and
	// trait the controller goes round: with less, each is dropped before its turn
	// comes again.
	resultCacheSize = 32 << 20
	// resultOverhead is the most an entry with a few details takes besides its text.
	resultOverhead = 600
	// detailOverhead is what each detail adds to that.
	detailOverhead = 64
)

var results = newResultCache(resultCacheSize)

type resultKey [sha256.Size]byte

// resultCache remembers the results of evaluations by a hash of all they read:
// the live objects, the parameters and the snippets. A change to any of them,
// an object's resourceVersion included, is another key.
type resultCache struct {
	mu         sync.Mutex
	entries    *lru.Cache
	used, size int
	// evaluated is called for each evaluation that is run. Tests count them.
	evaluated func()
}

func newResultCache(size int) *resultCache {
	c := &resultCache{size: size, evaluated: func() {}}
	c.entries = lru.NewWithEvictionFunc(0, func(_ lru.Key, v any) { c.used -= resultSize(v.(*StatusResult)) })
	return c
}

func resultSize(r *StatusResult) int {
	n := resultOverhead + len(r.Message)
	for k, v := range r.Details {
		n += detailOverhead + len(k) + len(v)
	}
	return n
}

func (c *resultCache) get(key resultKey) (*StatusResult, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	v, ok := c.entries.Get(key)
	if !ok {
		return nil, false
	}
	return v.(*StatusResult).clone(), true
}

func (c *resultCache) add(key resultKey, r *StatusResult) {
	n := resultSize(r)
	if n > c.size/4 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.entries.Get(key); ok {
		return
	}
	c.entries.Add(key, r.clone())
	for c.used += n; c.used > c.size; {
		c.entries.RemoveOldest()
	}
}

func (r *StatusResult) clone() *StatusResult {
	out := *r
	out.Details = maps.Clone(r.Details)
	return &out
}

// resultKeyOf is the key of an evaluation. ok is false for one whose result can
// change while all it reads stays the same: kstatus goes by the clock too.
func resultKeyOf(templateContext map[string]interface{}, request *StatusRequest) (key resultKey, ok bool) {
	h := sha256.New()
	write := func(b []byte) {
		// Each part follows its length, so no two inputs run together alike.
		_, _ = h.Write(binary.BigEndian.AppendUint64(nil, uint64(len(b))))
		_, _ = h.Write(b)
	}
	for _, s := range request.chain() {
		if strings.Contains(s.Health, KStatusField) {
			return key, false
		}
		write([]byte(s.Health))
		write([]byte(s.Custom))
		write([]byte(s.Details))
	}
	for _, v := range []interface{}{request.Parameter, templateContext} {
		// The form the evaluation reads them in (formatRuntimeContext).
		b, err := json.Marshal(v)
		if err != nil {
			return key, false
		}
		write(b)
	}
	h.Sum(key[:0])
	return key, true
}
