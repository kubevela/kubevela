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
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestParseWorkflowRestart(t *testing.T) {
	at, _ := time.Parse(time.RFC3339, "2025-01-15T14:30:00Z")
	for value, want := range map[string]WorkflowRestart{
		"true":                 {Now: true},
		"2025-01-15T14:30:00Z": {At: at},
		"10s":                  {Every: 10 * time.Second, Recurring: true},
		"5m":                   {Every: 5 * time.Minute, Recurring: true},
		"1h30m":                {Every: 90 * time.Minute, Recurring: true},
	} {
		got, err := ParseWorkflowRestart(value)
		require.NoError(t, err, value)
		require.Equal(t, want, got, value)
	}
	// An interval below the minimum parses (the controller clamps it, admission refuses it when
	// new) and reports itself as below the minimum.
	for value, every := range map[string]time.Duration{
		"9s":     9 * time.Second,
		"9.999s": 9999 * time.Millisecond,
		"500ms":  500 * time.Millisecond,
		"0s":     0,
		"-1m":    -time.Minute,
	} {
		got, err := ParseWorkflowRestart(value)
		require.NoError(t, err, value)
		require.Equal(t, WorkflowRestart{Every: every, Recurring: true}, got, value)
		require.True(t, got.BelowMinimum(), value)
		require.Equal(t, MinWorkflowRestartInterval, got.Interval(), value)
		require.ErrorContains(t, got.CheckMinimum(), "at least 10s", value)
	}
	for _, value := range []string{"true", "2025-01-15T14:30:00Z", "10s", "1h"} {
		got, err := ParseWorkflowRestart(value)
		require.NoError(t, err, value)
		require.False(t, got.BelowMinimum(), value)
		require.NoError(t, got.CheckMinimum(), value)
	}
	for _, value := range []string{"", "True", "yes", "5", "2025-01-15 14:30:00"} {
		_, err := ParseWorkflowRestart(value)
		require.ErrorContains(t, err, "expected", value)
	}
	require.Equal(t, 10*time.Second, MinWorkflowRestartInterval)
}
