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

package application

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/oam-dev/kubevela/pkg/utils/subproc"
	webhookutils "github.com/oam-dev/kubevela/pkg/webhook/utils"
	"github.com/oam-dev/kubevela/pkg/webhook/utils/guardtest"
)

// The size above which an Application is rendered first in the bounded child is configurable:
// a lower threshold sends smaller Applications there, and zero sends every Application with
// parameters.
func TestApplicationEvalThresholdIsConfigurable(t *testing.T) {
	h := budgetHandler(budgetShippedDefinition(t, "webservice"))
	guardtest.Enable(t)
	t.Cleanup(func() { webhookutils.SetApplicationEvalThreshold(webhookutils.DefaultApplicationEvalThreshold) })
	require.Equal(t, webhookutils.DefaultApplicationEvalThreshold, webhookutils.ApplicationEvalThreshold())

	webhookutils.SetApplicationEvalThreshold(2048)
	require.Equal(t, 2048, webhookutils.ApplicationEvalThreshold())
	before := subproc.Spawns()
	require.Empty(t, budgetComponentErrors(h, webserviceApp(paddedProps(t, 2048))))
	require.Equal(t, before, subproc.Spawns(), "an Application at the lowered threshold was sent to the child")
	require.Empty(t, budgetComponentErrors(h, webserviceApp(paddedProps(t, 2049))))
	require.Equal(t, before+1, subproc.Spawns(), "an Application over the lowered threshold was not sent to the child")

	webhookutils.SetApplicationEvalThreshold(0)
	before = subproc.Spawns()
	require.Empty(t, budgetComponentErrors(h, webserviceApp(volumesProps(1))))
	require.Equal(t, before+1, subproc.Spawns(), "a threshold of zero sends every Application with parameters to the child")

	webhookutils.SetApplicationEvalThreshold(-1)
	require.Equal(t, webhookutils.DefaultApplicationEvalThreshold, webhookutils.ApplicationEvalThreshold(), "a negative threshold restores the default")
}

// Admission renders at most ApplicationRenderBudget() bytes of Application parameters in-process
// at once. While the budget is taken, a request waits for room and is refused, with a retry
// message, if none frees up in time.
func TestValidateComponentsWaitsForRoomToRender(t *testing.T) {
	h := budgetHandler(budgetShippedDefinition(t, "webservice"))
	prev := subproc.SetEnabled(false)
	t.Cleanup(func() { subproc.SetEnabled(prev) })
	restore := webhookutils.SetApplicationRenderWaitForTest(200 * time.Millisecond)
	t.Cleanup(restore)

	webhookutils.SetApplicationRenderBudget(webhookutils.DefaultApplicationRenderBudget)
	t.Cleanup(func() { webhookutils.SetApplicationRenderBudget(webhookutils.DefaultApplicationRenderBudget) })
	// Taken by small renders: a large one would leave the reserve for this
	// small Application.
	var releases []func()
	var released sync.Once
	release := func() {
		released.Do(func() {
			for _, r := range releases {
				r()
			}
		})
	}
	// A failure below must not leave the budget taken for later tests.
	t.Cleanup(release)
	for i := 0; i < webhookutils.DefaultApplicationRenderBudget/(4<<10); i++ {
		r, err := webhookutils.AcquireApplicationRenderBytes(context.Background(), 4<<10)
		require.NoError(t, err)
		releases = append(releases, r)
	}
	start := time.Now()
	msg := budgetComponentErrors(h, webserviceApp(volumesProps(3)))
	require.Contains(t, msg, webhookutils.ErrApplicationRenderBusy.Error())
	require.Less(t, time.Since(start), 10*time.Second, "the request was held past the wait")

	// Long enough that the request cannot give up before room frees up, however loaded the
	// machine.
	restoreWait := webhookutils.SetApplicationRenderWaitForTest(time.Minute)
	t.Cleanup(restoreWait)
	done := make(chan string, 1)
	go func() { done <- budgetComponentErrors(h, webserviceApp(volumesProps(3))) }()
	time.Sleep(50 * time.Millisecond)
	select {
	case msg := <-done:
		t.Fatalf("the request rendered without room: %q", msg)
	default:
	}
	release()
	select {
	case msg := <-done:
		require.Empty(t, msg, "a request waiting for room renders once room frees up")
	case <-time.After(time.Minute):
		t.Fatal("the request was still waiting after room freed up")
	}
}
