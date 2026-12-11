/*
Copyright 2023 The KubeVela Authors.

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

package resourcekeeper

import (
	"context"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
)

type contextKey int

const (
	contextPhaseKey contextKey = iota
	contextRecordRefusedKey
)

// WithPhase inject phase into context
func WithPhase(ctx context.Context, phase common.ApplicationPhase) context.Context {
	return context.WithValue(ctx, contextPhaseKey, phase)
}

// PhaseFrom extract phase from context
func PhaseFrom(ctx context.Context) common.ApplicationPhase {
	phase, _ := ctx.Value(contextPhaseKey).(common.ApplicationPhase)
	return phase
}

// WithRecordRefused records whether the owner kept a refusal, at the tracker decode ceiling, of a
// record of its current run (for an Application, a condition written with its workflow's
// status). The keeper notes a refusal on the current tracker too (oam.AnnotationRecordRefused),
// but with a patch of its own that can fail, so a later reconcile may load the tracker without
// it; what the owner keeps with the run's state cannot be lost while the run's failure is kept.
// The garbage collection of a failed run collects no older generation when either says so.
func WithRecordRefused(ctx context.Context, refused bool) context.Context {
	return context.WithValue(ctx, contextRecordRefusedKey, refused)
}

// recordRefused reports what WithRecordRefused recorded.
func recordRefused(ctx context.Context) bool {
	refused, _ := ctx.Value(contextRecordRefusedKey).(bool)
	return refused
}
