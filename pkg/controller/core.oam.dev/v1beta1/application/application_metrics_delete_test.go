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

	"github.com/kubevela/pkg/controller/sharding"
	monitorContext "github.com/kubevela/pkg/monitor/context"
	workflowv1alpha1 "github.com/kubevela/workflow/api/v1alpha1"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	featuregatetesting "k8s.io/component-base/featuregate/testing"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/features"
	"github.com/oam-dev/kubevela/pkg/monitor/metrics"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/resourcekeeper"
)

func seedAppSeries(app *v1beta1.Application) {
	app.Status.Phase = common.ApplicationRunning
	app.Status.Workflow = &common.WorkflowStatus{Phase: workflowv1alpha1.WorkflowStateSucceeded}
	updateHealthMetric(app, true)
	updatePhaseMetrics(app)
}

func resetAppSeries(t *testing.T) {
	t.Helper()
	metrics.ApplicationHealthStatus.Reset()
	metrics.ApplicationPhase.Reset()
	metrics.WorkflowPhase.Reset()
	t.Cleanup(func() {
		metrics.ApplicationHealthStatus.Reset()
		metrics.ApplicationPhase.Reset()
		metrics.WorkflowPhase.Reset()
	})
}

func exportedAppSeries() int {
	return testutil.CollectAndCount(metrics.ApplicationHealthStatus) +
		testutil.CollectAndCount(metrics.ApplicationPhase) +
		testutil.CollectAndCount(metrics.WorkflowPhase)
}

// A deleted Application, found gone when its reconcile starts, leaves no series behind.
func TestDeletedApplicationMetricsAreRemovedWhenNotFound(t *testing.T) {
	resetAppSeries(t)
	gone := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "gone", Namespace: "tenant-a"}}
	live := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "live", Namespace: "tenant-a"}}
	seedAppSeries(gone)
	seedAppSeries(live)
	require.Equal(t, 6, exportedAppSeries())

	cli := fake.NewClientBuilder().WithScheme(runsOnceScheme(t)).Build()
	r := &Reconciler{Client: cli, APIReader: cli, ownWrites: &sync.Map{}}
	_, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(gone)})
	require.NoError(t, err)

	require.Equal(t, 3, exportedAppSeries(), "only the live Application's series remain")
	require.Equal(t, 1, testutil.CollectAndCount(metrics.ApplicationPhase))
}

// gcDoneKeeper reports garbage collection as finished.
type gcDoneKeeper struct {
	resourcekeeper.ResourceKeeper
}

func (gcDoneKeeper) GarbageCollect(context.Context, ...resourcekeeper.GCOption) (bool, []v1beta1.ManagedResource, error) {
	return true, nil, nil
}

// The finalizer path writes the Deleting status, which sets the series again, and then
// removes the finalizer; once the finalizer is gone, so are the series.
func TestDeletedApplicationMetricsAreRemovedWithTheFinalizer(t *testing.T) {
	featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultFeatureGate, features.EnableApplicationStatusMetrics, true)
	resetAppSeries(t)
	now := metav1.Now()
	app := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{
		Name: "deleting", Namespace: "tenant-a", DeletionTimestamp: &now,
		Finalizers: []string{oam.FinalizerResourceTracker},
	}}
	cli := fake.NewClientBuilder().WithScheme(runsOnceScheme(t)).WithObjects(app).WithStatusSubresource(app).Build()
	current := &v1beta1.Application{}
	require.NoError(t, cli.Get(context.Background(), client.ObjectKeyFromObject(app), current))
	seedAppSeries(current)
	require.Equal(t, 3, exportedAppSeries())

	r := &Reconciler{Client: cli, APIReader: cli}
	ctx := monitorContext.NewTraceContext(withOriginalApp(context.Background(), current.DeepCopy()), "")
	handler := &AppHandler{Client: cli, app: current, resourceKeeper: gcDoneKeeper{}}
	end, _, err := r.handleFinalizers(ctx, current, handler)
	require.NoError(t, err)
	require.True(t, end)
	require.NotContains(t, current.Finalizers, oam.FinalizerResourceTracker)
	require.Zero(t, exportedAppSeries())
}

// Under sharding the controller's cache holds only the Applications labelled with its shard ID
// (sharding.BuildCacheWithOptions sets that label selector on the Application informer). When an
// Application is moved to another shard, the API server's watch reports it deleted to this
// shard's informer, its reconcile is queued, and the cache no longer has it: the reconcile finds
// it gone and removes its series, as for a deleted Application. The interceptor stands in for the
// label-selected cache.
func TestApplicationMetricsAreRemovedWhenTheApplicationLeavesTheShard(t *testing.T) {
	resetAppSeries(t)
	const thisShard = "shard-a"
	moved := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "moved", Namespace: "tenant-a",
		Labels: map[string]string{sharding.LabelKubeVelaScheduledShardID: "shard-b"}}}
	seedAppSeries(moved)
	require.Equal(t, 3, exportedAppSeries())

	cli := fake.NewClientBuilder().WithScheme(runsOnceScheme(t)).WithObjects(moved).WithInterceptorFuncs(interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if err := c.Get(ctx, key, obj, opts...); err != nil {
				return err
			}
			if _, isApp := obj.(*v1beta1.Application); isApp && obj.GetLabels()[sharding.LabelKubeVelaScheduledShardID] != thisShard {
				return kerrors.NewNotFound(v1beta1.SchemeGroupVersion.WithResource("applications").GroupResource(), key.Name)
			}
			return nil
		},
	}).Build()
	r := &Reconciler{Client: cli, APIReader: cli, ownWrites: &sync.Map{}}
	_, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(moved)})
	require.NoError(t, err)
	require.Zero(t, exportedAppSeries())
}

// An Application whose controller requirement no longer names this controller is handed to
// another controller: this one still sees it, but stops reconciling it, so it removes its series.
func TestApplicationMetricsAreRemovedWhenTheControllerRequirementMovesAway(t *testing.T) {
	resetAppSeries(t)
	app := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "handed-over", Namespace: "tenant-a",
		Annotations: map[string]string{oam.AnnotationControllerRequirement: "v9.9.9"}}}
	seedAppSeries(app)
	require.Equal(t, 3, exportedAppSeries())

	cli := fake.NewClientBuilder().WithScheme(runsOnceScheme(t)).WithObjects(app).Build()
	r := &Reconciler{Client: cli, APIReader: cli, ownWrites: &sync.Map{}, options: options{controllerVersion: "v1.10.0"}}
	_, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(app)})
	require.NoError(t, err)
	require.Zero(t, exportedAppSeries())
}

// When the finalizer-removing Update fails, the Application still exists and will be
// reconciled again, so its series stay and the error is returned.
func TestApplicationMetricsAreKeptWhenTheFinalizerUpdateFails(t *testing.T) {
	featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultFeatureGate, features.EnableApplicationStatusMetrics, true)
	resetAppSeries(t)
	now := metav1.Now()
	app := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{
		Name: "deleting", Namespace: "tenant-a", DeletionTimestamp: &now,
		Finalizers: []string{oam.FinalizerResourceTracker},
	}}
	updateErr := kerrors.NewConflict(v1beta1.SchemeGroupVersion.WithResource("applications").GroupResource(), app.Name, nil)
	cli := fake.NewClientBuilder().WithScheme(runsOnceScheme(t)).WithObjects(app).WithStatusSubresource(app).
		WithInterceptorFuncs(interceptor.Funcs{
			Update: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
				if _, isApp := obj.(*v1beta1.Application); isApp {
					return updateErr
				}
				return c.Update(ctx, obj, opts...)
			},
		}).Build()
	current := &v1beta1.Application{}
	require.NoError(t, cli.Get(context.Background(), client.ObjectKeyFromObject(app), current))
	seedAppSeries(current)
	require.Equal(t, 3, exportedAppSeries())

	r := &Reconciler{Client: cli, APIReader: cli}
	ctx := monitorContext.NewTraceContext(withOriginalApp(context.Background(), current.DeepCopy()), "")
	handler := &AppHandler{Client: cli, app: current, resourceKeeper: gcDoneKeeper{}}
	end, _, err := r.handleFinalizers(ctx, current, handler)
	require.True(t, end)
	require.ErrorIs(t, err, updateErr)
	require.Equal(t, 3, exportedAppSeries(), "the series stay while the Application remains")
}

// A terminating Application without the controller's finalizer is not reconciled again until
// it is gone, so its series are removed there rather than left until the NotFound reconcile.
func TestApplicationMetricsAreRemovedForATerminatingApplicationWithoutTheFinalizer(t *testing.T) {
	resetAppSeries(t)
	now := metav1.Now()
	app := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{
		Name: "terminating", Namespace: "tenant-a", DeletionTimestamp: &now, Finalizers: []string{"someone-else/finalizer"},
	}}
	seedAppSeries(app)
	require.Equal(t, 3, exportedAppSeries())
	cli := fake.NewClientBuilder().WithScheme(runsOnceScheme(t)).WithObjects(app).Build()
	r := &Reconciler{Client: cli, APIReader: cli}
	ctx := monitorContext.NewTraceContext(context.Background(), "")
	end, _, err := r.handleFinalizers(ctx, app, &AppHandler{Client: cli, app: app})
	require.NoError(t, err)
	require.True(t, end)
	require.Zero(t, exportedAppSeries())
}
