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
	"github.com/go-logr/logr"
	"k8s.io/klog/v2"
	ctrllog "sigs.k8s.io/controller-runtime/pkg/log"
)

// SilenceLogging discards klog and controller-runtime log output while the
// TUI owns the terminal. Anything written to stderr lands on top of the tview
// screen, and because the terminal is in raw mode it comes out as a garbled
// staircase.
//
// The controller-runtime logger must be set explicitly: if it is still unset
// 30 seconds after process start, the first logger it hands out (for example
// in client.New) prints a "log.SetLogger(...) was never called" stack trace
// to stderr.
func SilenceLogging() {
	null := logr.New(ctrllog.NullLogSink{})
	klog.SetLogger(null)
	ctrllog.SetLogger(null)
}
