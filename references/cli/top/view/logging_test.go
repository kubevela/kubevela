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

package view

import (
	"fmt"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	ctrllog "sigs.k8s.io/controller-runtime/pkg/log"
)

// TestMain silences logging before any test starts goroutines, as vela top
// does before it starts the UI. SilenceLogging swaps klog's global logger,
// which would race with goroutines (e.g. a log view's stream) still running
// from an earlier test.
func TestMain(m *testing.M) {
	SilenceLogging()
	os.Exit(m.Run())
}

// TestSilenceLogging checks that the controller-runtime root logger is
// fulfilled. While it is unfulfilled, every derived logger is a delegating
// sink, and the first one used 30s after start prints a
// "log.SetLogger(...) was never called" stack trace to stderr, on top of
// the TUI.
func TestSilenceLogging(t *testing.T) {
	sink := ctrllog.Log.WithName("probe").GetSink()
	assert.NotContains(t, fmt.Sprintf("%T", sink), "delegatingLogSink",
		"controller-runtime logger must be set before the TUI starts")
}
