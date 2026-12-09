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

// Package readbudget lets the caller of a CUE compile charge what a provider has read before
// the provider hands it to CUE.
//
// A provider that reads from outside the process (an HTTP response, say) holds the bytes it
// read and nothing more; the cost comes once CUE parses them, at many times their size. A
// caller that bounds that cost sets a Reserver on the compile's context, and the provider
// calls Reserve with the bytes it read, before returning them. Without a Reserver, Reserve
// does nothing.
package readbudget

import "context"

// Reserver is asked for room for n bytes a provider has read. An error refuses them, and the
// provider returns it instead of the bytes.
type Reserver func(ctx context.Context, n int64) error

type reserverKey struct{}

// WithReserver returns a context whose providers reserve what they read with r.
func WithReserver(ctx context.Context, r Reserver) context.Context {
	return context.WithValue(ctx, reserverKey{}, r)
}

// Reserve asks the context's Reserver for room for n bytes read, and returns its refusal.
// Without one it returns nil.
func Reserve(ctx context.Context, n int64) error {
	r, ok := ctx.Value(reserverKey{}).(Reserver)
	if !ok || r == nil {
		return nil
	}
	return r(ctx, n)
}
