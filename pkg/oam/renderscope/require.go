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
	"fmt"
	"sync/atomic"

	"github.com/oam-dev/kubevela/pkg/oam"
)

// scopeRequired is set in vela-core, where every kube call a CUE provider
// makes belongs to an Application's render or workflow and so carries a
// render scope.
var scopeRequired atomic.Bool

// SetScopeRequired sets whether CheckUnscoped refuses kube calls that carry no
// render scope. vela-core sets it at startup; the CLI, which runs VelaQL views
// and offline renders with the user's own credentials, does not.
func SetScopeRequired(on bool) { scopeRequired.Store(on) }

// ScopeRequired reports whether a render scope is required.
func ScopeRequired() bool { return scopeRequired.Load() }

// CheckUnscoped decides a kube call that has no render scope recorded in ctx:
// allowed when ctx has a scope (the caller confines it) or no scope is
// required, refused otherwise. what describes the call for the message.
// --legacy-cross-namespace-reads (reads) and --legacy-cross-namespace-writes
// (writes) can keep the old behaviour.
func CheckUnscoped(ctx context.Context, access Access, what string) error {
	if _, ok := From(ctx); ok || !ScopeRequired() {
		return nil
	}
	mode, flag := LegacyCrossNamespaceReads, FlagCrossNamespaceReads
	if access == Write {
		mode, flag = LegacyCrossNamespaceWrites, FlagCrossNamespaceWrites
	}
	return mode.Check(ctx, nil, nil, flag,
		fmt.Sprintf("kube %s of %s outside an Application render is not allowed in vela-core", access, what))
}

// RequirePlatform refuses a call unless the definition whose template makes it
// is platform tier: the source being resolved, when there is one, else the
// definition being rendered or the step being run. A source whose namespace
// was not recorded is refused. With no scope in ctx the call is the CLI's own,
// allowed unless a scope is required. what names the call for the message.
func RequirePlatform(ctx context.Context, what string) error {
	s, ok := From(ctx)
	if !ok {
		if ScopeRequired() {
			return fmt.Errorf("%s is not available outside an Application render in vela-core", what)
		}
		return nil
	}
	caller := s.Definition
	if s.Reader != (DefinitionRef{}) {
		caller = s.Reader
	}
	if TierOf(caller.Namespace) == TierPlatform {
		return nil
	}
	return fmt.Errorf("%s may not call %s: only definitions installed in %s may", caller.describe(), what, oam.SystemDefinitionNamespace)
}
