/*
Copyright 2022 The KubeVela Authors.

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
	"context"
	"testing"
	"time"

	"github.com/rivo/tview"
	"github.com/stretchr/testify/assert"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"

	"github.com/oam-dev/kubevela/pkg/utils/common"
	"github.com/oam-dev/kubevela/references/cli/top/model"
)

func TestTopologyView(t *testing.T) {
	testEnv := &envtest.Environment{
		ControlPlaneStartTimeout: time.Minute * 3,
		ControlPlaneStopTimeout:  time.Minute,
		UseExistingCluster:       ptr.To(false),
	}
	cfg, err := testEnv.Start()
	assert.NoError(t, err)
	defer func() {
		assert.NoError(t, testEnv.Stop())
	}()

	testClient, err := client.New(cfg, client.Options{Scheme: common.Scheme})
	assert.NoError(t, err)
	app := NewApp(testClient, cfg, "")
	assert.Equal(t, len(app.Components()), 4)

	ctx := context.Background()
	ctx = context.WithValue(ctx, &model.CtxKeyAppName, "app")
	ctx = context.WithValue(ctx, &model.CtxKeyNamespace, "default")

	view := NewTopologyView(ctx, app)
	topologyView, ok := (view).(*TopologyView)
	assert.Equal(t, ok, true)

	t.Run("init", func(t *testing.T) {
		topologyView.Init()
		assert.NotEmpty(t, topologyView.metricsInstance)
		assert.Equal(t, topologyView.GetTitle(), "[ Topology ]")
		assert.Equal(t, topologyView.GetBorderColor(), topologyView.app.config.Theme.Border.Table.Color())
	})

	t.Run("hint", func(t *testing.T) {
		assert.Equal(t, len(topologyView.Hint()), 3)
	})

	t.Run("start", func(t *testing.T) {
		// Start loads in the background; Update loads synchronously
		topologyView.Update(func() {})
		assert.Equal(t, topologyView.metricsInstance.HasFocus(), false)
		assert.Equal(t, topologyView.appTopologyInstance.HasFocus(), true)
		assert.Equal(t, topologyView.resourceTopologyInstance.HasFocus(), false)
		topologyView.switchTopology(nil)
		assert.Equal(t, topologyView.appTopologyInstance.HasFocus(), false)
		assert.Equal(t, topologyView.resourceTopologyInstance.HasFocus(), true)
		assert.Equal(t, topologyView.appTopologyInstance.GetTitle(), "[ App ]")
		assert.Equal(t, topologyView.resourceTopologyInstance.GetTitle(), "[ Resource ]")
		assert.Equal(t, topologyView.appTopologyInstance.GetBorderColor(), topologyView.app.config.Theme.Border.Table.Color())
		assert.Equal(t, topologyView.resourceTopologyInstance.GetBorderColor(), topologyView.app.config.Theme.Border.Table.Color())
	})

	t.Run("start and stop", func(t *testing.T) {
		// the background load hands its result to the UI loop; without a
		// running loop it would block forever
		loop := newUILoop()
		delivered := make(chan struct{}, 8)
		topologyView.queueUpdate = func(f func()) *tview.Application {
			delivered <- struct{}{}
			return loop.queue(f)
		}
		onUI := func(f func()) {
			done := make(chan struct{})
			loop.queue(func() { f(); close(done) })
			<-done
		}

		var oldRun context.Context
		onUI(func() { topologyView.Start(); oldRun = topologyView.run })
		onUI(topologyView.Stop)
		assert.Error(t, oldRun.Err(), "Stop must end the view's refresh loop")
		select {
		case <-delivered:
		case <-time.After(10 * time.Second):
			t.Fatal("the background load never finished")
		}

		// a tick queued by the stopped run must not reload the restarted view
		onUI(topologyView.Start)
		var before, after uint64
		onUI(func() {
			before = topologyView.generation
			topologyView.refresh(oldRun)
			after = topologyView.generation
		})
		assert.Equal(t, before, after)
		onUI(topologyView.Stop)
	})

}
