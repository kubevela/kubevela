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
	"sync"
	"testing"
	"time"

	"github.com/rivo/tview"
	"github.com/stretchr/testify/assert"
	"k8s.io/client-go/rest"

	"github.com/oam-dev/kubevela/references/cli/top/model"
)

// lifecycleView records Start/Stop calls in a shared log
type lifecycleView struct {
	*tview.Box
	name string
	mu   *sync.Mutex
	log  *[]string
}

func (v *lifecycleView) record(event string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	*v.log = append(*v.log, event+" "+v.name)
}
func (v *lifecycleView) Name() string            { return v.name }
func (v *lifecycleView) Init()                   {}
func (v *lifecycleView) Start()                  { v.record("start") }
func (v *lifecycleView) Stop()                   { v.record("stop") }
func (v *lifecycleView) Hint() []model.MenuHint { return nil }

// Every view that leaves the screen must be stopped (otherwise its
// auto-refresh loop polls the API server forever), and Start/Stop must
// happen in stack order (otherwise a view can be stopped after it was
// started again and is left blank with no refresh).
func TestPageStack_Lifecycle(t *testing.T) {
	app := NewApp(nil, &rest.Config{}, "")
	app.content.Init()
	var mu sync.Mutex
	var log []string
	view := func(name string) model.View {
		return &lifecycleView{Box: tview.NewBox(), name: name, mu: &mu, log: &log}
	}
	events := func() []string {
		// allow for listeners that hand work to goroutines
		time.Sleep(100 * time.Millisecond)
		mu.Lock()
		defer mu.Unlock()
		out := log
		log = nil
		return out
	}
	a, r, c := view("app"), view("resource"), view("cluster")

	app.content.PushView(a)
	app.content.PushView(r)
	app.content.PushView(c)
	assert.Equal(t, []string{"start app", "stop app", "start resource", "stop resource", "start cluster"}, events())

	// cluster view -> resource view (the ClusterView.managedResourceView path)
	app.content.PopView()
	app.content.PopView()
	app.content.PushView(r)
	assert.Equal(t, []string{"stop cluster", "start resource", "stop resource", "start app", "stop app", "start resource"}, events())

	// switching namespace clears the whole stack: every view is stopped and
	// none is restarted on the way down
	app.content.Clear()
	assert.Equal(t, []string{"stop resource", "stop app"}, events())
	assert.True(t, app.content.Empty())
}
