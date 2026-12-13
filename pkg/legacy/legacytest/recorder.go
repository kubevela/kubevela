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

// Package legacytest helps tests check what audit mode of a --legacy-* flag reports.
package legacytest

import (
	"context"
	"sync"

	"github.com/crossplane/crossplane-runtime/v2/pkg/event"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/legacy"
)

// Recorded is one Event a Recorder received.
type Recorded struct {
	Object runtime.Object
	Event  event.Event
}

// Recorder is an event.Recorder that keeps every Event it receives.
type Recorder struct {
	mu     sync.Mutex
	events []Recorded
}

// Event implements event.Recorder.
func (r *Recorder) Event(obj runtime.Object, e event.Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, Recorded{Object: obj, Event: e})
}

// WithAnnotations implements event.Recorder.
func (r *Recorder) WithAnnotations(...string) event.Recorder { return r }

// Events returns the Events received so far.
func (r *Recorder) Events() []Recorded {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]Recorded(nil), r.events...)
}

// Application is an Application for a test to audit uses on.
func Application(namespace, name string) *v1beta1.Application {
	return &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name}}
}

// WithApplication records app, and a new Recorder, as the subject of every audited use
// under ctx, as the controller does for the Application it reconciles.
func WithApplication(ctx context.Context, app *v1beta1.Application) (context.Context, *Recorder) {
	rec := &Recorder{}
	return legacy.WithSubject(ctx, rec, app), rec
}

// On returns the messages of the LegacyBehaviour Warning Events received for obj.
func (r *Recorder) On(obj runtime.Object) []string {
	var out []string
	for _, e := range r.Events() {
		if e.Object == obj && e.Event.Type == event.TypeWarning && e.Event.Reason == legacy.ReasonLegacyBehaviour {
			out = append(out, e.Event.Message)
		}
	}
	return out
}
