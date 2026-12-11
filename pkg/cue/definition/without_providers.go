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

package definition

import (
	"context"

	"cuelang.org/go/cue"
	upstreamcuex "github.com/kubevela/pkg/cue/cuex"

	velacuex "github.com/oam-dev/kubevela/pkg/cue/cuex"
)

type withoutProvidersKey struct{}

// WithoutProviderFunctions marks ctx so that the engines' Complete compiles
// templates without resolving provider functions: a call is left unresolved
// instead of being made, and a trait's processing.http request is not made
// either. The bounded admission evaluator renders
// an Application's components this way, in a child that must make no requests
// and has no cluster access.
func WithoutProviderFunctions(ctx context.Context) context.Context {
	return context.WithValue(ctx, withoutProvidersKey{}, true)
}

// withoutProviders reports a ctx marked by WithoutProviderFunctions.
func withoutProviders(ctx context.Context) bool {
	return ctx != nil && ctx.Value(withoutProvidersKey{}) == true
}

// CompileWorkload compiles src with the workload compiler, resolving provider
// functions unless ctx is marked by WithoutProviderFunctions.
func CompileWorkload(ctx context.Context, src string) (cue.Value, error) {
	return compileWorkload(ctx, src)
}

// compileWorkload compiles src with the workload compiler, resolving provider
// functions unless ctx is marked by WithoutProviderFunctions.
func compileWorkload(ctx context.Context, src string) (cue.Value, error) {
	if withoutProviders(ctx) {
		return velacuex.WorkloadCompiler.Get().CompileStringWithOptions(ctx, src, upstreamcuex.DisableResolveProviderFunctions{})
	}
	return velacuex.WorkloadCompiler.Get().CompileString(ctx, src)
}
