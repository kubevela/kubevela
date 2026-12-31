/*
Copyright 2021 The KubeVela Authors.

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
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"time"

	appvalidation "github.com/oam-dev/kubevela/pkg/webhook/core.oam.dev/v1beta1/application"

	"github.com/crossplane/crossplane-runtime/v2/pkg/event"
	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	"github.com/pkg/errors"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"k8s.io/apiserver/pkg/util/feature"
	"k8s.io/client-go/util/workqueue"
	"k8s.io/klog/v2"
	"k8s.io/utils/strings/slices"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	ctrlEvent "sigs.k8s.io/controller-runtime/pkg/event"
	ctrlHandler "sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/kubevela/pkg/cel/template"
	monitorContext "github.com/kubevela/pkg/monitor/context"
	pkgmulticluster "github.com/kubevela/pkg/multicluster"
	workflowv1alpha1 "github.com/kubevela/workflow/api/v1alpha1"
	wfContext "github.com/kubevela/workflow/pkg/context"
	"github.com/kubevela/workflow/pkg/executor"
	wffeatures "github.com/kubevela/workflow/pkg/features"
	wfhttp "github.com/kubevela/workflow/pkg/providers/http"
	wflegacyhttp "github.com/kubevela/workflow/pkg/providers/legacy/http"

	ctrlrec "github.com/kubevela/pkg/controller/reconciler"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/condition"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	velatypes "github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/appfile"
	"github.com/oam-dev/kubevela/pkg/appkeeper"
	"github.com/oam-dev/kubevela/pkg/auth"
	"github.com/oam-dev/kubevela/pkg/componentdispatch"
	common2 "github.com/oam-dev/kubevela/pkg/controller/common"
	core "github.com/oam-dev/kubevela/pkg/controller/core.oam.dev"
	"github.com/oam-dev/kubevela/pkg/cue/cuex/providers/helm"
	"github.com/oam-dev/kubevela/pkg/cue/cuex/providers/velaconfig"
	"github.com/oam-dev/kubevela/pkg/features"
	"github.com/oam-dev/kubevela/pkg/legacy"
	"github.com/oam-dev/kubevela/pkg/monitor/metrics"
	"github.com/oam-dev/kubevela/pkg/multicluster"
	"github.com/oam-dev/kubevela/pkg/oam"
	oamutil "github.com/oam-dev/kubevela/pkg/oam/util"
	"github.com/oam-dev/kubevela/pkg/resourcekeeper"
	"github.com/oam-dev/kubevela/pkg/scopecatalog"
	"github.com/oam-dev/kubevela/pkg/scopeconfine"
	"github.com/oam-dev/kubevela/pkg/workflow"
	oamprovidertypes "github.com/oam-dev/kubevela/pkg/workflow/providers/types"
	"github.com/oam-dev/kubevela/version"
)

const (
	errUpdateApplicationFinalizer = "cannot update application finalizer"
)

const (
	// baseWorkflowBackoffWaitTime is the time to wait gc check
	baseGCBackoffWaitTime = 3000 * time.Millisecond

	// minPerAppResyncPeriod is the minimum reconciliation interval that can be
	// set via the per-application annotation to prevent excessive API server load.
	minPerAppResyncPeriod = 10 * time.Second
)

var (
	// EnableResourceTrackerDeleteOnlyTrigger optimize ResourceTracker mutate event trigger by only receiving deleting events
	EnableResourceTrackerDeleteOnlyTrigger = true
)

// Reconciler reconciles an Application object
type Reconciler struct {
	client.Client
	Scheme   *runtime.Scheme
	Recorder event.Recorder
	// APIReader reads Applications from the API server, past the cache. Without it a reconcile
	// trusts the cache, and a status write that conflicts is not retried.
	APIReader client.Reader
	// ClusterReader reads past the cache from the cluster a context names, as reads of
	// dispatched Components must. Without it they go through APIReader, which reads the hub.
	ClusterReader client.Reader
	// ComponentReconcilerTimeout is how long a dispatched Component may wait for vela-agent
	// before its Application reports it; defaultComponentReconcilerTimeout when zero.
	ComponentReconcilerTimeout time.Duration
	// ComponentAgentRenderInterval is the least time between renders of an Application waiting
	// on vela-agent; defaultComponentAgentRenderInterval when zero.
	ComponentAgentRenderInterval time.Duration
	// ComponentAgentHealthInterval is how often such an Application reads its Components between
	// renders; defaultComponentAgentHealthInterval when zero.
	ComponentAgentHealthInterval time.Duration
	// agentWaits is what each Application waiting on vela-agent waits on, by namespaced name;
	// nil reads no Component between renders.
	agentWaits *sync.Map
	// ComponentKeys signs the Components dispatched for Applications that opt in
	// (oam.AnnotationDispatch), and opens what vela-agent sealed. Nil when Component
	// dispatch is off.
	ComponentKeys ComponentKeys
	// componentKeysNamespace holds the signing keys Secret, watched so that a new active key
	// re-signs every dispatched Application's Components.
	componentKeysNamespace string
	options
	// ownWrites holds, per existing Application, the resourceVersion of the last copy a reconcile
	// finished with, its own status write included. Nil turns the read-your-writes check off.
	ownWrites *sync.Map
}

type options struct {
	appRevisionLimit     int
	concurrentReconciles int
	ignoreAppNoCtrlReq   bool
	controllerVersion    string
}

// +kubebuilder:rbac:groups=core.oam.dev,resources=applications,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=core.oam.dev,resources=applications/status,verbs=get;update;patch

// Reconcile process app event
// nolint:gocyclo
func (r *Reconciler) Reconcile(ctx context.Context, req ctrl.Request) (res ctrl.Result, retErr error) {
	ctx, cancel := ctrlrec.NewReconcileContext(ctx)
	defer cancel()
	logCtx := monitorContext.NewTraceContext(ctx, "").AddTag("application", req.String(), "controller", "application")
	if !debugLogEnabled() {
		logCtx.V(int(common2.LogDebug))
	}
	logDebug(logCtx, "Start reconcile application")
	defer logCtx.Commit("End reconcile application")
	start := time.Now()
	app := new(v1beta1.Application)
	if err := r.Get(ctx, client.ObjectKey{
		Name:      req.Name,
		Namespace: req.Namespace,
	}, app); err != nil {
		if !kerrors.IsNotFound(err) {
			logCtx.Error(err, "get application")
		} else {
			auth.ForgetIdentityBinding(req.Namespace, req.Name)
			deleteApplicationMetrics(req.Name, req.Namespace)
			r.forgetAgentWait(req.NamespacedName)
			if r.ownWrites != nil {
				r.ownWrites.Delete(req.NamespacedName)
			}
		}
		return r.result(client.IgnoreNotFound(err)).ret()
	}
	fresh, err := r.readOwnWrites(ctx, app)
	if err != nil {
		if !kerrors.IsNotFound(err) {
			logCtx.Error(err, "get application")
		} else {
			deleteApplicationMetrics(req.Name, req.Namespace)
		}
		return r.result(client.IgnoreNotFound(err)).ret()
	}
	app = fresh
	// The identity's signature must be for this Application and this spec. Checked here, on
	// the spec as stored, before policy transforms or a pinned revision change it in memory. The
	// verdict holds for every identity read until the next reconcile checks again, also once a
	// status write has decoded the stored signature back into app; the stored Application is
	// not changed.
	auth.CheckIdentityBinding(app)
	defer r.recordOwnWrite(app)
	defer func() {
		logCtx.Info("Reconciled application", "phase", app.Status.Phase,
			"requeueAfter", res.RequeueAfter.String(), "duration", time.Since(start).String(), "failed", retErr != nil)
	}()
	ctx = withOriginalApp(ctx, app)
	if ctrlrec.IsPaused(app) {
		return ctrl.Result{}, nil
	}

	if !r.matchControllerRequirement(app) {
		logCtx.Info("skip app: not match the controller requirement of app")
		// Another controller owns it now; the series this one exported for it would otherwise
		// stay until this controller restarts.
		deleteApplicationMetrics(app.Name, app.Namespace)
		return ctrl.Result{}, nil
	}
	if r.waitOnlyOnAgent(ctx, app) {
		return ctrl.Result{RequeueAfter: r.agentHealthInterval()}, nil
	}

	timeReporter := timeReconcile(app)
	defer timeReporter()

	logCtx.AddTag("resource_version", app.ResourceVersion).AddTag("generation", app.Generation)
	ctx = oamutil.SetNamespaceInCtx(ctx, app.Namespace)
	// Providers that read on the Application's behalf, vela/velaconfig among them, keep to its
	// namespace by this, whichever definition calls them.
	ctx = velaconfig.WithConsumerNamespace(ctx, app.Namespace)
	// Providers that act for the Application (vela/helm installs as its user) take it from here,
	// never from a template's parameters.
	ctx = auth.WithApplicationIdentity(ctx, app)
	// A use of an old behaviour that a --legacy-* flag at audit keeps, anywhere in this
	// reconcile (render, workflow step, provider, dispatch), is reported as a Warning Event
	// on this Application and logged with its name.
	ctx = legacy.WithSubject(ctx, r.Recorder, app)
	// Under authentication the user it runs as, which a cross-namespace config read is reviewed for.
	if feature.DefaultMutableFeatureGate.Enabled(features.AuthenticateApplication) {
		ctx = velaconfig.WithConsumerUser(ctx, auth.GetUserInfoInAnnotation(&app.ObjectMeta))
	}
	logCtx.SetContext(ctx)
	setVelaVersion(app)
	logCtx.AddTag("publish_version", app.GetAnnotations()[oam.AnnotationPublishVersion])

	appParser := appfile.NewApplicationParser(appfile.WithCarriedDefinitions(r.Client, app))
	handler, err := NewAppHandler(logCtx, r, app)
	if err != nil {
		return r.endWithNegativeCondition(logCtx, app, condition.ReconcileError(err), common.ApplicationStarting)
	}

	// Handle workflow restart requests - converts annotation to status field. A terminating
	// Application has no workflow left to restart, and the admission webhook refuses the update.
	if app.GetDeletionTimestamp() == nil {
		r.handleWorkflowRestartAnnotation(ctx, app)
	}

	endReconcile, result, err := r.handleFinalizers(logCtx, app, handler)
	if err != nil {
		if app.GetDeletionTimestamp() == nil {
			return r.endWithNegativeCondition(logCtx, app, condition.ReconcileError(err), common.ApplicationStarting)
		}
		return result, err
	}
	if endReconcile {
		return result, nil
	}

	// A retired definition stops the whole Application before anything
	// renders, so nothing is dispatched or collected and what it deployed
	// keeps running. Deletion is handled above and still goes ahead.
	retired, err := retiredDefinitionsIn(logCtx, r.Client, app)
	if err != nil {
		return r.endWithNegativeCondition(logCtx, app, condition.ReconcileError(err), common.ApplicationStarting)
	}
	if len(retired) > 0 {
		err := fmt.Errorf("uses retired definitions: %s; it is not reconciled until they are removed, and what it deployed keeps running", strings.Join(retired, ", "))
		r.Recorder.Event(app, event.Warning("DefinitionRetired", err))
		cond := condition.ErrorCondition(definitionsActiveCondition, err)
		cond.Reason = "DefinitionRetired"
		return r.endWithNegativeCondition(logCtx, app, cond, common.ApplicationUnhealthy)
	}
	// The condition appears once a retired definition stops the
	// Application, and turns True once none does.
	if app.Status.GetCondition(definitionsActiveCondition).Status == corev1.ConditionFalse {
		app.Status.SetConditions(condition.ReadyCondition(definitionsActiveCondition))
	}

	// Workflow CUE the webhook refuses as too deep to compile is refused here too, before
	// anything reads it, for an Application stored without admission.
	if errs := appvalidation.ValidateCUEDepth(app); len(errs) > 0 {
		return r.endWithCUEDepthErrors(logCtx, app, errs)
	}

	// Apply Application-scoped policy transforms
	logCtx, err = handler.ApplyApplicationScopeTransforms(logCtx, app)
	if err != nil {
		logCtx.Error(err, "Failed to apply Application-scoped policy transforms")
		return r.endWithNegativeCondition(logCtx, app, condition.ReconcileError(err), common.ApplicationStarting)
	}

	// Update Application metadata (labels/annotations) if policies modified them
	// This is safe because metadata changes don't trigger new ApplicationRevisions
	if err := handler.UpdateApplicationMetadata(logCtx, app); err != nil {
		logCtx.Error(err, "Failed to update Application metadata from policies")
		// Non-fatal error - continue with reconciliation
	}

	r.emitPolicyEvents(app)
	r.emitPendingPolicyUpdates(app, handler.pendingPolicyUpdates)
	r.emitIgnoredNamespaceGlobals(app)
	r.emitIgnoredGlobalSkip(app)
	for _, warning := range policyConfigWarnings(handler.policyResults) {
		r.Recorder.Event(app, event.Warning("PolicySettingIgnored", errors.New(warning)))
	}
	for _, warning := range policyOutputWarnings(handler.policyResults) {
		r.Recorder.Event(app, event.Warning("PolicyOutputIgnored", errors.New(warning)))
	}

	appFile, err := r.generateAppFile(logCtx, appParser, app, handler)
	if err != nil {
		r.Recorder.Event(app, event.Warning(velatypes.ReasonFailedParse, err))
		return r.endWithNegativeCondition(logCtx, app, condition.ErrorCondition("Parsed", err), common.ApplicationRendering)
	}
	if errs := renderedCUEDepth(app, appFile); len(errs) > 0 {
		return r.endWithCUEDepthErrors(logCtx, app, errs)
	}
	if err := r.permitAndRecordRedirects(logCtx, app, appFile.ReplacedTypes()); err != nil {
		r.Recorder.Event(app, event.Warning(velatypes.ReasonFailedParse, err))
		return r.endWithNegativeCondition(logCtx, app, condition.ErrorCondition("Parsed", err), common.ApplicationRendering)
	}
	appFile.SourceCacheStore = newConfigAPISourceCacheStore(r.Client, sourceTemplateRefsByType(logCtx, r.Client, appFile)).forConsumer(app.Namespace)
	app.Status.SetConditions(condition.ReadyCondition("Parsed"))
	r.recordRestrictionViolations(app, appvalidation.RestrictionViolations(logCtx, r.Client, app))
	r.Recorder.Event(app, event.Normal(velatypes.ReasonParsed, velatypes.MessageParsed))

	if err := handler.PrepareCurrentAppRevision(logCtx, appFile); err != nil {
		logCtx.Error(err, "Failed to prepare app revision")
		r.Recorder.Event(app, event.Warning(velatypes.ReasonFailedRevision, err))
		return r.endWithNegativeCondition(logCtx, app, condition.ErrorCondition("Revision", err), common.ApplicationRendering)
	}

	if err := handler.FinalizeAndApplyAppRevision(logCtx); err != nil {
		logCtx.Error(err, "Failed to apply app revision")
		r.Recorder.Event(app, event.Warning(velatypes.ReasonFailedRevision, err))
		return r.endWithNegativeCondition(logCtx, app, condition.ErrorCondition("Revision", err), common.ApplicationRendering)
	}

	logDebug(logCtx, "Successfully prepare current app revision", "revisionName", handler.currentAppRev.Name,
		"revisionHash", handler.currentRevHash, "isNewRevision", handler.isNewRevision)
	app.Status.SetConditions(condition.ReadyCondition("Revision"))
	r.Recorder.Event(app, event.Normal(velatypes.ReasonRevisoned, velatypes.MessageRevisioned))

	if err := handler.UpdateAppLatestRevisionStatus(logCtx, r.patchStatus); err != nil {
		logCtx.Error(err, "Failed to update application status")
		return r.endWithNegativeCondition(logCtx, app, condition.ReconcileError(err), common.ApplicationRendering)
	}
	logDebug(logCtx, "Successfully apply application revision")

	if err := handler.KeepRevisionTracker(logCtx); err != nil {
		logCtx.Error(err, "Failed to keep the revision's resource tracker")
		return r.endWithNegativeCondition(logCtx, app, condition.ReconcileError(err), common.ApplicationRendering)
	}

	if err := handler.ApplyPolicies(logCtx, appFile); err != nil {
		logCtx.Error(err, "[handle ApplyPolicies]")
		r.Recorder.Event(app, event.Warning(velatypes.ReasonFailedApply, err))
		return r.endWithNegativeCondition(logCtx, app, condition.ErrorCondition(common.PolicyCondition.String(), errors.WithMessage(err, "ApplyPolices")), common.ApplicationPolicyGenerating)
	}
	app.Status.SetConditions(condition.ReadyCondition(common.PolicyCondition.String()))
	r.Recorder.Event(app, event.Normal(velatypes.ReasonPolicyGenerated, velatypes.MessagePolicyGenerated))

	// Check if workflow needs restart (combines scheduled restart + revision-based restart)
	r.checkWorkflowRestart(logCtx, app, handler)
	handler.keepStepSourceReads()

	workflowInstance, runners, err := handler.GenerateApplicationSteps(logCtx, app, appParser, appFile)
	if err != nil {
		logCtx.Error(err, "[handle workflow]")
		r.Recorder.Event(app, event.Warning(velatypes.ReasonFailedWorkflow, err))
		return r.endWithNegativeCondition(logCtx, app, condition.ErrorCondition(common.WorkflowCondition.String(), err), common.ApplicationWorkflowFailed)
	}
	app.Status.SetConditions(condition.ReadyCondition(common.RenderCondition.String()))
	r.Recorder.Event(app, event.Normal(velatypes.ReasonRendered, velatypes.MessageRendered))

	workflowExecutor := executor.New(workflowInstance)
	authCtx := logCtx.Fork("execute application workflow")
	defer authCtx.Commit("finish execute application workflow")
	authCtx = auth.MonitorContextWithUserInfo(authCtx, app)
	tBeginWorkflowExecution := time.Now()
	workflowState, err := workflowExecutor.ExecuteRunners(authCtx, runners)
	metrics.AppReconcileStageDurationHistogram.WithLabelValues("execute-workflow").Observe(time.Since(tBeginWorkflowExecution).Seconds())
	// Before any status write that follows, so the run's failure is never written without it.
	handler.reportRecordRefusal(&app.Status)
	if err != nil {
		logCtx.Error(err, "[handle workflow]")
		r.Recorder.Event(app, event.Warning(velatypes.ReasonFailedWorkflow, err))
		return r.endWithNegativeCondition(logCtx, app, condition.ErrorCondition(common.WorkflowCondition.String(), err), common.ApplicationRunningWorkflow)
	}

	handler.addServiceStatus(false, app.Status.Services...)
	app.Status.Services = handler.services

	handler.addAppliedResource(true, app.Status.AppliedResources...)
	app.Status.AppliedResources = handler.appliedResources

	// One row per declared binding, gathered from every surface that resolved one
	// so far. Set here because the suspending and terminated paths return before
	// evalStatus, and the workflow's own apply-component steps have already
	// rendered by this point.
	app.Status.Sources = handler.sourceStatusList()
	app.Status.Dependencies = appFile.Dependencies

	// Remove services[] entries for components that no longer exist in spec
	filteredServices, componentsRemoved := filterRemovedComponentsFromStatus(
		app.Spec.Components,
		app.Status.Services,
	)
	app.Status.Services = filteredServices
	handler.services = filteredServices

	if componentsRemoved {
		logCtx.Info("Removed deleted components from status")
	}

	workflowUpdated := app.Status.Workflow.Message != "" && workflowInstance.Status.Message == ""
	workflowInstance.Status.Phase = workflowState
	app.Status.Workflow = workflow.ConvertWorkflowStatus(workflowInstance.Status, app.Status.Workflow.AppRevision)
	app.Status.Workflow.Dependencies = workflow.WithStepReads(app.Status.Workflow.Dependencies, handler.stepReads)
	app.Status.Workflow.Ref = resolvedWorkflowRef(appFile)
	logDebug(logCtx, fmt.Sprintf("Workflow return state=%s", workflowState))
	postDispatchApplied := false
	// releaseErr ends an otherwise successful reconcile with an error, so the
	// release is retried with the work queue's backoff rather than at the resync.
	var releaseErr error
	applyPostDispatchTraits := func() error {
		if postDispatchApplied || !feature.DefaultMutableFeatureGate.Enabled(features.MultiStageComponentApply) {
			return nil
		}
		if err := handler.delivery().applyPostDispatch(logCtx, appParser, appFile); err != nil {
			logCtx.Error(err, "Failed to apply PostDispatch traits")
			r.Recorder.Event(app, event.Warning(velatypes.ReasonFailedApply, err))
			return err
		}
		app.Status.AppliedResources = handler.appliedResources
		postDispatchApplied = true
		return nil
	}
	switch workflowState {
	case workflowv1alpha1.WorkflowStateSuspending:
		if err := applyPostDispatchTraits(); err != nil {
			return r.endWithNegativeCondition(logCtx, app, condition.ReconcileError(err), common.ApplicationWorkflowSuspending)
		}
		if duration := workflowExecutor.GetSuspendBackoffWaitTime(); duration > 0 {
			_, err = r.gcResourceTrackers(logCtx, handler, common.ApplicationWorkflowSuspending, false, workflowUpdated)
			return r.result(err).requeue(duration).ret()
		}
		if !workflow.IsFailedAfterRetry(app) || !feature.DefaultMutableFeatureGate.Enabled(wffeatures.EnableSuspendOnFailure) {
			r.handoverAndStateKeep(logCtx, handler, appParser, appFile, app)
		}
		return r.gcResourceTrackers(logCtx, handler, common.ApplicationWorkflowSuspending, false, workflowUpdated)
	case workflowv1alpha1.WorkflowStateTerminated:
		if workflowInstance.Status.EndTime.IsZero() {
			r.doWorkflowFinish(logCtx, app, handler, workflowState)
		}
		return r.gcResourceTrackers(logCtx, handler, common.ApplicationWorkflowTerminated, false, workflowUpdated)
	case workflowv1alpha1.WorkflowStateFailed:
		if workflowInstance.Status.EndTime.IsZero() {
			r.doWorkflowFinish(logCtx, app, handler, workflowState)
		}
		return r.gcResourceTrackers(logCtx, handler, common.ApplicationWorkflowFailed, false, workflowUpdated)
	case workflowv1alpha1.WorkflowStateExecuting:
		if err := applyPostDispatchTraits(); err != nil {
			return r.endWithNegativeCondition(logCtx, app, condition.ReconcileError(err), common.ApplicationRunningWorkflow)
		}
		_, err = r.gcResourceTrackers(logCtx, handler, common.ApplicationRunningWorkflow, false, workflowUpdated)
		backoff := workflowExecutor.GetBackoffWaitTime()
		if err == nil {
			backoff = r.requeueOnAgent(app, handler, backoff)
		}
		return r.result(err).requeue(backoff).ret()
	case workflowv1alpha1.WorkflowStateSucceeded:
		if workflowInstance.Status.EndTime.IsZero() {
			r.doWorkflowFinish(logCtx, app, handler, workflowState)
		}
		if err := releasePendingDefinitions(logCtx, r.Client, app); err != nil {
			logCtx.Error(err, "cannot release the addon's pending definitions")
			releaseErr = err
		}
		if err := recordInstalledVersion(logCtx, r.Client, app); err != nil {
			logCtx.Error(err, "cannot record the addon's installed version")
		}
	case workflowv1alpha1.WorkflowStateSkipped:
		if err := applyPostDispatchTraits(); err != nil {
			return r.endWithNegativeCondition(logCtx, app, condition.ReconcileError(err), common.ApplicationRunningWorkflow)
		}
		return r.result(nil).requeue(workflowExecutor.GetBackoffWaitTime()).ret()
	default:
	}

	// Rebuild appliedResources from the ResourceTracker now that the workflow has finished
	// dispatching. The RT is the authoritative source
	app.Status.AppliedResources = handler.resourceKeeper.GetAppliedResources()

	var phase = common.ApplicationRunning
	isHealthy := evalStatus(logCtx, handler, appFile, appParser)
	// Again, now evalStatus has re-rendered every component for its health check.
	// On a succeeded workflow that render is the only one this reconcile performs,
	// so the earlier call above saw an empty accumulator and reported every
	// binding Unused.
	app.Status.Sources = handler.sourceStatusList()
	if !isHealthy {
		phase = common.ApplicationUnhealthy
	}

	// Apply PostDispatch traits for healthy components if not already done in workflow requeue branch
	if err := applyPostDispatchTraits(); err != nil {
		// The workflow is done, so a PostDispatch trait that fails leaves the
		// app unhealthy, not running.
		app.Status.Services = handler.services
		return r.endWithNegativeCondition(logCtx, app, condition.ReconcileError(err), common.ApplicationUnhealthy)
	}

	// Re-resolve source values and refresh the ResourceTracker for opted-in
	// components whose sources changed. The workflow does not re-run once it has
	// succeeded, so without this a re-resolved source value never reaches the
	// stored manifest and StateKeep below would keep re-applying the stale one.
	r.refreshSourceDrivenComponents(logCtx, handler, appParser, appFile, app)
	// Likewise for changed policy data on an unchanged revision (apply-data-changes).
	r.refreshPolicyData(logCtx, handler, appParser, appFile, app)

	// A PostDispatch trait or a refresh held back on a component read leaves its
	// component unhealthy, saying why, until the read can be answered.
	if handler.readsWaiting {
		app.Status.Services = handler.services
		phase = common.ApplicationUnhealthy
	}

	r.handoverAndStateKeep(logCtx, handler, appParser, appFile, app)

	opts := []resourcekeeper.GCOption{
		resourcekeeper.RevisionLimitGCOption(r.appRevisionLimit),
	}
	if DisableAllApplicationRevision {
		opts = append(opts, resourcekeeper.DisableRevisionGCOption{})
	}
	if DisableAllComponentRevision {
		opts = append(opts, resourcekeeper.DisableGCComponentRevisionOption{})
	}

	if _, _, err := handler.resourceKeeper.GarbageCollect(logCtx, opts...); err != nil {
		logCtx.Error(err, "Failed to run garbage collection")
		r.Recorder.Event(app, event.Warning(velatypes.ReasonFailedGC, err))
		return r.endWithNegativeCondition(logCtx, app, condition.ReconcileError(err), phase)
	}
	logDebug(logCtx, "Successfully garbage collect")
	r.Recorder.Event(app, event.Normal(velatypes.ReasonDeployed, velatypes.MessageDeployed))
	// Use Update instead of Patch when components were removed to properly clear status arrays
	result, gcErr := r.gcResourceTrackers(logCtx, handler, phase, true, componentsRemoved)
	if gcErr == nil && releaseErr != nil {
		return ctrl.Result{}, releaseErr
	}
	// Nothing else requeues a finished workflow before the resync, so a
	// PostDispatch trait still waiting on its output is checked sooner.
	if gcErr == nil && feature.DefaultMutableFeatureGate.Enabled(features.MultiStageComponentApply) {
		resync := r.result(nil).forApp(app).defaultResync
		wait := postDispatchWait(handler.services, postDispatchTraitTypes(appFile),
			app.Status.Workflow.EndTime.Time, time.Now(), resync)
		if wait > 0 && wait < result.RequeueAfter {
			result.RequeueAfter = wait
		}
	}
	return result, gcErr
}

// refreshSourceDrivenComponents re-resolves source values and re-dispatches
// components whose consumed source values changed, so the ResourceTracker holds
// the current desired state before StateKeep enforces it.
//
// It exists because a succeeded workflow short-circuits: the apply-component
// step does not run again, so nothing re-dispatches and StateKeep keeps pushing
// the manifest that was stored when the workflow last ran. Note that the
// component is nonetheless re-rendered on every reconcile - evalStatus above
// runs checkComponentHealth, which renders through the same
// prepareWorkloadAndManifests and resolves the same sources. What is missing is
// the dispatch, not the render, so this repeats a render already performed a
// few lines earlier. Reusing that result would make the refresh close to free
// and is worth doing; the one case it would not cover is an Application whose
// policy manages its own health checks, where evalStatus returns early and
// renders nothing at all.
//
// A no-op unless the Application declares sources, at least one binding has
// autoUpdate on, and no publishVersion pin freezes it. The per-source-hash gate
// inside the component dispatcher then suppresses the re-apply when nothing
// actually changed.
func (r *Reconciler) refreshSourceDrivenComponents(logCtx monitorContext.Context, handler *AppHandler, appParser *appfile.Parser, af *appfile.Appfile, app *v1beta1.Application) {
	if ok, reason := sourceRefreshEnabled(app, sourceAutoUpdateDefault()); !ok {
		klog.V(2).InfoS("skipping source refresh", "app", klog.KObj(app), "reason", reason)
		return
	}
	// Which components read a source (by name).
	compByName := make(map[string]common.ApplicationComponent, len(app.Spec.Components))
	for _, comp := range app.Spec.Components {
		if componentConsumesSource(comp) {
			compByName[comp.Name] = comp
		}
	}
	if len(compByName) == 0 {
		return
	}
	r.reapplyComponents(logCtx, handler, appParser, af, app, compByName)
}

// reapplyComponents re-applies every placed instance of the given components outside the
// workflow, and prunes what each no longer renders. It reports whether every component was
// re-applied and judged in full.
func (r *Reconciler) reapplyComponents(logCtx monitorContext.Context, handler *AppHandler, appParser *appfile.Parser, af *appfile.Appfile, app *v1beta1.Application, compByName map[string]common.ApplicationComponent) bool {
	complete := true
	apply := handler.applyComponentFunc(appParser, af)
	rendered, incomplete := renderedForPrune(logCtx, app, compByName, apply,
		func(comp string, cluster string, err error) {
			logCtx.Error(err, "failed to refresh component", "component", comp, "cluster", cluster)
			r.Recorder.Event(app, event.Warning(velatypes.ReasonFailedApply, err))
		})

	// Reap what a component no longer renders. Garbage collection cannot: it
	// recycles whole ResourceTrackers, and a tracker is retired only when a new
	// ApplicationRevision supersedes it. Refresh deliberately mints no revision,
	// so a component whose rendered set shrank - most visibly when a source value
	// feeds a resource name - would otherwise leave the difference running.
	//
	// All-or-nothing per component. A partial view of what a component renders
	// would make a transient render error look like a deletion, so a component
	// with any failed placement is skipped entirely and retried next reconcile.
	//
	if !handler.delivery().prunesOnRefresh() {
		return len(incomplete) == 0
	}
	for name, keep := range rendered {
		if _, partial := incomplete[name]; partial {
			logCtx.Info("skipping prune, the rendered set is incomplete", "component", name)
			complete = false
			continue
		}
		pruned, err := handler.resourceKeeper.PruneComponentResources(logCtx, name, keep)
		if err != nil {
			logCtx.Error(err, "failed to prune resources the component no longer renders", "component", name)
			r.Recorder.Event(app, event.Warning(velatypes.ReasonFailedGC, err))
			complete = false
			continue
		}
		for _, mr := range pruned {
			logCtx.Info("pruned a resource the component no longer renders",
				"component", name, "kind", mr.Kind, "name", mr.Name, "namespace", mr.Namespace, "cluster", mr.Cluster)
			r.Recorder.Event(app, event.Normal(velatypes.ReasonApplied,
				fmt.Sprintf("pruned %s %s/%s, no longer rendered by component %s", mr.Kind, mr.Namespace, mr.Name, name)))
		}
	}
	return complete && len(incomplete) == 0
}

// renderedForPrune re-applies every placed instance of each source-reading
// component and reports what each one renders, alongside the components whose
// report was incomplete and must therefore not be pruned against.
//
// Re-applied per placed instance because status.Services carries the resolved
// cluster and namespace for each component, honouring topology and override
// policies. The per-source-hash gate in the dispatcher makes this a no-op unless
// a consumed value actually changed.
func renderedForPrune(logCtx monitorContext.Context, app *v1beta1.Application,
	compByName map[string]common.ApplicationComponent, apply oamprovidertypes.ComponentApply,
	onErr func(component, cluster string, err error)) (map[string][]*unstructured.Unstructured, map[string]struct{}) {
	seen := map[string]struct{}{}
	// rendered accumulates what each component renders across every placement, so
	// a component placed in two clusters is judged on the union rather than on
	// whichever placement happened to come last.
	rendered := map[string][]*unstructured.Unstructured{}
	incomplete := map[string]struct{}{}
	for _, svc := range app.Status.Services {
		comp, ok := compByName[svc.Name]
		if !ok {
			continue
		}
		key := svc.Name + "/" + svc.Cluster + "/" + svc.Namespace
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		workload, traits, _, waiting, err := apply(logCtx, comp, nil, svc.Cluster, svc.Namespace)
		if waiting != "" {
			// Not applied yet, and not failed: nothing to judge its render by.
			incomplete[comp.Name] = struct{}{}
			continue
		}
		if err != nil {
			onErr(comp.Name, svc.Cluster, err)
			incomplete[comp.Name] = struct{}{}
			continue
		}
		// An apply that returns nothing at all did not finish. It reports no
		// error when the dispatcher found the component unhealthy - which a
		// freshly created workload always is, being zero replicas ready - and
		// every other early return carries one. Either way it has told us
		// nothing about what this component renders, and pruning against an
		// empty set would delete everything the component owns.
		//
		// That was not hypothetical: it deleted the workload, which made the
		// component unhealthy for good, which made the next reconcile do it
		// again.
		//
		// Declining to prune costs nothing. A component reaches "renders
		// nothing" only by skipping its workload, which only a manageWorkload
		// trait does, which is a change to spec.components[].traits - and a spec
		// change mints an ApplicationRevision, so the ResourceTracker is retired
		// by revision garbage collection, which owns that case. A source value
		// cannot get a component here, because it cannot alter the trait list.
		// Verified against a cluster: with a manageWorkload trait rendering no
		// object, this guard declined ten times and the workload was still
		// collected, by the revision path.
		if workload == nil && len(traits) == 0 {
			logCtx.Info("skipping prune, the component reported nothing to keep",
				"component", comp.Name, "cluster", svc.Cluster)
			incomplete[comp.Name] = struct{}{}
			continue
		}
		if workload != nil {
			rendered[comp.Name] = append(rendered[comp.Name], workload)
		}
		rendered[comp.Name] = append(rendered[comp.Name], traits...)
	}
	return rendered, incomplete
}

// sourceAutoUpdateDefault is the controller-wide default applied to an
// Application that says nothing about source-driven re-dispatch.
func sourceAutoUpdateDefault() bool {
	return feature.DefaultMutableFeatureGate.Enabled(features.EnableSourceAutoUpdate)
}

// sourceRefreshEnabled reports whether out-of-band source refresh should run for
// this Application, and says why when it should not.
//
// defaultOn is the controller-wide default applied to a binding that expresses
// no opinion of its own.
//
// A publishVersion pin freezes what the default turned on, as it freezes a
// pinned helmchart valuesFrom revision (see the fingerprint gate in
// workflow.go). A binding that says autoUpdate: true asked for live data by
// name and stays live; VelaUX pins every Application it deploys.
func sourceRefreshEnabled(app *v1beta1.Application, defaultOn bool) (bool, string) {
	if len(app.Spec.Sources) == 0 {
		return false, "no sources declared"
	}
	pinned := metav1.HasAnnotation(app.ObjectMeta, oam.AnnotationPublishVersion)
	if len(autoUpdatingSources(app.Spec.Sources, defaultOn, pinned)) == 0 {
		if pinned && len(autoUpdatingSources(app.Spec.Sources, defaultOn, false)) > 0 {
			return false, "publishVersion is set, so the Application is pinned; set autoUpdate: true on a binding to keep it live"
		}
		return false, "no source has autoUpdate enabled"
	}
	return true, ""
}

// componentConsumesSource reports whether a component or any of its traits reads
// a source in its properties.
func componentConsumesSource(comp common.ApplicationComponent) bool {
	if rawReadsSource(comp.Properties) {
		return true
	}
	for _, tr := range comp.Traits {
		if rawReadsSource(tr.Properties) {
			return true
		}
	}
	return false
}

func rawReadsSource(raw *runtime.RawExtension) bool {
	if raw == nil || len(raw.Raw) == 0 {
		return false
	}
	// A substring check on the delimiter is a cheap pre-filter; anything that
	// carries it is decoded and walked properly below. The escape `$$(` is a
	// literal, not an expression, so the pre-filter over-selects rather than
	// under-selects - which is the safe direction for a refresh gate.
	if !strings.Contains(string(raw.Raw), "$(") {
		return false
	}
	var decoded interface{}
	if err := json.Unmarshal(raw.Raw, &decoded); err != nil {
		return false
	}
	return template.HasExpression(decoded)
}

// refreshPolicyData brings changed policy output to the app's resources without a new revision,
// for policies with apply-data-changes on. Changed labels and annotations are written to the
// stored manifests, which StateKeep then applies. Changed context re-applies the components, as a
// source refresh does. A publishVersion pin holds both until it moves, a failing mandatory global
// until it renders, and nothing runs while Application-scoped policies are off.
func (r *Reconciler) refreshPolicyData(logCtx monitorContext.Context, handler *AppHandler, appParser *appfile.Parser, af *appfile.Appfile, app *v1beta1.Application) {
	if !policyContextTracked() || metav1.HasAnnotation(app.ObjectMeta, oam.AnnotationPublishVersion) || handler.heldByGlobalPolicy != nil {
		return
	}
	r.refreshPolicyMetadata(logCtx, handler, app)
	r.refreshPolicyContext(logCtx, handler, appParser, af, app)
}

// policyContextTracked reports whether policy context is tracked on ResourceTrackers: only while
// Application-scoped policies, which global policies also need, are on.
func policyContextTracked() bool {
	return feature.DefaultMutableFeatureGate.Enabled(features.EnableApplicationScopedPolicies)
}

// recordPolicyContextHash records the policy context the app's components were applied with. A
// held reconcile renders no policy context, so it leaves the recorded hash as it is.
func (r *Reconciler) recordPolicyContextHash(logCtx monitorContext.Context, handler *AppHandler) {
	if !policyContextTracked() || handler.heldByGlobalPolicy != nil {
		return
	}
	if err := handler.resourceKeeper.SetPolicyContextHash(logCtx, encodePolicyContextHashes(handler.contextHashes)); err != nil {
		logCtx.Error(err, "Failed to record policy context hash")
	}
}

func (r *Reconciler) refreshPolicyContext(logCtx monitorContext.Context, handler *AppHandler, appParser *appfile.Parser, af *appfile.Appfile, app *v1beta1.Application) {
	current := encodePolicyContextHashes(handler.contextHashes)
	recorded, ok := handler.resourceKeeper.PolicyContextHash()
	if !ok {
		// A tracker with no hash recorded takes what is running now, without re-applying, so
		// an upgrade leaves running apps as they are.
		if err := handler.resourceKeeper.SetPolicyContextHash(logCtx, current); err != nil {
			logCtx.Error(err, "Failed to record policy context hash")
		}
		return
	}
	if recorded == current || !contextRefreshNeeded(app, decodePolicyContextHashes(recorded), handler.contextHashes, handler.policyResults, handler.recordedPolicySettings) {
		return
	}
	compByName := make(map[string]common.ApplicationComponent, len(app.Spec.Components))
	for _, comp := range app.Spec.Components {
		compByName[comp.Name] = comp
	}
	handler.forceRedispatch = true
	complete := r.reapplyComponents(logCtx, handler, appParser, af, app, compByName)
	handler.forceRedispatch = false
	if !complete {
		return // retried on the next reconcile
	}
	logCtx.Info("Re-applied components for changed policy context")
	if err := handler.resourceKeeper.SetPolicyContextHash(logCtx, current); err != nil {
		logCtx.Error(err, "Failed to record policy context hash")
	}
}

// refreshPolicyMetadata writes changed policy metadata onto the recorded manifests of dispatched
// resources. Keys the Application filters from inheritance are left out, since render never
// passes them down: a resource carrying one set it itself.
func (r *Reconciler) refreshPolicyMetadata(logCtx monitorContext.Context, handler *AppHandler, app *v1beta1.Application) {
	labelKeys, annotationKeys := appfile.FilteredLabelKeys(app.Annotations), appfile.FilteredAnnotationKeys(app.Annotations)
	removed := resourcekeeper.MetadataRemoval{
		Labels:      withoutKeys(handler.dataRemovedMetadata.Labels, labelKeys),
		Annotations: withoutKeys(handler.dataRemovedMetadata.Annotations, annotationKeys),
	}
	changed, err := handler.resourceKeeper.RefreshRecordedMetadata(logCtx,
		withoutKeys(handler.dataLabels, labelKeys), withoutKeys(handler.dataAnnotations, annotationKeys), removed)
	if err != nil {
		logCtx.Error(err, "Failed to refresh policy metadata on dispatched resources")
		r.Recorder.Event(app, event.Warning(velatypes.ReasonFailedApply, err))
		return
	}
	if changed {
		logCtx.Info("Refreshed policy metadata on dispatched resources")
	}
	if !handler.dataRemovedMetadata.Empty() {
		if err := handler.clearPendingRemovals(logCtx, app); err != nil {
			logCtx.Error(err, "Failed to clear applied policy metadata removals")
		}
	}
}

// withoutKeys returns a copy of values without keys.
func withoutKeys(values map[string]string, keys []string) map[string]string {
	if len(values) == 0 {
		return values
	}
	out := maps.Clone(values)
	for _, k := range keys {
		delete(out, k)
	}
	return out
}

// stateKeepCondition reports whether drifted resources could be put back.
const stateKeepCondition = "StateKeep"

// handoverCondition reports a change of dispatch mode still in progress, and what it waits on.
const handoverCondition condition.ConditionType = "Handover"

// handoverAndStateKeep finishes what it can of a change of dispatch mode, then keeps state, so
// state keep applies only what the Application still owns. The Handover condition says what is
// left, including Components whose tombstones state keep found still waiting.
func (r *Reconciler) handoverAndStateKeep(logCtx monitorContext.Context, handler *AppHandler, appParser *appfile.Parser, af *appfile.Appfile, app *v1beta1.Application) {
	inProgress, waits, err := handler.completeHandover(logCtx, appParser, af)
	if err != nil {
		logCtx.Error(err, "Failed to complete a change of dispatch mode")
		r.Recorder.Event(app, event.Warning(velatypes.ReasonFailedGC, err))
	}
	if err := handler.delivery().resign(logCtx, appParser, af); err != nil {
		logCtx.Error(err, "Failed to sign Components with the active key")
		r.Recorder.Event(app, event.Warning(velatypes.ReasonFailedApply, err))
	}
	r.stateKeep(logCtx, handler, app)

	var previous *condition.Condition
	for i := range app.Status.Conditions {
		if app.Status.Conditions[i].Type == handoverCondition {
			previous = &app.Status.Conditions[i]
		}
	}
	if previous != nil && previous.Status != corev1.ConditionTrue {
		waits = append(waits, handler.tombstoneWaits...)
	}
	switch {
	case inProgress || err != nil || len(waits) > 0:
		message := strings.Join(waits, "; ")
		if message == "" {
			message = "moving resources to their new owner"
		}
		app.Status.SetConditions(condition.Condition{Type: handoverCondition, Status: corev1.ConditionFalse,
			Reason: "InProgress", Message: message, LastTransitionTime: metav1.Now()})
	case previous != nil:
		app.Status.SetConditions(condition.Condition{Type: handoverCondition, Status: corev1.ConditionTrue,
			Reason: "Complete", LastTransitionTime: metav1.Now()})
	}
}

func (r *Reconciler) stateKeep(logCtx monitorContext.Context, handler *AppHandler, app *v1beta1.Application) {
	if feature.DefaultMutableFeatureGate.Enabled(features.ApplyOnce) {
		return
	}
	t := time.Now()
	defer func() {
		metrics.AppReconcileStageDurationHistogram.WithLabelValues("state-keep").Observe(time.Since(t).Seconds())
	}()
	if err := handler.resourceKeeper.StateKeep(logCtx); err != nil {
		logCtx.Error(err, "Failed to run prevent-configuration-drift")
		r.Recorder.Event(app, event.Warning(velatypes.ReasonFailedStateKeep, err))
		recordStateKeep(&app.Status, err)
		return
	}
	recordStateKeep(&app.Status, nil)
}

// recordStateKeep sets the StateKeep condition from the latest repair. An
// Application whose repairs never failed carries no such condition.
func recordStateKeep(status *common.AppStatus, err error) {
	if err != nil {
		status.SetConditions(condition.ErrorCondition(stateKeepCondition, err))
		return
	}
	if status.GetCondition(stateKeepCondition).Status == corev1.ConditionFalse {
		status.SetConditions(condition.ReadyCondition(stateKeepCondition))
	}
}

func (r *Reconciler) gcResourceTrackers(logCtx monitorContext.Context, handler *AppHandler, phase common.ApplicationPhase, gcOutdated bool, isUpdate bool) (ctrl.Result, error) {
	subCtx := logCtx.Fork("gc_resourceTrackers", monitorContext.DurationMetric(func(v float64) {
		metrics.AppReconcileStageDurationHistogram.WithLabelValues("gc-rt").Observe(v)
	}))
	defer subCtx.Commit("finish gc resourceTrackers")

	statusUpdater := r.patchStatus
	if isUpdate {
		statusUpdater = r.updateStatus
	}
	// Every reconcile that settles on a phase writes it here, so this is where
	// Ready follows the phase. A deletion still in progress overrides it below.
	handler.app.Status.SetConditions(readyCondition(&handler.app.Status, phase))

	options := []resourcekeeper.GCOption{
		resourcekeeper.RevisionLimitGCOption(r.appRevisionLimit),
	}
	if DisableAllApplicationRevision {
		options = append(options, resourcekeeper.DisableRevisionGCOption{})
	}
	if DisableAllComponentRevision {
		options = append(options, resourcekeeper.DisableGCComponentRevisionOption{})
	}
	if !gcOutdated {
		options = append(options,
			resourcekeeper.DisableMarkStageGCOption{},
			resourcekeeper.DisableGCComponentRevisionOption{},
			resourcekeeper.DisableLegacyGCOption{},
			resourcekeeper.DisableRevisionGCOption{},
		)
	}

	gcCtx := resourcekeeper.WithFailedRun(logCtx, phase == common.ApplicationWorkflowFailed)
	gcCtx = resourcekeeper.WithRecordRefused(gcCtx, recordRefusedIn(&handler.app.Status))
	finished, waiting, err := handler.resourceKeeper.GarbageCollect(gcCtx, options...)
	if err != nil {
		logCtx.Error(err, "Failed to gc resourcetrackers")
		cond := condition.Deleting()
		cond.Message = fmt.Sprintf("error encountered during garbage collection: %s", err.Error())
		handler.app.Status.SetConditions(cond)
		return r.result(statusUpdater(logCtx, handler.app, phase)).forApp(handler.app).ret()
	}
	clearStaleSyncedError(&handler.app.Status)
	if !finished {
		logDebug(logCtx, "GarbageCollecting resourcetrackers unfinished")
		cond := condition.Deleting()
		if len(waiting) > 0 {
			cond.Message = fmt.Sprintf("Waiting for %s to delete. (At least %d resources are deleting.)", waiting[0].DisplayName(), len(waiting))
		}
		if len(handler.tombstoneWaits) > 0 {
			cond.Message = handler.tombstoneWaits[0]
			r.Recorder.Event(handler.app, event.Normal(velatypes.ReasonWaitingForTombstone, handler.tombstoneWaits[0]))
		}
		handler.app.Status.SetConditions(cond)
		now := time.Now()
		original, _ := originalAppFrom(logCtx)
		return r.result(statusUpdater(logCtx, handler.app, phase)).requeue(gcWaitBackoffTime(gcWaitingSince(original, now), now)).ret()
	}
	logDebug(logCtx, "GarbageCollected resourcetrackers")
	return r.result(statusUpdater(logCtx, handler.app, phase)).forApp(handler.app).ret()
}

// clearStaleSyncedError replaces a Synced=False an earlier reconcile left with Synced=True. Every
// error that sets Synced=False (a tracker past the decode ceiling among them) ends its reconcile
// before the trackers are collected, so a reconcile that has collected them is past it, and the
// old message would say the Application is still stuck. An Application with no Synced condition
// gains none.
func clearStaleSyncedError(status *common.AppStatus) {
	if status.GetCondition(condition.TypeSynced).Status == corev1.ConditionFalse {
		status.SetConditions(condition.ReconcileSuccess())
	}
}

type reconcileResult struct {
	time.Duration
	err           error
	defaultResync time.Duration
}

func (r *reconcileResult) requeue(d time.Duration) *reconcileResult {
	r.Duration = d
	return r
}

// forApp overrides the default resync period with the per-application value
// parsed from the AnnotationReconcileInterval annotation, if present and valid.
func (r *reconcileResult) forApp(app *v1beta1.Application) *reconcileResult {
	if app == nil || app.Annotations == nil {
		return r
	}
	v, ok := app.Annotations[oam.AnnotationReconcileInterval]
	if !ok {
		return r
	}
	d, err := time.ParseDuration(v)
	switch {
	case err != nil:
		klog.Warningf("ignoring invalid %s annotation %q on application %s/%s, using global default",
			oam.AnnotationReconcileInterval, v, app.Namespace, app.Name)
	case d < minPerAppResyncPeriod:
		klog.Warningf("ignoring %s annotation %q below minimum %s on application %s/%s, using global default",
			oam.AnnotationReconcileInterval, v, minPerAppResyncPeriod, app.Namespace, app.Name)
	default:
		r.defaultResync = d
	}
	return r
}

func (r *reconcileResult) ret() (ctrl.Result, error) {
	if r.Duration.Seconds() != 0 {
		return ctrl.Result{RequeueAfter: r.Duration}, r.err
	} else if r.err != nil {
		return ctrl.Result{}, r.err
	}
	return ctrl.Result{RequeueAfter: r.defaultResync}, nil
}

func (r *reconcileResult) end(endReconcile bool) (bool, ctrl.Result, error) {
	ret, err := r.ret()
	return endReconcile, ret, err
}

func (r *Reconciler) result(err error) *reconcileResult {
	return &reconcileResult{err: err, defaultResync: common2.ApplicationReSyncPeriod}
}

// NOTE Because resource tracker is cluster-scoped resources, we cannot garbage collect them
// by setting application(namespace-scoped) as their owners.
// We must delete all resource trackers related to an application through finalizer logic.
func (r *Reconciler) handleFinalizers(ctx monitorContext.Context, app *v1beta1.Application, handler *AppHandler) (bool, ctrl.Result, error) {
	if app.ObjectMeta.DeletionTimestamp.IsZero() {
		if !meta.FinalizerExists(app, oam.FinalizerResourceTracker) {
			subCtx := ctx.Fork("handle-finalizers", monitorContext.DurationMetric(func(v float64) {
				metrics.AppReconcileStageDurationHistogram.WithLabelValues("add-finalizer").Observe(v)
			}))
			defer subCtx.Commit("finish add finalizers")
			meta.AddFinalizer(app, oam.FinalizerResourceTracker)
			subCtx.Info("Register new finalizer for application", "finalizer", oam.FinalizerResourceTracker)
			return r.result(errors.Wrap(r.Client.Update(ctx, app), errUpdateApplicationFinalizer)).end(true)
		}
	} else {
		if slices.Contains(app.GetFinalizers(), oam.FinalizerResourceTracker) {
			subCtx := ctx.Fork("handle-finalizers", monitorContext.DurationMetric(func(v float64) {
				metrics.AppReconcileStageDurationHistogram.WithLabelValues("remove-finalizer").Observe(v)
			}))
			defer subCtx.Commit("finish remove finalizers")
			rootRT, currentRT, historyRTs, crRT, err := appkeeper.ListApplicationResourceTrackers(ctx, r.Client, app)
			if err != nil {
				return r.result(err).end(true)
			}
			result, err := r.gcResourceTrackers(ctx, handler, common.ApplicationDeleting, true, true)
			if err != nil {
				return true, result, err
			}
			if rootRT == nil && currentRT == nil && len(historyRTs) == 0 && crRT == nil {
				if revs, err := appkeeper.ListApplicationRevisions(ctx, r.Client, app.Name, app.Namespace); len(revs) > 0 || err != nil {
					klog.Infof("garbage collecting application revisions for application %s/%s, rest: %d, err: %s", app.Namespace, app.Name, len(revs), err)
					return r.result(err).requeue(baseGCBackoffWaitTime).end(true)
				}
				meta.RemoveFinalizer(app, oam.FinalizerResourceTracker)
				meta.RemoveFinalizer(app, oam.FinalizerOrphanResource)
				applicationPolicyCache.InvalidateApplication(app.Namespace, app.Name)
				if err := r.Client.Update(ctx, app); err != nil {
					return r.result(errors.Wrap(err, errUpdateApplicationFinalizer)).end(true)
				}
				// The Deleting status written above set the series again; with the finalizer
				// gone this reconcile is the Application's last.
				deleteApplicationMetrics(app.Name, app.Namespace)
				return r.result(nil).end(true)
			}
			if wfContext.EnableInMemoryContext {
				wfContext.MemStore.DeleteInMemoryContext(app.Name, app.Namespace)
			}
			return true, result, err
		}
		// Terminating without the controller's finalizer: its cleanup is done, or its author
		// removed the finalizer. Either way nothing is rendered or run for it again, and there is
		// nothing to come back for: a change to its finalizers queues it again. Its status series
		// are removed here, as nothing will set them again.
		deleteApplicationMetrics(app.Name, app.Namespace)
		return true, ctrl.Result{}, nil
	}
	return r.result(nil).end(false)
}

func (r *Reconciler) endWithNegativeCondition(ctx context.Context, app *v1beta1.Application, cond condition.Condition, phase common.ApplicationPhase) (ctrl.Result, error) {
	// Ready flips False alongside the failing sub-condition, with its reason and
	// message, so health checkers polling Ready see why (#7164).
	reason := cond.Reason
	if reason == "" {
		reason = condition.ReasonReconcileError
	}
	app.SetConditions(cond, condition.Condition{
		Type:               condition.ConditionType(common.ReadyCondition.String()),
		Status:             corev1.ConditionFalse,
		LastTransitionTime: metav1.Now(),
		Reason:             reason,
		Message:            cond.Message,
	})
	if err := r.patchStatus(ctx, app, phase); err != nil {
		return r.result(errors.WithMessage(err, "cannot update application status")).ret()
	}
	return r.result(fmt.Errorf("object level reconcile error, type: %q, msg: %q", string(cond.Type), cond.Message)).ret()
}

// readyCondition is the Application's Ready condition for a reconcile that
// settles on phase: True only when it is running and every component is
// healthy, so readers that go by Ready (kstatus, Flux, kubectl wait) see the
// Application's health. Otherwise False, with the phase as the reason and the
// first unhealthy component as the message.
func readyCondition(status *common.AppStatus, phase common.ApplicationPhase) condition.Condition {
	cond := condition.Condition{
		Type:               condition.TypeReady,
		Status:             corev1.ConditionFalse,
		LastTransitionTime: metav1.Now(),
		Reason:             condition.ConditionReason(phaseReason(phase)),
	}
	for _, svc := range status.Services {
		if svc.Healthy {
			continue
		}
		msg := svc.Message
		if msg == "" {
			msg = "not healthy"
		}
		cond.Message = svc.Name + ": " + msg
		return cond
	}
	if phase == common.ApplicationRunning {
		cond.Status = corev1.ConditionTrue
		cond.Reason = condition.ReasonReconcileSuccess
	}
	return cond
}

// phaseReason is a phase written as a condition reason: runningWorkflow
// becomes RunningWorkflow.
func phaseReason(phase common.ApplicationPhase) string {
	p := string(phase)
	if p == "" {
		return p
	}
	return strings.ToUpper(p[:1]) + p[1:]
}

// syncReadyCondition gives a status write the Ready of its phase when it has
// none yet, or still has a Ready=True from a running phase it has left. A
// write between reconciles (the revision bookkeeping while rendering) then
// never pairs a caught-up observedGeneration with a stale Ready. A Ready=False
// stands: the step that set it (a reconcile error, a deletion in progress)
// knows why.
func syncReadyCondition(status *common.AppStatus, phase common.ApplicationPhase) {
	cur := status.GetCondition(condition.TypeReady)
	if cur.Status == corev1.ConditionUnknown || (cur.Status == corev1.ConditionTrue && phase != common.ApplicationRunning) {
		status.SetConditions(readyCondition(status, phase))
	}
}

// Application status can be updated by two methods: patch and update.
type method int

const (
	patch = iota
	update
)

type statusPatcher func(ctx context.Context, app *v1beta1.Application, phase common.ApplicationPhase) error

func (r *Reconciler) patchStatus(ctx context.Context, app *v1beta1.Application, phase common.ApplicationPhase) error {
	return r.writeStatusByMethod(ctx, patch, app, phase)
}

func (r *Reconciler) updateStatus(ctx context.Context, app *v1beta1.Application, phase common.ApplicationPhase) error {
	return r.writeStatusByMethod(ctx, update, app, phase)
}

func (r *Reconciler) writeStatusByMethod(ctx context.Context, method method, app *v1beta1.Application, phase common.ApplicationPhase) error {
	// pre-check if the status is changed
	app.Status.Phase = phase
	updateObservedGeneration(app)
	syncReadyCondition(&app.Status, phase)
	if oldApp, ok := originalAppFrom(ctx); ok && oldApp != nil {
		keepConditionTransitionTimes(&app.Status.ConditionedStatus, oldApp.Status.ConditionedStatus)
		if equality.Semantic.DeepEqual(oldApp.Status, app.Status) {
			return nil
		}
	}
	ctx, cancel := ctrlrec.NewReconcileTerminationContext(ctx)
	defer cancel()
	var f func() error
	switch method {
	case patch:
		f = func() error { return r.Status().Patch(ctx, app, client.Merge) }
	case update:
		f = func() error { return r.Status().Update(ctx, app) }
	default:
		// Should never happen
		panic("unknown method")
	}
	// The status records the workflow steps that ran, some with side effects, so a write that
	// conflicts with another writer is reapplied to the live Application rather than dropped.
	// Only onto the same Application, and only while the live status is the one this reconcile last
	// wrote or read: a status another writer set (a workflow resume, suspend or terminate) is kept,
	// and the conflict requeues.
	baseline, _ := ctx.Value(statusBaselineKey{}).(*statusBaseline)
	for attempt := 1; ; attempt++ {
		err := f()
		if err == nil {
			break
		}
		if !kerrors.IsConflict(err) || r.APIReader == nil || baseline == nil || attempt == maxStatusWriteAttempts {
			resetStepGuard(app, baseline)
			return err
		}
		live := &v1beta1.Application{}
		if getErr := r.APIReader.Get(ctx, client.ObjectKeyFromObject(app), live); getErr != nil {
			resetStepGuard(app, baseline)
			return err
		}
		if live.UID != app.UID || !equality.Semantic.DeepEqual(live.Status, baseline.status) {
			resetStepGuard(app, baseline)
			return err
		}
		live.Status = app.Status
		*app = *live
	}
	statusWritten(ctx, app)
	if feature.DefaultMutableFeatureGate.Enabled(features.EnableApplicationStatusMetrics) {
		r.updateMetricsAndLog(ctx, app)
	}
	return nil
}

// resetStepGuard sets the workflow step guard back to the steps the stored status records, after a
// status write that did not land: the engine set it to the steps it holds in memory, and the next
// reconcile starts from the stored status. A write with no baseline (outside a reconcile) leaves
// the guard as it is.
func resetStepGuard(app *v1beta1.Application, baseline *statusBaseline) {
	if executor.StepStatusCache == nil || baseline == nil {
		return
	}
	steps := 0
	if baseline.status.Workflow != nil {
		steps = len(baseline.status.Workflow.Steps)
	}
	executor.StepStatusCache.Put(executor.StepStatusCacheKey(app.Name, app.Namespace), steps, time.Minute*5)
}

// maxStatusWriteAttempts bounds how often a reconcile writes its status against concurrent writers.
const maxStatusWriteAttempts = 3

// recordOwnWrite remembers the copy of app a reconcile finished with. Patch and Update refresh
// app's resourceVersion in place, so after a status write it is the write's.
func (r *Reconciler) recordOwnWrite(app *v1beta1.Application) {
	if r.ownWrites != nil && app.ResourceVersion != "" {
		r.ownWrites.Store(client.ObjectKeyFromObject(app), app.ResourceVersion)
	}
}

// readOwnWrites returns app, or the live Application when the cache has not yet caught up with
// the copy the last reconcile finished with. A reconcile from an older copy would miss the
// workflow steps that reconcile recorded, and run them again.
func (r *Reconciler) readOwnWrites(ctx context.Context, app *v1beta1.Application) (*v1beta1.Application, error) {
	if r.APIReader == nil || r.ownWrites == nil {
		return app, nil
	}
	key := client.ObjectKeyFromObject(app)
	last, ok := r.ownWrites.Load(key)
	if !ok || last == app.ResourceVersion {
		return app, nil
	}
	live := &v1beta1.Application{}
	if err := r.APIReader.Get(ctx, key, live); err != nil {
		if kerrors.IsNotFound(err) {
			r.ownWrites.Delete(key)
		}
		return nil, err
	}
	return live, nil
}

// restrictionViolationCondition reports restricted definitions an Application uses.
const restrictionViolationCondition condition.ConditionType = "RestrictionViolation"

// renderedCUEDepth checks what is about to render for CUE nested too deeply to compile: the spec
// as the parser left it, which policy transforms may have changed and a publishVersion pin or a
// held global policy replaces with a revision's, and the steps of a referenced Workflow as the
// parser loaded them. The Application's own spec is checked earlier, before anything reads it.
func renderedCUEDepth(app *v1beta1.Application, appFile *appfile.Appfile) field.ErrorList {
	errs := appvalidation.ValidateCUEDepth(app)
	if app.Spec.Workflow == nil || app.Spec.Workflow.Ref == "" {
		return errs
	}
	return append(errs, appvalidation.StepsCUEDepth(field.NewPath("workflow", app.Spec.Workflow.Ref, "steps"), appFile.WorkflowSteps)...)
}

func (r *Reconciler) endWithCUEDepthErrors(ctx monitorContext.Context, app *v1beta1.Application, errs field.ErrorList) (ctrl.Result, error) {
	err := errs.ToAggregate()
	r.Recorder.Event(app, event.Warning(velatypes.ReasonFailedParse, err))
	return r.endWithNegativeCondition(ctx, app, condition.ErrorCondition("Parsed", err), common.ApplicationRendering)
}

// recordRestrictionViolations reports the restricted definitions app uses, as a condition and,
// when they change, a Warning event. Admission refuses new uses; these are ones it let through,
// such as an Application admitted before the restriction, and the Application keeps rendering.
func (r *Reconciler) recordRestrictionViolations(app *v1beta1.Application, violations field.ErrorList) {
	previous := app.Status.GetCondition(restrictionViolationCondition)
	if len(violations) == 0 {
		if previous.Status == corev1.ConditionTrue {
			app.Status.SetConditions(condition.Condition{
				Type: restrictionViolationCondition, Status: corev1.ConditionFalse,
				Reason: "NoRestrictedDefinitions", LastTransitionTime: metav1.Now(),
			})
		}
		return
	}
	var lines []string
	for _, v := range violations {
		lines = append(lines, fmt.Sprintf("%s: %s", v.Field, v.Detail))
	}
	message := strings.Join(lines, "; ")
	if previous.Status == corev1.ConditionTrue && previous.Message == message {
		return
	}
	app.Status.SetConditions(condition.Condition{
		Type: restrictionViolationCondition, Status: corev1.ConditionTrue,
		Reason: "RestrictedDefinitionUsed", Message: message, LastTransitionTime: metav1.Now(),
	})
	r.Recorder.Event(app, event.Warning("RestrictedDefinitionUsed", errors.New(message)))
}

func keepConditionTransitionTimes(status *condition.ConditionedStatus, stored condition.ConditionedStatus) {
	for i, cond := range status.Conditions {
		old := stored.GetCondition(cond.Type)
		if old.Status == cond.Status && old.Reason == cond.Reason && !old.LastTransitionTime.IsZero() {
			status.Conditions[i].LastTransitionTime = old.LastTransitionTime
		}
	}
}

func (r *Reconciler) emitPolicyEvents(app *v1beta1.Application) {
	var appliedTypes []string
	for _, appliedPolicy := range app.Status.AppliedApplicationPolicies {
		appliedTypes = append(appliedTypes, appliedPolicy.Type)
	}
	for _, warning := range policySettingWarnings(app, appliedTypes) {
		r.Recorder.Event(app, event.Warning("PolicySettingIgnored", errors.New(warning)))
	}
	for _, appliedPolicy := range app.Status.AppliedApplicationPolicies {
		isGlobal := appliedPolicy.Source == PolicySourceGlobal
		if appliedPolicy.Applied {
			if isGlobal {
				r.Recorder.Event(app, event.Normal("GlobalPolicyApplied",
					fmt.Sprintf("Applied global policy %s from namespace %s", appliedPolicy.Name, appliedPolicy.Namespace)))
			} else {
				r.Recorder.Event(app, event.Normal("PolicyApplied",
					fmt.Sprintf("Applied policy %s", appliedPolicy.Name)))
			}
		} else {
			switch {
			case appliedPolicy.Error && isGlobal:
				r.Recorder.Event(app, event.Warning("GlobalPolicyFailed",
					errors.Errorf("failed to render global policy %s: %s", appliedPolicy.Name, appliedPolicy.Message)))
			case appliedPolicy.Error:
				r.Recorder.Event(app, event.Warning("PolicyFailed",
					errors.Errorf("failed to render policy %s: %s", appliedPolicy.Name, appliedPolicy.Message)))
			case isGlobal:
				r.Recorder.Event(app, event.Normal("GlobalPolicySkipped",
					fmt.Sprintf("Skipped global policy %s: %s", appliedPolicy.Name, appliedPolicy.Message)))
			default:
				r.Recorder.Event(app, event.Normal("PolicySkipped",
					fmt.Sprintf("Skipped policy %s: %s", appliedPolicy.Name, appliedPolicy.Message)))
			}
		}
	}
}

// emitIgnoredGlobalSkip warns that the app's skip-global annotation is ignored because global
// policies are mandatory (--allow-skip-global-policies=false).
func (r *Reconciler) emitIgnoredGlobalSkip(app *v1beta1.Application) {
	if !asksToSkipGlobalPolicies(app) || shouldSkipGlobalPolicies(app) ||
		!feature.DefaultMutableFeatureGate.Enabled(features.EnableGlobalPolicies) {
		return
	}
	r.Recorder.Event(app, event.Warning("GlobalPolicySkipIgnored", errors.Errorf(
		"annotation %s is ignored: global platform policies are mandatory", SkipGlobalPoliciesAnnotation)))
}

// redirectedCondition lists the types an Application names that are
// redirected to the definition replacing them. It is informational: Ready
// does not read it.
const redirectedCondition condition.ConditionType = "Redirected"

// permitRedirects checks, with definition RBAC on and the Application's user
// recorded, that the user may get each definition a type it names is
// redirected to, as admission checks the types it names: the controller
// renders as itself, and an Application admitted before the redirect existed
// was never checked against it. The redirects come back with the refused ones
// marked, and the error refuses the render. Otherwise they are returned as
// they are.
func (r *Reconciler) permitRedirects(ctx context.Context, app *v1beta1.Application, redirects []appfile.TypeReplacement) ([]appfile.TypeReplacement, error) {
	if len(redirects) == 0 || !feature.DefaultMutableFeatureGate.Enabled(features.ValidateDefinitionPermissions) {
		return redirects, nil
	}
	user, ok := auth.RecordedUser(&app.ObjectMeta)
	if !ok {
		return redirects, nil
	}
	return appfile.PermitRedirects(ctx, r.Client, user, app.Namespace, redirects)
}

// permitAndRecordRedirects checks the Application's user may follow each
// redirect and records the result on the Redirected condition. A check that
// could not be made records nothing, so the condition keeps what the last
// completed check found.
func (r *Reconciler) permitAndRecordRedirects(ctx context.Context, app *v1beta1.Application, redirects []appfile.TypeReplacement) error {
	checked, err := r.permitRedirects(ctx, app, redirects)
	var unchecked *appfile.RedirectCheckError
	if !errors.As(err, &unchecked) {
		r.recordRedirectedTypes(app, checked)
	}
	return err
}

// recordRedirectedTypes records an event for each type the Application names
// that is redirected to the definition replacing it, and lists them on the
// Redirected condition, which it removes when none is.
func (r *Reconciler) recordRedirectedTypes(app *v1beta1.Application, redirects []appfile.TypeReplacement) {
	for _, redirect := range redirects {
		r.Recorder.Event(app, event.Normal(velatypes.ReasonTypeRedirected, redirect.String()))
	}
	if len(redirects) == 0 {
		kept := app.Status.Conditions[:0]
		for _, c := range app.Status.Conditions {
			if c.Type != redirectedCondition {
				kept = append(kept, c)
			}
		}
		app.Status.Conditions = kept
		return
	}
	app.Status.SetConditions(condition.Condition{
		Type: redirectedCondition, Status: corev1.ConditionTrue,
		Reason:             condition.ConditionReason(velatypes.ReasonTypeRedirected),
		Message:            appfile.RedirectsMessage(redirects),
		LastTransitionTime: metav1.Now(),
	})
}

// keptOnRestart reports whether a workflow restart keeps cond: the conditions
// of rendering, which it does not redo, and Redirected and DefinitionsActive,
// which the reconcile set before it.
func keptOnRestart(cond condition.Condition) bool {
	if cond.Type == redirectedCondition || cond.Type == definitionsActiveCondition {
		return true
	}
	condType, err := common.ParseApplicationConditionType(string(cond.Type))
	return err == nil && condType <= common.RenderCondition
}

// generateAppFile parses app, or the revision a failing mandatory global holds it at. An app
// whose version pin no release matches runs on from its current revision until its spec changes.
func (r *Reconciler) generateAppFile(logCtx monitorContext.Context, parser *appfile.Parser, app *v1beta1.Application, handler *AppHandler) (*appfile.Appfile, error) {
	rev := handler.heldByGlobalPolicy
	if rev == nil {
		af, err := parser.GenerateAppFile(logCtx, app)
		if err == nil || !oamutil.IsNoReleaseError(err) {
			return af, err
		}
		if rev = r.unchangedRevision(logCtx, app); rev == nil {
			return nil, err
		}
		r.Recorder.Event(app, event.Warning("DefinitionPinRefused", errors.Errorf(
			"running on revision %s until the spec changes: %s", rev.Name, err)))
	} else {
		r.Recorder.Event(app, event.Warning("GlobalPolicyHeld", errors.Errorf("held at revision %s: %s",
			rev.Name, app.Status.GetCondition(globalPoliciesCondition).Message)))
		app.Spec = rev.Spec.Application.Spec
	}
	// Render as the live Application's identity, never the one stored with the revision.
	af, err := parser.GenerateAppFileFromRevisionAs(logCtx, rev, app)
	if err != nil {
		return nil, err
	}
	af.Context = logCtx.GetContext()
	return af, nil
}

// unchangedRevision returns app's latest revision when it was cut from the app's current spec and
// publish version, and the app does not auto-update, so it can render what the app already runs.
func (r *Reconciler) unchangedRevision(ctx monitorContext.Context, app *v1beta1.Application) *v1beta1.ApplicationRevision {
	if app.Status.LatestRevision == nil || app.Status.LatestRevision.Name == "" || oamutil.IsAutoUpdate(app.Annotations) {
		return nil
	}
	rev := &v1beta1.ApplicationRevision{}
	if err := r.Get(ctx, client.ObjectKey{Name: app.Status.LatestRevision.Name, Namespace: app.Namespace}, rev); err != nil {
		return nil
	}
	if rev.GetAnnotations()[oam.AnnotationAppGeneration] != strconv.FormatInt(app.Generation, 10) ||
		oam.GetPublishVersion(rev) != oam.GetPublishVersion(app) {
		return nil
	}
	return rev
}

// emitIgnoredNamespaceGlobals warns about global policies in the app's namespace that do not apply
// because global policies are restricted to vela-system.
func (r *Reconciler) emitIgnoredNamespaceGlobals(app *v1beta1.Application) {
	if shouldSkipGlobalPolicies(app) || !feature.DefaultMutableFeatureGate.Enabled(features.EnableGlobalPolicies) {
		return
	}
	for _, policy := range policyScopeIndex.IgnoredNamespaceGlobals(app.Namespace) {
		r.Recorder.Event(app, event.Warning("GlobalPolicyIgnored", errors.Errorf(
			"global policy %s/%s is ignored: global policies must be in the %s namespace",
			policy.Namespace, policy.Name, oam.SystemDefinitionNamespace)))
	}
}

// emitPendingPolicyUpdates reports the policies whose newer version is held.
func (r *Reconciler) emitPendingPolicyUpdates(app *v1beta1.Application, pending []string) {
	if len(pending) == 0 {
		return
	}
	r.Recorder.Event(app, event.Normal("PolicyUpdatePending", fmt.Sprintf(
		"Newer versions of policies %s are held by %s, a publishVersion pin, a render failure or a spec rewrite; they apply at the next revision",
		strings.Join(pending, ", "), oam.AnnotationApplyPolicyUpdates)))
}

func (r *Reconciler) doWorkflowFinish(logCtx monitorContext.Context, app *v1beta1.Application, handler *AppHandler, state workflowv1alpha1.WorkflowRunPhase) {
	logCtx = logCtx.Fork("do-workflow-finish", monitorContext.DurationMetric(func(v float64) {
		metrics.AppReconcileStageDurationHistogram.WithLabelValues("do-workflow-finish").Observe(v)
	}))
	defer logCtx.Commit("do-workflow-finish")
	app.Status.Workflow.Finished = true
	app.Status.Workflow.EndTime = metav1.Now()
	executor.StepStatusCache.Delete(executor.StepStatusCacheKey(app.Name, app.Namespace))
	wfContext.CleanupMemoryStore(app.Name, app.Namespace)
	t := time.Since(app.Status.Workflow.StartTime.Time).Seconds()
	metrics.WorkflowFinishedTimeHistogram.WithLabelValues(string(state)).Observe(t)
	if state == workflowv1alpha1.WorkflowStateSucceeded {
		// The workflow applied the components with the current policy context.
		r.recordPolicyContextHash(logCtx, handler)
		if err := helm.SweepHubReleases(logCtx, app, handler.resourceKeeper); err != nil {
			logCtx.Error(err, "Failed to remove hub releases left behind by helmchart components")
			r.Recorder.Event(app, event.Warning(velatypes.ReasonFailedGC, err))
		}
		app.Status.SetConditions(condition.ReadyCondition(common.WorkflowCondition.String()))
		r.Recorder.Event(app, event.Normal(velatypes.ReasonApplied, velatypes.MessageWorkflowFinished))
	}
	handler.UpdateApplicationRevisionStatus(logCtx, handler.currentAppRev, app.Status.Workflow)
	logDebug(logCtx, "Application manifests has applied by workflow successfully")
}

func hasHealthCheckPolicy(policies []*appfile.Component) bool {
	for _, p := range policies {
		if p.FullTemplate != nil && p.FullTemplate.PolicyDefinition != nil &&
			p.FullTemplate.PolicyDefinition.Spec.ManageHealthCheck {
			return true
		}
	}
	return false
}

func isHealthy(services []common.ApplicationComponentStatus) bool {
	for _, service := range services {
		if !service.Healthy {
			return false
		}
		for _, tr := range service.Traits {
			if tr.Pending {
				continue
			}
			if !tr.Healthy {
				return false
			}
		}
	}
	return true
}

// SetupWithManager install to manager
func (r *Reconciler) SetupWithManager(mgr ctrl.Manager) error {
	b := ctrl.NewControllerManagedBy(mgr).
		Watches(
			&v1beta1.ResourceTracker{},
			ctrlHandler.EnqueueRequestsFromMapFunc(findObjectForResourceTracker)).
		WithOptions(controller.Options{
			MaxConcurrentReconciles: r.concurrentReconciles,
		}).
		WithEventFilter(predicate.Funcs{
			// filter the changes in workflow status
			// let workflow handle its reconcile
			UpdateFunc: applicationUpdateNeedsReconcile,
			CreateFunc: func(e ctrlEvent.CreateEvent) bool {
				return true
			},
			DeleteFunc: func(e ctrlEvent.DeleteEvent) bool {
				return true
			},
		}).
		Watches(&v1beta1.PolicyDefinition{}, r.policyDefinitionEventHandler()).
		For(&v1beta1.Application{})
	if r.componentKeysNamespace != "" {
		keys, err := r.watchSigningKeys(mgr, r.componentKeysNamespace)
		if err != nil {
			return err
		}
		b = b.WatchesRawSource(keys)
	}
	return b.Complete(r)
}

// applicationUpdateNeedsReconcile filters Application update events: workflow status changes are
// left to the workflow's own requeue, and a spec or controller-requirement change always passes.
func applicationUpdateNeedsReconcile(e ctrlEvent.UpdateEvent) bool {
	newApp, isNewApp := e.ObjectNew.DeepCopyObject().(*v1beta1.Application)
	old, isOldApp := e.ObjectOld.DeepCopyObject().(*v1beta1.Application)
	if !isNewApp || !isOldApp {
		return filterManagedFieldChangesUpdate(e)
	}

	// We think this event is triggered by resync
	if reflect.DeepEqual(old, newApp) {
		return true
	}

	// filter managedFields changes
	old.ManagedFields = nil
	newApp.ManagedFields = nil

	// if the generation is changed, return true to let the controller handle it
	if old.Generation != newApp.Generation {
		return true
	}

	// a frozen Application being released (vela workflow rollback) reconciles whatever its phase
	if oam.GetControllerRequirement(old) != oam.GetControllerRequirement(newApp) {
		return true
	}

	// filter the events triggered by initial application status
	if newApp.Status.Phase == common.ApplicationRendering || (old.Status.Phase == common.ApplicationRendering && newApp.Status.Phase == common.ApplicationRunningWorkflow) {
		return false
	}

	// ignore the changes in workflow status
	if old.Status.Workflow != nil && newApp.Status.Workflow != nil {
		// only workflow execution will change the status.workflow
		// let workflow backoff to requeue the event
		newApp.Status.Workflow.Steps = old.Status.Workflow.Steps
		newApp.Status.Workflow.ContextBackend = old.Status.Workflow.ContextBackend
		newApp.Status.Workflow.Message = old.Status.Workflow.Message
		newApp.Status.Workflow.EndTime = old.Status.Workflow.EndTime
	}

	// appliedResources and Services will be changed during the execution of workflow
	// once the resources is added, the managed fields will also be changed
	newApp.Status.AppliedResources = old.Status.AppliedResources
	newApp.Status.Services = old.Status.Services
	// the resource version will be changed if the object is changed
	// ignore this change and let reflect.DeepEqual to compare the rest of the object
	newApp.ResourceVersion = old.ResourceVersion
	return !reflect.DeepEqual(old, newApp)
}

// Setup adds a controller that reconciles App.
func Setup(mgr ctrl.Manager, args core.Args) error {
	// Register application status metrics after feature gates are initialized
	metrics.RegisterApplicationStatusMetrics()

	// Initialize the workflow cache after manager starts
	// This ensures that the cache is ready before any workflow execution occurs
	if err := mgr.Add(&cacheInitializer{}); err != nil {
		return err
	}

	// Add a runnable to initialize PolicyScopeIndex after manager starts
	// This ensures the cache is ready before we try to list PolicyDefinitions
	if err := mgr.Add(&policyScopeIndexInitializer{client: mgr.GetClient()}); err != nil {
		return err
	}

	if err := setupScopeCatalogue(mgr); err != nil {
		return err
	}

	reconciler := Reconciler{
		Client:    mgr.GetClient(),
		Scheme:    mgr.GetScheme(),
		Recorder:  event.NewAPIRecorder(mgr.GetEventRecorderFor("Application")),
		APIReader: mgr.GetAPIReader(),
		options:   parseOptions(args),
		ownWrites: &sync.Map{},
	}
	if args.ComponentKeysNamespace != "" {
		reconciler.ComponentKeys = componentdispatch.HubKeys{Client: mgr.GetClient(), Reader: mgr.GetAPIReader(), Namespace: args.ComponentKeysNamespace}
		reconciler.componentKeysNamespace = args.ComponentKeysNamespace
		clusterReader, err := multicluster.NewClusterReader(mgr.GetConfig(), mgr.GetRESTMapper())
		if err != nil {
			return err
		}
		reconciler.ClusterReader = clusterReader
		reconciler.ComponentReconcilerTimeout = args.ComponentReconcilerTimeout
		reconciler.ComponentAgentRenderInterval = args.ComponentAgentRenderInterval
		reconciler.ComponentAgentHealthInterval = args.ComponentAgentHealthInterval
		reconciler.agentWaits = &sync.Map{}
	}
	return reconciler.SetupWithManager(mgr)
}

type cacheInitializer struct{}

func (r *cacheInitializer) Start(ctx context.Context) error {
	executor.InitStepStatusCache(ctx)
	wfhttp.InitRateLimiter(ctx)
	wflegacyhttp.InitRateLimiter(ctx)
	return nil
}

// policyScopeIndexInitializer is a Runnable that initializes the PolicyScopeIndex
// after the manager's cache has started
type policyScopeIndexInitializer struct {
	client client.Client
}

func (r *policyScopeIndexInitializer) Start(ctx context.Context) error {
	klog.InfoS("Starting PolicyScopeIndex initialization (waiting for cache sync)")

	// The manager will call this after the cache is synced
	if err := policyScopeIndex.Initialize(ctx, r.client); err != nil {
		klog.ErrorS(err, "Failed to initialize PolicyScopeIndex, continuing with empty index")
		// Non-fatal - index will be populated by watch events
	}

	// Return nil to indicate successful start (we run once and complete)
	return nil
}

func updateObservedGeneration(app *v1beta1.Application) {
	if app.Status.ObservedGeneration != app.Generation {
		app.Status.ObservedGeneration = app.Generation
	}
}

// filterManagedFieldChangesUpdate filter resourceTracker update event by ignoring managedFields changes
// For old k8s version like 1.18.5, the managedField could always update and cause infinite loop
// this function helps filter those events and prevent infinite loop
func filterManagedFieldChangesUpdate(e ctrlEvent.UpdateEvent) bool {
	newTracker, isNewRT := e.ObjectNew.DeepCopyObject().(*v1beta1.ResourceTracker)
	old, isOldRT := e.ObjectOld.DeepCopyObject().(*v1beta1.ResourceTracker)
	if !isNewRT || !isOldRT {
		return true
	}
	newTracker.ManagedFields = old.ManagedFields
	newTracker.ResourceVersion = old.ResourceVersion
	return !reflect.DeepEqual(newTracker, old)
}

// policyDefinitionEventHandler keeps policyScopeIndex in sync with PolicyDefinition events.
// DeleteFunc must stay explicit: PolicyDefinitions have no finalizers, so delete events
// arrive with a nil DeletionTimestamp and a MapFunc cannot tell them apart from updates.
func (r *Reconciler) policyDefinitionEventHandler() ctrlHandler.Funcs {
	return ctrlHandler.Funcs{
		CreateFunc: func(_ context.Context, e ctrlEvent.CreateEvent, _ workqueue.TypedRateLimitingInterface[reconcile.Request]) {
			r.onPolicyDefinitionChanged(e.Object)
		},
		UpdateFunc: func(_ context.Context, e ctrlEvent.UpdateEvent, _ workqueue.TypedRateLimitingInterface[reconcile.Request]) {
			r.onPolicyDefinitionChanged(e.ObjectNew)
		},
		DeleteFunc: func(_ context.Context, e ctrlEvent.DeleteEvent, _ workqueue.TypedRateLimitingInterface[reconcile.Request]) {
			r.onPolicyDefinitionDeleted(e.Object)
		},
	}
}

// onPolicyDefinitionChanged updates the in-memory index so the next reconcile sees the
// new/updated policy. Without this, newly created global PolicyDefinitions are invisible
// until the controller restarts (the index is only populated once at startup).
func (r *Reconciler) onPolicyDefinitionChanged(obj client.Object) {
	policy, ok := obj.(*v1beta1.PolicyDefinition)
	if !ok {
		return
	}
	if policy.GetDeletionTimestamp() != nil {
		policyScopeIndex.Delete(policy.Name, policy.Namespace)
	} else {
		policyScopeIndex.AddOrUpdate(policy)
	}
	invalidatePolicyCacheFor(policy)
}

// onPolicyDefinitionDeleted evicts a deleted policy from the in-memory index.
func (r *Reconciler) onPolicyDefinitionDeleted(obj client.Object) {
	policy, ok := obj.(*v1beta1.PolicyDefinition)
	if !ok {
		return
	}
	policyScopeIndex.Delete(policy.Name, policy.Namespace)
	invalidatePolicyCacheFor(policy)
}

func invalidatePolicyCacheFor(policy *v1beta1.PolicyDefinition) {
	// Invalidate rendered policy cache when global policies change
	if policy.Namespace == oam.SystemDefinitionNamespace {
		// vela-system policy affects all namespaces - invalidate entire cache
		applicationPolicyCache.InvalidateAll()
	} else {
		// Namespace-specific policy - invalidate for that namespace
		applicationPolicyCache.InvalidateForNamespace(policy.Namespace)
	}
}

func findObjectForResourceTracker(_ context.Context, rt client.Object) []reconcile.Request {
	if EnableResourceTrackerDeleteOnlyTrigger && rt.GetDeletionTimestamp() == nil {
		return nil
	}
	if labels := rt.GetLabels(); labels != nil {
		var request reconcile.Request
		request.Name = labels[oam.LabelAppName]
		request.Namespace = labels[oam.LabelAppNamespace]
		if request.Namespace != "" && request.Name != "" {
			return []reconcile.Request{request}
		}
	}
	return nil
}

func timeReconcile(app *v1beta1.Application) func() {
	t := time.Now()
	beginPhase := string(app.Status.Phase)
	return func() {
		v := time.Since(t).Seconds()
		metrics.ApplicationReconcileTimeHistogram.WithLabelValues(beginPhase, string(app.Status.Phase)).Observe(v)
	}
}

func parseOptions(args core.Args) options {
	return options{
		appRevisionLimit:     args.AppRevisionLimit,
		concurrentReconciles: args.ConcurrentReconciles,
		ignoreAppNoCtrlReq:   args.IgnoreAppWithoutControllerRequirement,
		controllerVersion:    version.VelaVersion,
	}
}

func (r *Reconciler) matchControllerRequirement(app *v1beta1.Application) bool {
	if app.Annotations != nil {
		if requireVersion, ok := app.Annotations[oam.AnnotationControllerRequirement]; ok {
			return requireVersion == r.controllerVersion
		}
	}

	return !r.ignoreAppNoCtrlReq
}

const (
	// ComponentNamespaceContextKey is the key in context that defines the override namespace of component
	ComponentNamespaceContextKey contextKey = iota
	// ComponentContextKey is the key in context that records the component
	ComponentContextKey
	// ReplicaKeyContextKey is the key in context that records the replica key
	ReplicaKeyContextKey
	// OriginalAppKey is the key in the context that records the in coming original app
	OriginalAppKey
	// PolicyAdditionalContextKey is the key in the context that records additional context from Application-scoped policies
	PolicyAdditionalContextKey
)

func withOriginalApp(ctx context.Context, app *v1beta1.Application) context.Context {
	ctx = context.WithValue(ctx, statusBaselineKey{}, &statusBaseline{status: *app.Status.DeepCopy()})
	return context.WithValue(ctx, OriginalAppKey, app.DeepCopy())
}

type statusBaselineKey struct{}

// statusWritten records app's status as the one this reconcile last wrote. Every status write
// of the reconcile calls it, so a later write's conflict is judged against the stored status.
func statusWritten(ctx context.Context, app *v1beta1.Application) {
	if baseline, ok := ctx.Value(statusBaselineKey{}).(*statusBaseline); ok {
		baseline.status = *app.Status.DeepCopy()
	}
}

// statusBaseline is the status a reconcile last read or wrote: what the stored status is, unless
// another writer has changed it since.
type statusBaseline struct {
	status common.AppStatus
}

func originalAppFrom(ctx context.Context) (*v1beta1.Application, bool) {
	app, ok := ctx.Value(OriginalAppKey).(*v1beta1.Application)
	return app, ok
}

func setVelaVersion(app *v1beta1.Application) {
	if annotations := app.GetAnnotations(); annotations == nil || annotations[oam.AnnotationKubeVelaVersion] == "" {
		metav1.SetMetaDataAnnotation(&app.ObjectMeta, oam.AnnotationKubeVelaVersion, version.VelaVersion)
	}
}

// filterRemovedComponentsFromStatus removes services[] entries for components no longer in spec.
// Returns filtered services and whether any were removed (used to determine Update vs Patch).
func filterRemovedComponentsFromStatus(
	components []common.ApplicationComponent,
	services []common.ApplicationComponentStatus,
) (filteredServices []common.ApplicationComponentStatus, removed bool) {
	componentMap := make(map[string]struct{}, len(components))
	for _, comp := range components {
		componentMap[comp.Name] = struct{}{}
	}

	filteredServices = make([]common.ApplicationComponentStatus, 0, len(services))
	for _, svc := range services {
		if _, found := componentMap[svc.Name]; found {
			filteredServices = append(filteredServices, svc)
		} else {
			removed = true
		}
	}

	return filteredServices, removed
}

func evalStatus(ctx monitorContext.Context, handler *AppHandler, appFile *appfile.Appfile, appParser *appfile.Parser) bool {
	healthCheck := handler.checkComponentHealth(appParser, appFile)
	if !hasHealthCheckPolicy(appFile.ParsedPolicies) {
		// Build component map once for efficient lookup
		componentMap := make(map[string]common.ApplicationComponent, len(handler.app.Spec.Components))
		for _, component := range handler.app.Spec.Components {
			componentMap[component.Name] = component
		}

		applyComponentHealthToServices(ctx, handler, componentMap, healthCheck)
		handler.app.Status.Services = handler.services
		return isHealthy(handler.services)
	}
	return true
}

// applyComponentHealthToServices updates each service's health status by matching it to its corresponding component.
// Components are matched to services by name using the provided map for O(1) lookup performance.
func applyComponentHealthToServices(ctx monitorContext.Context, handler *AppHandler, componentMap map[string]common.ApplicationComponent, healthCheck oamprovidertypes.ComponentHealthCheck) {
	// Iterate services and lookup matching component from the map
	for idx, svc := range handler.services {
		if component, exists := componentMap[svc.Name]; exists {
			_, status, _, _, err := healthCheck(ctx, component, nil, svc.Cluster, svc.Namespace)
			if err != nil {
				ctx.Error(err, "Failed to collect health status")
			} else if status != nil {
				handler.services[idx].Healthy = status.Healthy
				handler.services[idx].Message = status.Message
				handler.services[idx].Details = status.Details
				handler.services[idx].Traits = status.Traits
			}
		}
	}
}

// setupScopeCatalogue sets up the catalogue of which kinds are namespaced on
// each cluster, and the dispatch check that uses it. Every replica looks kinds
// up in it; the leader also refreshes every cluster on a schedule and writes
// the ConfigMaps.
func setupScopeCatalogue(mgr ctrl.Manager) error {
	scopecatalog.Default = scopecatalog.NewStore(scopecatalog.NewDiscoverer(mgr.GetConfig()), mgr.GetClient(), oam.SystemDefinitionNamespace)
	scopeconfine.Default = scopeconfine.NewChecker(scopecatalog.Default.Lookup,
		func() client.Reader { return mgr.GetClient() }, 10*time.Second)
	resourcekeeper.SetAdmissionCheck(scopeconfine.Default.Check)
	return mgr.Add(scopecatalog.Runnable{Store: scopecatalog.Default, List: func(ctx context.Context) ([]string, error) {
		clusters, err := multicluster.ListVirtualClusters(ctx, mgr.GetClient())
		if err != nil {
			return []string{pkgmulticluster.Local}, err
		}
		names := make([]string, 0, len(clusters))
		for _, c := range clusters {
			names = append(names, c.Name)
		}
		return names, nil
	}})
}
