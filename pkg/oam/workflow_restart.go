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

package oam

import (
	"fmt"
	"time"
)

// MinWorkflowRestartInterval is the shortest recurring interval the app.oam.dev/restart-workflow
// annotation may set. Each restart re-runs the whole workflow and writes status several times, so
// a shorter interval, set on a tenant-writable annotation, would keep the controller's workers and
// API budget busy. It matches the controller's minimum per-application resync period, the bound on
// the reconcile-interval annotation.
const MinWorkflowRestartInterval = 10 * time.Second

// WorkflowRestart is a parsed app.oam.dev/restart-workflow value: exactly one of Now (the value
// "true"), At (an RFC3339 timestamp, a one-time restart) or Recurring (a Go duration, Every) is set.
// Every may be below MinWorkflowRestartInterval, zero or negative; Interval gives the one to act on.
type WorkflowRestart struct {
	Now       bool
	At        time.Time
	Recurring bool
	Every     time.Duration
}

// BelowMinimum reports a recurring interval below MinWorkflowRestartInterval.
func (w WorkflowRestart) BelowMinimum() bool {
	return w.Recurring && w.Every < MinWorkflowRestartInterval
}

// Interval is the recurring interval the controller acts on: Every, raised to
// MinWorkflowRestartInterval. A shorter one (zero and negative included) would re-run the
// workflow, or set and clear the schedule, on every reconcile.
func (w WorkflowRestart) Interval() time.Duration {
	if w.BelowMinimum() {
		return MinWorkflowRestartInterval
	}
	return w.Every
}

// CheckMinimum fails for a recurring interval below MinWorkflowRestartInterval. Admission refuses
// such an interval when it is new or changed; the controller clamps a stored one.
func (w WorkflowRestart) CheckMinimum() error {
	if w.BelowMinimum() {
		return fmt.Errorf("a recurring restart interval must be at least %s, got %s", MinWorkflowRestartInterval, w.Every)
	}
	return nil
}

// ParseWorkflowRestart parses an app.oam.dev/restart-workflow value as the controller acts on it.
// It fails only for a value that is neither "true", an RFC3339 timestamp nor a Go duration, which
// the controller ignores; an interval below the minimum parses (see CheckMinimum and Interval).
func ParseWorkflowRestart(value string) (WorkflowRestart, error) {
	if value == "true" {
		return WorkflowRestart{Now: true}, nil
	}
	if at, err := time.Parse(time.RFC3339, value); err == nil {
		return WorkflowRestart{At: at}, nil
	}
	if every, err := time.ParseDuration(value); err == nil {
		return WorkflowRestart{Recurring: true, Every: every}, nil
	}
	return WorkflowRestart{}, fmt.Errorf("invalid value %q: expected \"true\", an RFC3339 timestamp or a duration of at least %s (e.g. \"5m\", \"1h\")", value, MinWorkflowRestartInterval)
}
