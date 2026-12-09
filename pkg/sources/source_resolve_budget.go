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
	"fmt"
	"sync"
)

// resolvedBytesBudget bounds the source values one render holds in its memo
// (sourceResolver.resolved), by estimateSize, the estimate the shared cache budgets with.
//
// A render keeps every value it resolves until it ends, and an Application chooses both how
// many bindings it reads (up to maxSourcesPerApplication, 32) and how large each value is: an
// http-get body up to the 1 MiB response limit decodes to several times that. Without a bound,
// each concurrent render could hold hundreds of MiB.
//
// It is the shared cache's budget, set by the same flag (--source-cache-max-bytes, see
// SetSharedSourceCacheMaxBytes), so that one flag is the escape hatch for both: by default
// 64 MiB, which leaves the controller's 1Gi default limit room for several concurrent renders
// and is far above what configuration-sized values (kilobytes each) reach. estimateSize errs
// high: a structured value counts about 4 to 7 times its JSON size (one large string about
// once, a value made of many small maps up to about 50 times, as its heap does), so 64 MiB
// holds roughly 10 to 15 MiB of typical structured JSON. A variable so tests can
// lower it; set only at startup.
var resolvedBytesBudget = DefaultSourceCacheMaxBytes

// resolvedBudget records which bindings a render's memo has been charged for.
type resolvedBudget struct {
	charged map[string]bool
}

// renderBudget is what one render has charged against resolvedBytesBudget: the values its memo
// holds, the values prefetch keeps until it hands them over, and the reservations of responses
// read but not yet decoded (see fetchReservation). The render's resolver and its prefetch
// sub-resolvers share it, so it is locked.
type renderBudget struct {
	mu   sync.Mutex
	used int64
}

// budgetUsedHook is called with what a render has charged each time the charge grows; nil
// outside tests.
var budgetUsedHook func(used int64)

// settle replaces reserved bytes with size bytes, if what the render then holds fits the
// budget. reserved is given back either way. size 0 only gives back.
func (b *renderBudget) settle(reserved, size int64) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.used -= reserved
	if b.used+size > resolvedBytesBudget {
		return false
	}
	b.used += size
	if size > reserved && budgetUsedHook != nil {
		budgetUsedHook(b.used)
	}
	return true
}

// release gives back n bytes.
func (b *renderBudget) release(n int64) {
	if n == 0 {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.used -= n
}

// held is what the render has charged.
func (b *renderBudget) held() int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.used
}

// charges is the render's budget account, made on first use.
func (r *sourceResolver) charges() *renderBudget {
	if r.budget == nil {
		r.budget = &renderBudget{}
	}
	return r.budget
}

// chargeResolved counts a binding's resolved value against the render's budget, once per
// binding. Over the budget, the value is dropped from the memo, the binding is reported failed,
// and the error fails the render.
func (r *sourceResolver) chargeResolved(name string, values map[string]interface{}) error {
	size, ok := r.admitResolved(name, values, r.resolvedSizes[name])
	if ok {
		return nil
	}
	delete(r.resolved, name)
	_, err := r.fail(name, r.sourceTypes[name], "", r.overBudget(name, fmt.Sprintf("its value (about %d bytes)", size), size), "")
	return err
}

// overBudget is the error for a binding whose charge of size bytes, described by what, does not
// fit what is left of the render's budget.
func (r *sourceResolver) overBudget(name, what string, size int64) error {
	return fmt.Errorf("source %q: %s would bring the resolved source values this render holds to about %d bytes, over the limit of %d bytes; read fewer or smaller sources",
		name, what, r.charges().held()+size, resolvedBytesBudget)
}

// admitResolved charges a binding's value to the render's budget if it fits, or was charged
// already, with no other effect. It returns the value's estimated size. knownSize, when
// positive, is that estimate as the cache computed it when it stored the value; the value is
// walked only without one. What the binding reserved while its responses were read is settled
// into the charge: given back, and the value's own size charged in its place.
func (r *sourceResolver) admitResolved(name string, values map[string]interface{}, knownSize int64) (int64, bool) {
	b := &r.memoBudget
	if b.charged[name] {
		return 0, true
	}
	size := knownSize
	if size <= 0 {
		size = estimateSize(values)
	}
	reserved := r.reservedFor[name]
	delete(r.reservedFor, name)
	if !r.charges().settle(reserved, size) {
		return size, false
	}
	r.markCharged(name)
	return size, true
}

// markCharged records that a binding's value is in the render's budget.
func (r *sourceResolver) markCharged(name string) {
	b := &r.memoBudget
	if b.charged == nil {
		b.charged = map[string]bool{}
	}
	b.charged[name] = true
}

// noteResolvedSize records the size the cache reported with a binding's value; 0 records nothing.
func (r *sourceResolver) noteResolvedSize(name string, size int64) {
	if size <= 0 {
		return
	}
	if r.resolvedSizes == nil {
		r.resolvedSizes = map[string]int64{}
	}
	r.resolvedSizes[name] = size
}
