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
	"testing"
	"time"

	"github.com/crossplane/crossplane-runtime/pkg/event"
	monitorContext "github.com/kubevela/pkg/monitor/context"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/oam"
)

// restartTestReconciler is a Reconciler over a fake client holding app, counting status writes.
func restartTestReconciler(t *testing.T, app *v1beta1.Application) (*Reconciler, *int) {
	t.Helper()
	writes := 0
	cli := fake.NewClientBuilder().WithScheme(runsOnceScheme(t)).WithObjects(app).WithStatusSubresource(app).
		WithInterceptorFuncs(interceptor.Funcs{
			SubResourceUpdate: func(ctx context.Context, c client.Client, sub string, obj client.Object, opts ...client.SubResourceUpdateOption) error {
				writes++
				return c.SubResource(sub).Update(ctx, obj, opts...)
			},
		}).Build()
	return &Reconciler{Client: cli, APIReader: cli, Recorder: &recordingRecorder{}}, &writes
}

func restartTestApp(value string, workflow *common.WorkflowStatus) *v1beta1.Application {
	return &v1beta1.Application{
		ObjectMeta: metav1.ObjectMeta{
			Name: "app", Namespace: "default",
			Annotations: map[string]string{oam.AnnotationWorkflowRestart: value},
		},
		Status: common.AppStatus{Workflow: workflow},
	}
}

// reconcileRestart runs the two restart steps of one reconcile on a fresh read of the app. A
// restart that is due replaces status.workflow with a fresh one, which is how rerun is told.
func reconcileRestart(t *testing.T, r *Reconciler, app *v1beta1.Application) restartedState {
	t.Helper()
	current := &v1beta1.Application{}
	require.NoError(t, r.Get(context.Background(), client.ObjectKeyFromObject(app), current))
	ctx := withOriginalApp(context.Background(), current.DeepCopy())
	r.handleWorkflowRestartAnnotation(ctx, current)
	before := current.Status.Workflow
	handler := &AppHandler{currentAppRev: &v1beta1.ApplicationRevision{ObjectMeta: metav1.ObjectMeta{Name: "app-v1"}}}
	r.checkWorkflowRestart(monitorContext.NewTraceContext(ctx, ""), current, handler)
	return restartedState{rerun: current.Status.Workflow != before, app: current}
}

type restartedState struct {
	rerun bool
	app   *v1beta1.Application
}

func finishedRun(ago time.Duration) *common.WorkflowStatus {
	end := metav1.NewTime(time.Now().Add(-ago).Truncate(time.Second))
	return &common.WorkflowStatus{AppRevision: "app-v1", Finished: true, StartTime: metav1.NewTime(end.Add(-time.Second)), EndTime: end}
}

// A stored recurring interval below the minimum (admitted before admission refused one, or by a
// path that skips admission) is treated as the minimum: restarts continue, at most every 10s, and
// one Warning Event per scheduled restart says so, rather than a log line per reconcile.
func TestWorkflowRestartClampsAnIntervalBelowTheMinimum(t *testing.T) {
	for _, value := range []string{"1ns", "5s", "9.999s", "0s", "-1m", "-1ns"} {
		t.Run(value, func(t *testing.T) {
			run := finishedRun(2 * time.Second)
			app := restartTestApp(value, run)
			r, writes := restartTestReconciler(t, app)
			for i := 0; i < 5; i++ {
				got := reconcileRestart(t, r, app)
				require.False(t, got.rerun, "reconcile %d re-ran the workflow", i)
				require.NotNil(t, got.app.Status.WorkflowRestartScheduledAt)
				require.True(t, got.app.Status.WorkflowRestartScheduledAt.Time.Equal(run.EndTime.Add(minWorkflowRestartInterval)),
					"want the restart 10s after the run, got %s", got.app.Status.WorkflowRestartScheduledAt)
			}
			require.Equal(t, 1, *writes, "the clamped schedule is written once")
			events := r.Recorder.(*recordingRecorder).events
			require.Len(t, events, 1, "one Warning Event, not one per reconcile")
			require.Equal(t, event.TypeWarning, events[0].Type)
			require.Contains(t, events[0].Message, value)
			require.Contains(t, events[0].Message, "10s")
		})
	}
}

// Changing the interval while a run is in progress keeps the restart already scheduled; the new
// interval counts from the end of that run.
func TestWorkflowRestartIntervalChangedMidRunKeepsTheSchedule(t *testing.T) {
	app := restartTestApp("1h", &common.WorkflowStatus{AppRevision: "app-v1", StartTime: metav1.NewTime(time.Now().Add(-time.Minute))})
	r, writes := restartTestReconciler(t, app)
	scheduled := reconcileRestart(t, r, app).app.Status.WorkflowRestartScheduledAt
	require.NotNil(t, scheduled)

	current := &v1beta1.Application{}
	require.NoError(t, r.Get(context.Background(), client.ObjectKeyFromObject(app), current))
	current.Annotations[oam.AnnotationWorkflowRestart] = "10m"
	require.NoError(t, r.Update(context.Background(), current))
	got := reconcileRestart(t, r, app)
	require.True(t, got.app.Status.WorkflowRestartScheduledAt.Equal(scheduled), "the schedule moved mid-run")
	require.Equal(t, 1, *writes)

	end := metav1.NewTime(time.Now().Truncate(time.Second))
	got.app.Status.Workflow.Finished = true
	got.app.Status.Workflow.EndTime = end
	require.NoError(t, r.Status().Update(context.Background(), got.app))
	got = reconcileRestart(t, r, app)
	require.True(t, got.app.Status.WorkflowRestartScheduledAt.Time.Equal(end.Add(10*time.Minute)))
	require.Empty(t, r.Recorder.(*recordingRecorder).events, "an interval at or above the minimum emits no Warning")
}

func TestWorkflowRestartAcceptsTheMinimum(t *testing.T) {
	run := finishedRun(2 * time.Second)
	app := restartTestApp(minWorkflowRestartInterval.String(), run)
	r, writes := restartTestReconciler(t, app)
	got := reconcileRestart(t, r, app)
	require.False(t, got.rerun)
	require.NotNil(t, got.app.Status.WorkflowRestartScheduledAt)
	require.True(t, got.app.Status.WorkflowRestartScheduledAt.Time.Equal(run.EndTime.Add(minWorkflowRestartInterval)))
	require.Equal(t, 1, *writes)
}

// While a run is in progress the schedule has no end time to count from; it is set once and
// then left alone, rather than moved to now+interval, and written, on every reconcile.
func TestWorkflowRestartScheduleIsNotRewrittenWhileARunIsInProgress(t *testing.T) {
	app := restartTestApp("5m", &common.WorkflowStatus{AppRevision: "app-v1", StartTime: metav1.NewTime(time.Now().Add(-time.Minute))})
	r, writes := restartTestReconciler(t, app)
	first := reconcileRestart(t, r, app).app.Status.WorkflowRestartScheduledAt
	require.NotNil(t, first)
	for i := 0; i < 3; i++ {
		time.Sleep(10 * time.Millisecond)
		got := reconcileRestart(t, r, app)
		require.True(t, got.app.Status.WorkflowRestartScheduledAt.Equal(first))
	}
	require.Equal(t, 1, *writes)
}

// Status keeps whole seconds, so an interval with a fraction of a second must not make every
// reconcile see a changed schedule.
func TestWorkflowRestartScheduleWithAFractionalIntervalIsWrittenOnce(t *testing.T) {
	app := restartTestApp("10m0.5s", finishedRun(time.Minute))
	r, writes := restartTestReconciler(t, app)
	for i := 0; i < 4; i++ {
		reconcileRestart(t, r, app)
	}
	require.Equal(t, 1, *writes)
}

// The zero RFC3339 time is a timestamp, not an interval: it is a one-time restart whose
// annotation is removed, and a finished run does not schedule another one.
func TestWorkflowRestartZeroTimestampIsOneTime(t *testing.T) {
	app := restartTestApp("0001-01-01T00:00:00Z", finishedRun(time.Minute))
	r, _ := restartTestReconciler(t, app)
	got := reconcileRestart(t, r, app)
	require.NotContains(t, got.app.Annotations, oam.AnnotationWorkflowRestart, "a timestamp is removed after one reconcile")
	// The zero time is stored as no time (metav1.Time encodes it as null), and nothing recurs.
	require.False(t, got.rerun, "the run started after the zero time")
	if at := got.app.Status.WorkflowRestartScheduledAt; at != nil {
		require.True(t, at.Time.IsZero(), "got %s", at)
	}

	stored := &v1beta1.Application{}
	require.NoError(t, r.Get(context.Background(), client.ObjectKeyFromObject(app), stored))
	require.NotContains(t, stored.Annotations, oam.AnnotationWorkflowRestart)
	stored.Status.Workflow = finishedRun(0)
	stored.Status.WorkflowRestartScheduledAt = nil
	require.NoError(t, r.Status().Update(context.Background(), stored))
	got = reconcileRestart(t, r, app)
	require.Nil(t, got.app.Status.WorkflowRestartScheduledAt, "a finished run must not reschedule")
	require.Empty(t, r.Recorder.(*recordingRecorder).events)
}
