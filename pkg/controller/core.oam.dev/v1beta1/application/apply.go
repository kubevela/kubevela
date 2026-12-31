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
	"maps"
	"slices"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/crossplane/crossplane-runtime/v2/pkg/event"
	"github.com/pkg/errors"
	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	monitorContext "github.com/kubevela/pkg/monitor/context"
	pkgmulticluster "github.com/kubevela/pkg/multicluster"
	terraformtypes "github.com/oam-dev/terraform-controller/api/types"
	terraforv1beta1 "github.com/oam-dev/terraform-controller/api/v1beta1"
	terraforv1beta2 "github.com/oam-dev/terraform-controller/api/v1beta2"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1alpha1"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/appfile"
	"github.com/oam-dev/kubevela/pkg/appkeeper"
	"github.com/oam-dev/kubevela/pkg/auth"
	"github.com/oam-dev/kubevela/pkg/componentdispatch"
	"github.com/oam-dev/kubevela/pkg/componenthealth"
	velaprocess "github.com/oam-dev/kubevela/pkg/cue/process"
	"github.com/oam-dev/kubevela/pkg/features"
	"github.com/oam-dev/kubevela/pkg/monitor/metrics"
	"github.com/oam-dev/kubevela/pkg/multicluster"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/oam/util"
	"github.com/oam-dev/kubevela/pkg/resourcekeeper"
	"github.com/oam-dev/kubevela/pkg/resourcetracker"
	"github.com/oam-dev/kubevela/pkg/sources"
	velaerrors "github.com/oam-dev/kubevela/pkg/utils/errors"
)

// AppHandler handles application reconcile
type AppHandler struct {
	client.Client
	// apiReader reads past the cache: the Reconciler's, nil when it has none.
	apiReader client.Reader
	// clusterReader reads past the cache from the cluster a context names: the
	// Reconciler's, nil when it has none.
	clusterReader client.Reader
	// componentReconcilerTimeout and recorder report dispatched Components vela-agent has
	// not applied in time: the Reconciler's.
	componentReconcilerTimeout time.Duration
	recorder                   event.Recorder
	// agentRenderInterval is the least time between renders while vela-agent has yet to report
	// a Component healthy: the Reconciler's.
	agentRenderInterval time.Duration
	// waitingOnAgent is set when this reconcile found a dispatched Component not yet healthy,
	// and waitedOn holds those Components as last read or written.
	waitingOnAgent atomic.Bool
	waitedOn       []waitedComponent
	// componentKeys signs dispatched Components and opens sealed observations: the
	// Reconciler's, nil when dispatch is off.
	componentKeys ComponentKeys
	keyRingMu     sync.Mutex
	ring          *componentdispatch.KeyRing
	// live holds this reconcile's reads and writes of dispatched Components, by cluster/namespace/name.
	liveMu sync.Mutex
	live   map[string]*v1alpha1.Component
	// tombstoneWaits names, in the order met, the Components whose delete waits on vela-agent
	// collecting their resources.
	tombstoneWaits []string
	// writing holds the payload Secrets this reconcile is delivering, by cluster/namespace/name,
	// which the hub writes as itself before the Component that names them exists.
	// agentKeys holds each cluster's vela-agent status key, read once per reconcile.
	agentKeys sync.Map
	writingMu sync.Mutex
	writing   map[string]bool

	app           *v1beta1.Application
	currentAppRev *v1beta1.ApplicationRevision
	// listedRevisionNames are the app's revisions currentAppRevIsNew listed,
	// reused to name a new revision; nil when it did not list them.
	listedRevisionNames []string
	latestAppRev        *v1beta1.ApplicationRevision
	resourceKeeper      resourcekeeper.ResourceKeeper

	isNewRevision  bool
	currentRevHash string

	services         []common.ApplicationComponentStatus
	appliedResources []common.ClusterObjectReference
	deletedResources []common.ClusterObjectReference

	// sourceStatuses accumulates one entry per spec.sources[] binding across every
	// render in this reconcile. Keyed by binding name, because a binding is
	// declared once for the whole Application even though many surfaces read it.
	sourceStatuses map[string]*common.ApplicationSourceStatus
	// recordRefusal is a dispatch's refusal at the tracker decode ceiling in this reconcile
	// (keepRecordRefusal), reported as resourcesRecordedCondition.
	recordRefusal atomic.Pointer[resourcetracker.RecordRefusedError]
	// lastReportedSources is what the Application arrived with, captured before
	// this reconcile reports anything over it.
	lastReportedSources []common.ApplicationSourceStatus
	sourcesCaptured     bool
	// keptSourceReads is, by source, what the current run's steps read as the
	// last report gave it, for steps that do not read again this reconcile.
	keptSourceReads map[string]*common.ApplicationSourceStatus
	// stepReads is, by workflow step, the steps it waits on because a component
	// it applies reads theirs (appfile.StepReadDependencies).
	stepReads map[string][]string

	// Application-scoped PolicyDefinitions that were resolved and applied
	// These need to be stored in the ApplicationRevision for version pinning
	applicationScopedPolicyDefs map[string]*v1beta1.PolicyDefinition

	// policyVersions stores version metadata for each policy (parallel to applicationScopedPolicyDefs)
	policyVersions map[string]v1beta1.PolicyVersionMetadata

	// policyUpdatesAdopted is set when this reconcile renders new live versions of policies
	// pinned in the latest revision, so it cuts a new revision.
	policyUpdatesAdopted bool
	// pendingPolicyUpdates names the policies whose newer live version this reconcile held back.
	pendingPolicyUpdates []string
	// heldByGlobalPolicy is the revision a failing mandatory global holds the app at, if any.
	heldByGlobalPolicy *v1beta1.ApplicationRevision
	// dataLabels and dataAnnotations are rendered policy metadata that may reach dispatched
	// resources without a new revision (apply-data-changes).
	dataLabels      map[string]string
	dataAnnotations map[string]string
	// contextHashes are the rendered policy context hashes, by policy (apply-data-changes).
	contextHashes map[string]string
	// forceRedispatch makes every component redispatch, for a refresh after changed policy context.
	forceRedispatch bool
	// policyResults are the policies rendered this reconcile.
	policyResults []RenderedPolicyResult
	// metadataRemovedFromApp are the policy labels and annotations the policies stopped setting
	// this reconcile, to take off the Application (a new revision then renders resources without
	// them); dataRemovedMetadata are those a refresh takes off resources without a new revision
	// (apply-data-changes on for their policy).
	metadataRemovedFromApp policyMetadataRecord
	dataRemovedMetadata    resourcekeeper.MetadataRemoval
	// policyConfigMap is the app's policy observability ConfigMap as read this reconcile, nil when
	// there is none; the policy render's write updates it.
	policyConfigMap *corev1.ConfigMap
	// recordedPolicySettings are the rollout settings each policy's template set when it last
	// rendered, by PolicyDefinition name, read from the policy ConfigMap.
	recordedPolicySettings map[string]policySettings

	// readDelivery gives readers rendered outside the workflow their values,
	// memoised for this reconcile.
	readDelivery     *componentReadDelivery
	readDeliveryOnce sync.Once
	// readsWaiting records that some component was held back on its reads in
	// this reconcile.
	readsWaiting bool

	mu sync.Mutex
}

// NewAppHandler create new app handler
func NewAppHandler(ctx context.Context, r *Reconciler, app *v1beta1.Application) (*AppHandler, error) {
	if ctx, ok := ctx.(monitorContext.Context); ok {
		subCtx := ctx.Fork("create-app-handler", monitorContext.DurationMetric(func(v float64) {
			metrics.AppReconcileStageDurationHistogram.WithLabelValues("create-app-handler").Observe(v)
		}))
		defer subCtx.Commit("finish create appHandler")
	}
	h := &AppHandler{
		Client:                      r.Client,
		apiReader:                   r.APIReader,
		clusterReader:               r.ClusterReader,
		componentReconcilerTimeout:  r.ComponentReconcilerTimeout,
		agentRenderInterval:         r.ComponentAgentRenderInterval,
		recorder:                    r.Recorder,
		componentKeys:               r.ComponentKeys,
		app:                         app,
		applicationScopedPolicyDefs: make(map[string]*v1beta1.PolicyDefinition),
	}
	resourceHandler, err := appkeeper.New(ctx, r.Client, app, h.keeperOptions)
	if err != nil {
		return nil, errors.Wrapf(err, "failed to create resourceKeeper")
	}
	h.resourceKeeper = resourceHandler
	return h, nil
}

// Dispatch apply manifests into k8s.
func (h *AppHandler) Dispatch(ctx context.Context, _ client.Client, cluster string, owner string, manifests ...*unstructured.Unstructured) error {
	manifests = multicluster.ResourcesWithClusterName(cluster, manifests...)
	if err := h.resourceKeeper.Dispatch(ctx, manifests, adoptFromContext(ctx)); err != nil {
		return h.keepRecordRefusal(err)
	}
	for _, mf := range manifests {
		if mf == nil {
			continue
		}
		if oam.GetCluster(mf) != "" {
			cluster = oam.GetCluster(mf)
		}
		ref := common.ClusterObjectReference{
			Cluster: cluster,
			Creator: owner,
			ObjectReference: corev1.ObjectReference{
				Name:       mf.GetName(),
				Namespace:  mf.GetNamespace(),
				Kind:       mf.GetKind(),
				APIVersion: mf.GetAPIVersion(),
			},
		}
		h.addAppliedResource(false, ref)
	}
	return nil
}

// Delete delete manifests from k8s.
func (h *AppHandler) Delete(ctx context.Context, _ client.Client, cluster string, owner string, manifest *unstructured.Unstructured) error {
	manifests := multicluster.ResourcesWithClusterName(cluster, manifest)
	if err := h.resourceKeeper.Delete(ctx, manifests); err != nil {
		return err
	}
	ref := common.ClusterObjectReference{
		Cluster: cluster,
		Creator: owner,
		ObjectReference: corev1.ObjectReference{
			Name:       manifest.GetName(),
			Namespace:  manifest.GetNamespace(),
			Kind:       manifest.GetKind(),
			APIVersion: manifest.GetAPIVersion(),
		},
	}
	h.deleteAppliedResource(ref)
	return nil
}

// addAppliedResource recorde applied resource.
// reconcile run at single threaded. So there is no need to consider to use locker.
func (h *AppHandler) addAppliedResource(previous bool, refs ...common.ClusterObjectReference) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, ref := range refs {
		if previous {
			for i, deleted := range h.deletedResources {
				if deleted.Equal(ref) {
					h.deletedResources = removeResources(h.deletedResources, i)
					return
				}
			}
		}

		found := false
		for _, current := range h.appliedResources {
			if current.Equal(ref) {
				found = true
				break
			}
		}
		if !found {
			h.appliedResources = append(h.appliedResources, ref)
		}
	}
}

func (h *AppHandler) deleteAppliedResource(ref common.ClusterObjectReference) {
	delIndex := -1
	for i, current := range h.appliedResources {
		if current.Equal(ref) {
			delIndex = i
		}
	}
	if delIndex < 0 {
		isDeleted := false
		for _, deleted := range h.deletedResources {
			if deleted.Equal(ref) {
				isDeleted = true
				break
			}
		}
		if !isDeleted {
			h.deletedResources = append(h.deletedResources, ref)
		}
	} else {
		h.appliedResources = removeResources(h.appliedResources, delIndex)
	}

}

func removeResources(elements []common.ClusterObjectReference, index int) []common.ClusterObjectReference {
	elements[index] = elements[len(elements)-1]
	return elements[:len(elements)-1]
}

// getServiceStatus get specified component status
func (h *AppHandler) getServiceStatus(svc common.ApplicationComponentStatus) common.ApplicationComponentStatus {
	for i := range h.services {
		current := h.services[i]
		if current.Equal(svc) {
			return current
		}
	}
	return svc
}

// addServiceStatus recorde the whole component status.
// reconcile run at single threaded. So there is no need to consider to use locker.
func (h *AppHandler) addServiceStatus(cover bool, svcs ...common.ApplicationComponentStatus) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, svc := range svcs {
		found := false
		for i := range h.services {
			current := h.services[i]
			if current.Equal(svc) {
				if cover {
					h.services[i] = svc
				}
				found = true
				break
			}
		}
		if !found {
			h.services = append(h.services, svc)
		}
	}
}

// collectTraitHealthStatus collect trait health status
func (h *AppHandler) collectTraitHealthStatus(comp *appfile.Component, tr *appfile.Trait, overrideNamespace string) (common.ApplicationTraitStatus, []*unstructured.Unstructured, error) {
	defer func(clusterName string) {
		comp.Ctx.SetCtx(pkgmulticluster.WithCluster(comp.Ctx.GetCtx(), clusterName))
	}(multicluster.ClusterNameInContext(comp.Ctx.GetCtx()))
	appRev := h.currentAppRev
	var (
		pCtx        = comp.Ctx
		appName     = appRev.Spec.Application.Name
		traitStatus = common.ApplicationTraitStatus{
			Type:    tr.Name,
			Healthy: true,
		}
		traitOverrideNamespace = overrideNamespace
		err                    error
	)
	if tr.FullTemplate.TraitDefinition.Spec.ControlPlaneOnly {
		traitOverrideNamespace = appRev.GetNamespace()
		pCtx.SetCtx(pkgmulticluster.WithCluster(pCtx.GetCtx(), pkgmulticluster.Local))
	}
	_accessor := util.NewApplicationResourceNamespaceAccessor(h.app.Namespace, traitOverrideNamespace)
	templateContext, err := tr.GetTemplateContext(pCtx, h.Client, _accessor)
	if err != nil {
		return common.ApplicationTraitStatus{}, nil, errors.WithMessagef(err, "app=%s, comp=%s, trait=%s, get template context error", appName, comp.Name, tr.Name)
	}
	if err != nil {
		return common.ApplicationTraitStatus{}, nil, errors.WithMessagef(err, "app=%s, comp=%s, trait=%s, evaluate status message error", appName, comp.Name, tr.Name)
	}
	statusResult, err := tr.EvalStatus(templateContext)
	if err != nil {
		klog.Warningf("app=%s, comp=%s, trait=%s, evaluate trait status error (best-effort): %v", appName, comp.Name, tr.Name, err)
	}
	if statusResult != nil {
		traitStatus.Healthy = statusResult.Healthy
		traitStatus.Message = statusResult.Message
		traitStatus.Details = statusResult.Details
	}
	return traitStatus, extractOutputs(templateContext), nil
}

// collectWorkloadHealthStatus collect workload health status
func (h *AppHandler) collectWorkloadHealthStatus(ctx context.Context, comp *appfile.Component, status *common.ApplicationComponentStatus, accessor util.NamespaceAccessor) (bool, *unstructured.Unstructured, []*unstructured.Unstructured, error) {
	var output *unstructured.Unstructured
	var outputs []*unstructured.Unstructured
	var (
		appRev  = h.currentAppRev
		appName = appRev.Spec.Application.Name
	)
	if comp.CapabilityCategory == types.TerraformCategory {
		var configuration terraforv1beta2.Configuration
		if err := h.Client.Get(ctx, client.ObjectKey{Name: comp.Name, Namespace: accessor.Namespace()}, &configuration); err != nil {
			if kerrors.IsNotFound(err) {
				var legacyConfiguration terraforv1beta1.Configuration
				if err := h.Client.Get(ctx, client.ObjectKey{Name: comp.Name, Namespace: accessor.Namespace()}, &legacyConfiguration); err != nil {
					return false, nil, nil, errors.WithMessagef(err, "app=%s, comp=%s, check health error", appName, comp.Name)
				}
				setStatus(status, legacyConfiguration.Status.ObservedGeneration, legacyConfiguration.Generation,
					legacyConfiguration.GetLabels(), appRev.Name, legacyConfiguration.Status.Apply.State, legacyConfiguration.Status.Apply.Message)
			} else {
				return false, nil, nil, errors.WithMessagef(err, "app=%s, comp=%s, check health error", appName, comp.Name)
			}
		} else {
			setStatus(status, configuration.Status.ObservedGeneration, configuration.Generation, configuration.GetLabels(),
				appRev.Name, configuration.Status.Apply.State, configuration.Status.Apply.Message)
		}
	} else {
		templateContext, err := comp.GetTemplateContext(comp.Ctx, h.Client, accessor)
		if err != nil {
			return false, nil, nil, errors.WithMessagef(err, "app=%s, comp=%s, get template context error", appName, comp.Name)
		}
		statusResult, err := comp.EvalStatus(templateContext)
		if err != nil {
			klog.Warningf("app=%s, comp=%s, evaluate workload status error (best-effort): %v", appName, comp.Name, err)
		}
		if statusResult != nil {
			status.Healthy = statusResult.Healthy
			if statusResult.Message != "" {
				status.Message = statusResult.Message
			}
			if statusResult.Details != nil {
				status.Details = statusResult.Details
			}
		} else {
			status.Healthy = false
		}
		output, outputs = extractOutputAndOutputs(templateContext)
	}
	return status.Healthy, output, outputs, nil
}

// nolint
// collectHealthStatus will collect health status of component, including component itself and traits.
func (h *AppHandler) collectHealthStatus(ctx context.Context, comp *appfile.Component, overrideNamespace string, skipWorkload bool, traitFilters ...TraitFilter) (*common.ApplicationComponentStatus, *unstructured.Unstructured, []*unstructured.Unstructured, bool, error) {
	output := new(unstructured.Unstructured)
	outputs := make([]*unstructured.Unstructured, 0)
	accessor := util.NewApplicationResourceNamespaceAccessor(h.app.Namespace, overrideNamespace)
	var (
		status = common.ApplicationComponentStatus{
			Name:               comp.Name,
			WorkloadDefinition: comp.FullTemplate.Reference.Definition,
			Healthy:            true,
			Details:            make(map[string]string),
			Namespace:          accessor.Namespace(),
			Cluster:            multicluster.ClusterNameInContext(ctx),
		}
		isHealth = true
		err      error
	)

	status = h.getServiceStatus(status)
	// Reported on every path out, including the ones that give up: the resolver
	// records what it knows before handing an error back, so a render that
	// failed still has something to say about why.
	defer func() { h.recordComponentSourceReads(comp, &status) }()
	if !skipWorkload {
		isHealth, output, outputs, err = h.collectWorkloadHealthStatus(ctx, comp, &status, accessor)
		if err != nil {
			return nil, nil, nil, false, err
		}
		status.WorkloadHealthy = isHealth
	}

	multiStagingEnabled := utilfeature.DefaultMutableFeatureGate.Enabled(features.MultiStageComponentApply)
	type traitKey struct {
		Type  string
		Index int
	}
	traitStatusByKey := make(map[traitKey]common.ApplicationTraitStatus, len(status.Traits))
	traitIndexByType := make(map[string]int)
	for _, ts := range status.Traits {
		key := traitKey{Type: ts.Type, Index: traitIndexByType[ts.Type]}
		traitIndexByType[ts.Type]++
		if _, exists := traitStatusByKey[key]; exists {
			continue
		}
		traitStatusByKey[key] = ts
	}
	addTraitStatus := func(key traitKey, ts common.ApplicationTraitStatus) {
		traitStatusByKey[key] = ts
	}
	traitIndexByType = make(map[string]int)
collectNext:
	for _, tr := range comp.Traits {
		key := traitKey{Type: tr.Name, Index: traitIndexByType[tr.Name]}
		traitIndexByType[tr.Name]++
		for _, filter := range traitFilters {
			// If filtered out by one of the filters
			if filter(*tr) {
				continue collectNext
			}
		}

		traitStatus, _outputs, err := h.collectTraitHealthStatus(comp, tr, overrideNamespace)
		if err != nil {
			return nil, nil, nil, false, err
		}
		outputs = append(outputs, _outputs...)

		isHealth = isHealth && traitStatus.Healthy
		if status.Message == "" && traitStatus.Message != "" {
			status.Message = traitStatus.Message
		}
		addTraitStatus(key, traitStatus)
	}
	if multiStagingEnabled && !status.WorkloadHealthy {
		for _, component := range h.currentAppRev.Spec.Application.Spec.Components {
			if component.Name != comp.Name {
				continue
			}
			traitIndexByType = make(map[string]int)
			for _, trait := range component.Traits {
				key := traitKey{Type: trait.Type, Index: traitIndexByType[trait.Type]}
				traitIndexByType[trait.Type]++
				if _, ok := traitStatusByKey[key]; ok {
					continue
				}
				traitStage, err := getTraitDispatchStage(h.Client, trait.Type, h.currentAppRev, h.app.Annotations)
				isPostDispatch := err == nil && traitStage == PostDispatch
				if isPostDispatch {
					addTraitStatus(
						key,
						common.ApplicationTraitStatus{
							Type:    trait.Type,
							Healthy: false,
							Pending: true,
							Message: "\u23f3 Waiting for component to be healthy",
						},
					)
				}
			}
			break
		}
	}
	status.Traits = slices.Collect(maps.Values(traitStatusByKey))
	componenthealth.Rollup(&status, !skipWorkload)
	h.addServiceStatus(true, status)
	return &status, output, outputs, isHealth, nil
}

// consumerValues renders the individual values one consumer took, each carrying
// the source attribute, the property it landed in, and the value.
//
// readerKind filters: a chained source's reads are recorded against the source
// that made them, so a component's entry must not claim them.
func consumerValues(src v1beta1.ApplicationSource, rs sources.SourceResolutionStatus,
	readerKind, readerName string) []common.SourceValue {
	if src.StatusPolicy != nil && src.StatusPolicy.ExposeConsumedValues != nil &&
		!*src.StatusPolicy.ExposeConsumedValues {
		return nil
	}
	maskSet := sourceMaskSet(src, rs)
	values := make([]common.SourceValue, 0, len(rs.Reads))
	for _, rd := range rs.Reads {
		if rd.ReaderKind != readerKind || rd.ReaderName != readerName {
			continue
		}
		val := sources.RedactValue(rd.SourceAttr, rd.Value, maskSet)
		out := common.SourceValue{SourceAttr: rd.SourceAttr, Property: rd.Property}
		if raw, err := mapToRawExtension(map[string]interface{}{"v": val}); err == nil && raw != nil {
			// Unwrap the single-key envelope mapToRawExtension needs.
			out.Value = unwrapValue(raw)
		}
		values = append(values, out)
	}
	sort.Slice(values, func(i, j int) bool {
		if values[i].Property != values[j].Property {
			return values[i].Property < values[j].Property
		}
		return values[i].SourceAttr < values[j].SourceAttr
	})
	if len(values) == 0 {
		return nil
	}
	return values
}

func sourceMaskSet(src v1beta1.ApplicationSource, rs sources.SourceResolutionStatus) map[string]struct{} {
	maskPaths := append([]string{}, rs.SensitivePaths...)
	if src.StatusPolicy != nil {
		maskPaths = append(maskPaths, src.StatusPolicy.MaskPaths...)
	}
	maskSet := make(map[string]struct{}, len(maskPaths))
	for _, p := range maskPaths {
		if p != "" {
			maskSet[p] = struct{}{}
		}
	}
	return maskSet
}

// recordSourceResolution folds one render's source resolution into the
// Application-level view, and notes who read what.
//
// Called for every surface that resolves sources, not just components: a
// workflow step has nowhere of its own to report, since its status type belongs
// to the workflow repo, which knows nothing of sources.
func (h *AppHandler) recordSourceResolution(kind, name, readerType, cluster, namespace string,
	resolved map[string]sources.SourceResolutionStatus) {
	if len(resolved) == 0 {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.sourceStatuses == nil {
		h.sourceStatuses = map[string]*common.ApplicationSourceStatus{}
	}
	for _, src := range h.app.Spec.Sources {
		rs, ok := resolved[src.Name]
		if !ok {
			continue
		}
		entry := h.sourceStatuses[src.Name]
		if entry == nil {
			entry = &common.ApplicationSourceStatus{Name: src.Name, Type: src.Type}
			h.sourceStatuses[src.Name] = entry
		}
		if rs.Type != "" {
			entry.Type = rs.Type
		}
		// The binding's own phase is the worst any reader saw. A source failing in
		// one cluster and fine in another is a problem, and reporting the last
		// render's answer would let which cluster reconciled last decide.
		if phase := reportedSourcePhase(rs); sourcePhaseRank(phase) > sourcePhaseRank(entry.Phase) {
			entry.Phase = phase
		}
		mergeResolution(entry, rs, cluster)
		if len(rs.ConsumedFields) == 0 {
			continue
		}
		consumer := common.SourceConsumer{
			DefinitionKind: kind,
			Name:           name,
			Type:           readerType,
			Cluster:        cluster,
			Namespace:      namespace,
			Values:         consumerValues(src, rs, "", ""),
		}
		// A reader is recorded once, with what each of its recordings read. A
		// component is recorded again when refreshSourceDrivenComponents renders
		// it a second time in one reconcile, and a workflow step resolves its
		// forEach.items and its properties separately. A placement is part of the
		// identity: the same component in two clusters is two readers.
		replaced := false
		for i, existing := range entry.ConsumedBy {
			if existing.DefinitionKind == consumer.DefinitionKind &&
				existing.Name == consumer.Name &&
				existing.Cluster == consumer.Cluster &&
				existing.Namespace == consumer.Namespace {
				consumer.Values = mergeSourceValues(existing.Values, consumer.Values)
				entry.ConsumedBy[i] = consumer
				replaced = true
				break
			}
		}
		if !replaced {
			entry.ConsumedBy = append(entry.ConsumedBy, consumer)
		}
	}
}

// mergeResolution folds one render's view of a binding into the per-entry list.
//
// Keyed by the storage key, because that is what a resolution is. A source keyed
// on the cluster has an entry per cluster; one keyed on the component has an
// entry per component inside a single cluster. Keying this by cluster would
// collapse the second case and invent entries in the first.
// mergeSourceValues is a reader's values from two recordings, one per property
// and source attribute, the later recording's value winning.
func mergeSourceValues(earlier, later []common.SourceValue) []common.SourceValue {
	if len(earlier) == 0 {
		return later
	}
	type key struct{ property, attr string }
	seen := map[key]bool{}
	out := append([]common.SourceValue{}, later...)
	for _, v := range later {
		seen[key{v.Property, v.SourceAttr}] = true
	}
	for _, v := range earlier {
		if !seen[key{v.Property, v.SourceAttr}] {
			out = append(out, v)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Property != out[j].Property {
			return out[i].Property < out[j].Property
		}
		return out[i].SourceAttr < out[j].SourceAttr
	})
	return out
}

func mergeResolution(entry *common.ApplicationSourceStatus, rs sources.SourceResolutionStatus, cluster string) {
	// Named here as well as on the binding: the two are written from one
	// resolution, so a phase reported on only one of them has the binding
	// disagreeing with the entry it is reporting.
	phase := reportedSourcePhase(rs)
	if rs.Config == "" && phase == "" {
		return
	}
	for i := range entry.Resolutions {
		if entry.Resolutions[i].StorageKey != rs.Config {
			continue
		}
		got := &entry.Resolutions[i]
		if sourcePhaseRank(phase) > sourcePhaseRank(got.Phase) {
			got.Phase = phase
			got.Message = rs.Message
		}
		if rs.ExpiresAt != "" {
			got.ExpiresAt = rs.ExpiresAt
		}
		addCluster(got, cluster)
		return
	}
	res := common.SourceResolution{
		StorageKey: rs.Config,
		Phase:      phase,
		ExpiresAt:  rs.ExpiresAt,
		Message:    rs.Message,
	}
	addCluster(&res, cluster)
	entry.Resolutions = append(entry.Resolutions, res)
}

// addCluster records a cluster this entry served, once. A reader with no
// placement - a workflow step - contributes none.
func addCluster(res *common.SourceResolution, cluster string) {
	if cluster == "" {
		return
	}
	for _, c := range res.Clusters {
		if c == cluster {
			return
		}
	}
	res.Clusters = append(res.Clusters, cluster)
}

// keepStepSourceReads keeps, for this reconcile's report, what the current run's
// workflow steps read as the last report gave it. A step resolves its sources
// when it runs, so a reconcile in which it does not run records nothing for it;
// a new run starts with no step run, and so with nothing kept.
func (h *AppHandler) keepStepSourceReads() {
	if h.app.Status.Workflow == nil {
		return
	}
	ran := map[string]bool{}
	for _, s := range h.app.Status.Workflow.Steps {
		ran[s.Name] = true
		for _, sub := range s.SubStepsStatus {
			ran[sub.Name] = true
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, prev := range h.app.Status.Sources {
		var kept []common.SourceConsumer
		for _, c := range prev.ConsumedBy {
			if c.DefinitionKind == sourceKindWorkflowStep && ran[c.Name] {
				kept = append(kept, c)
			}
		}
		if len(kept) == 0 {
			continue
		}
		if h.keptSourceReads == nil {
			h.keptSourceReads = map[string]*common.ApplicationSourceStatus{}
		}
		entry := prev.DeepCopy()
		entry.ConsumedBy = kept
		h.keptSourceReads[prev.Name] = entry
	}
}

// withKeptReads is a source's entry for the report: what was read this
// reconcile, which wins, with the kept step readers that did not read again and
// the kept resolutions whose storage key no live read resolved; or, where
// nothing read the source this reconcile, the kept entry as it was. Kept
// resolutions travel with kept readers, so a step that read again reports only
// what it read this time.
func withKeptReads(live, kept *common.ApplicationSourceStatus) *common.ApplicationSourceStatus {
	if kept == nil {
		return live
	}
	if live == nil {
		return kept
	}
	out := live.DeepCopy()
	keptAny := false
	for _, c := range kept.ConsumedBy {
		found := false
		for _, have := range out.ConsumedBy {
			if have.DefinitionKind == c.DefinitionKind && have.Name == c.Name &&
				have.Cluster == c.Cluster && have.Namespace == c.Namespace {
				found = true
				break
			}
		}
		if !found {
			out.ConsumedBy = append(out.ConsumedBy, c)
			keptAny = true
		}
	}
	if !keptAny {
		return out
	}
	for _, res := range kept.Resolutions {
		found := false
		for _, have := range out.Resolutions {
			if have.StorageKey == res.StorageKey {
				found = true
				break
			}
		}
		if !found {
			out.Resolutions = append(out.Resolutions, res)
		}
	}
	return out
}

// sourceStatusList renders the accumulated view in spec order, so the report
// reads in the order the bindings were declared rather than in map order.
//
// A binding nothing read still appears, as Unused. Silence would be ambiguous
// with a binding that failed.
func (h *AppHandler) sourceStatusList() []common.ApplicationSourceStatus {
	if len(h.app.Spec.Sources) == 0 {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]common.ApplicationSourceStatus, 0, len(h.app.Spec.Sources))
	autoUpdateDefault := sourceAutoUpdateDefault()
	_, pinned := h.app.GetAnnotations()[oam.AnnotationPublishVersion]
	// Once the workflow has settled, a reconcile that rendered nothing learned
	// nothing, so each binding keeps what was last reported: the reconcile that
	// lands a failed workflow runs no steps, and the failure that run found is
	// what a reader needs to see.
	//
	// Only once it has settled, because a run that has not started has read
	// nothing and the last run's answer would speak for a run that has not
	// happened. And only when nothing rendered, because a render that read
	// another binding and not this one is evidence this one is no longer read,
	// which is the only evidence there is: an unread binding is never recorded.
	// Captured on the first call, because the controller reports twice in one
	// reconcile and replaces the workflow status between the two: the second
	// call is the one that can see a run settle, and reading the live status
	// there would find the Unused this call wrote.
	if !h.sourcesCaptured {
		h.lastReportedSources = make([]common.ApplicationSourceStatus, 0, len(h.app.Status.Sources))
		for i := range h.app.Status.Sources {
			h.lastReportedSources = append(h.lastReportedSources, *h.app.Status.Sources[i].DeepCopy())
		}
		h.sourcesCaptured = true
	}
	wf := h.app.Status.Workflow
	lastReported := map[string]*common.ApplicationSourceStatus{}
	if wf != nil && (wf.Finished || wf.Terminated) && len(h.sourceStatuses) == 0 {
		for i := range h.lastReportedSources {
			prev := h.lastReportedSources[i]
			if prev.Phase != "" && prev.Phase != sourcePhaseUnused {
				lastReported[prev.Name] = prev.DeepCopy()
			}
		}
	}
	for _, src := range h.app.Spec.Sources {
		entry := common.ApplicationSourceStatus{Name: src.Name, Type: src.Type, Phase: sourcePhaseUnused}
		// The last report is the base this reconcile reports over, so a kept
		// step's reads add to it rather than standing in for it: the kept entry
		// carries that step's consumers alone.
		base := h.sourceStatuses[src.Name]
		if base == nil {
			base = lastReported[src.Name]
		}
		if got := withKeptReads(base, h.keptSourceReads[src.Name]); got != nil {
			entry = *got
			if entry.Phase == "" {
				entry.Phase = sourcePhaseResolved
			}
		}
		effective := sourceAutoUpdateEnabled(src, autoUpdateDefault, pinned)
		entry.AutoUpdate = &effective
		// A bool cannot say why it is false, and one case is worth the words: the
		// default would have turned it on and a pin took it away. The other two -
		// the gate is off, or the author set autoUpdate: false - need no message.
		// Being off by default is the normal state of every binding in every
		// Application, so reporting it would put a sentence nobody needs on all
		// of them, and an author who set false already knows.
		if !effective && pinned && sourceAutoUpdateEnabled(src, autoUpdateDefault, false) && entry.Message == "" {
			entry.Message = "autoUpdate suppressed: the Application is pinned by app.oam.dev/publishVersion; set autoUpdate: true on the binding to keep it live"
		}
		out = append(out, entry)
	}
	return out
}

// recordComponentSourceReads folds this component render's source resolution
// into the Application-level report.
//
// There is deliberately no per-component copy. Which binding, which attribute
// and which value all appear in AppStatus.Sources[].ConsumedBy, alongside the
// property each value landed in and where the component was placed, so a second
// list would be less information stored twice.
func (h *AppHandler) recordComponentSourceReads(comp *appfile.Component, status *common.ApplicationComponentStatus) {
	if len(h.app.Spec.Sources) == 0 || comp == nil || comp.Ctx == nil {
		return
	}
	resolvedStatuses, _ := comp.Ctx.GetData(sources.SourceResolutionStatusKey).(map[string]sources.SourceResolutionStatus)
	// The context reports the local cluster as an empty string, but empty already
	// means "not placed" for a reader like a workflow step. Name it, so the two
	// are distinguishable in the stored status and not only in whatever renders
	// it.
	cluster := status.Cluster
	if cluster == "" {
		cluster = multicluster.ClusterLocalName
	}
	h.recordSourceResolution(sourceKindComponent, status.Name, comp.Type, cluster, status.Namespace, resolvedStatuses)
}

func mapToRawExtension(v map[string]interface{}) (*runtime.RawExtension, error) {
	bt, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return &runtime.RawExtension{Raw: bt}, nil
}

func setStatus(status *common.ApplicationComponentStatus, observedGeneration, generation int64, labels map[string]string,
	appRevName string, state terraformtypes.ConfigurationState, message string) {
	isLatest := func() bool {
		if observedGeneration != 0 && observedGeneration != generation {
			return false
		}
		// Use AppRevision to avoid getting the configuration before the patch.
		if v, ok := labels[oam.LabelAppRevision]; ok {
			if v != appRevName {
				return false
			}
		}
		return true
	}
	status.Message = message
	if !isLatest() || state != terraformtypes.Available {
		status.Healthy = false
		return
	}
	status.Healthy = true
}

// ApplyPolicies will render policies into manifests from appfile and dispatch them
// Note the builtin policy like apply-once, shared-resource, etc. is not handled here.
func (h *AppHandler) ApplyPolicies(ctx context.Context, af *appfile.Appfile) error {
	if ctx, ok := ctx.(monitorContext.Context); ok {
		subCtx := ctx.Fork("apply-policies", monitorContext.DurationMetric(func(v float64) {
			metrics.AppReconcileStageDurationHistogram.WithLabelValues("apply-policies").Observe(v)
		}))
		defer subCtx.Commit("finish apply policies")
	}
	policyManifests, err := af.GeneratePolicyManifests(ctx, h.Client)
	if err != nil {
		return errors.Wrapf(err, "failed to render policy manifests")
	}
	if len(policyManifests) > 0 {
		for _, policyManifest := range policyManifests {
			util.AddLabels(policyManifest, map[string]string{
				oam.LabelAppName:      h.app.GetName(),
				oam.LabelAppNamespace: h.app.GetNamespace(),
			})
		}
		if err = h.Dispatch(ctx, h.Client, "", common.PolicyResourceCreator, policyManifests...); err != nil {
			return errors.Wrapf(err, "failed to dispatch policy manifests")
		}
	}
	return nil
}

func extractOutputAndOutputs(templateContext map[string]interface{}) (*unstructured.Unstructured, []*unstructured.Unstructured) {
	output := new(unstructured.Unstructured)
	if templateContext["output"] != nil {
		output = &unstructured.Unstructured{Object: templateContext["output"].(map[string]interface{})}
	}
	outputs := extractOutputs(templateContext)
	return output, outputs
}

func extractOutputs(templateContext map[string]interface{}) []*unstructured.Unstructured {
	outputs := make([]*unstructured.Unstructured, 0)
	if templateContext["outputs"] != nil {
		for k, v := range templateContext["outputs"].(map[string]interface{}) {
			obj := &unstructured.Unstructured{Object: v.(map[string]interface{})}
			labels := obj.GetLabels()
			if labels == nil {
				labels = map[string]string{}
			}
			if labels[oam.TraitResource] == "" && k != "" {
				labels[oam.TraitResource] = k
			}
			obj.SetLabels(labels)
			outputs = append(outputs, obj)
		}
	}
	return outputs
}

// applyPostDispatchTraits applies PostDispatch stage traits for healthy components.
// This is called after the workflow succeeds and component health is confirmed.
func (h *AppHandler) applyPostDispatchTraits(ctx monitorContext.Context, appParser *appfile.Parser, af *appfile.Appfile) error {
	// The reconciler calls this with its own context, which names no requester.
	// Reads made for the Application act as its requester, as in the workflow's
	// apply; writes already do, through the resource keeper.
	reqCtx := auth.ContextWithUserInfo(ctx.GetContext(), h.app)
	// A component whose traits fail does not hold back the others': every
	// failure is reported, once every component has had its turn.
	var errs []error
	for _, svc := range h.services {
		workloadHealthy := svc.WorkloadHealthy
		if !workloadHealthy && svc.Healthy {
			workloadHealthy = true
		}
		if !workloadHealthy {
			continue
		}

		// Find the component spec
		var comp common.ApplicationComponent
		found := false
		for _, c := range h.app.Spec.Components {
			if c.Name == svc.Name {
				comp = c
				found = true
				break
			}
		}
		if !found {
			continue
		}

		// Parse the component to get all traits
		wl, err := appParser.ParseComponentFromRevisionAndClient(ctx.GetContext(), comp, h.currentAppRev)
		if err != nil {
			errs = append(errs, errors.WithMessagef(err, "failed to parse component %s for PostDispatch traits", comp.Name))
			continue
		}

		// Filter to keep ONLY PostDispatch traits
		var postDispatchTraits []*appfile.Trait
		for _, trait := range wl.Traits {
			if trait.FullTemplate.TraitDefinition.Spec.Stage == v1beta1.PostDispatch {
				postDispatchTraits = append(postDispatchTraits, trait)
			}
		}

		if len(postDispatchTraits) == 0 {
			continue
		}

		// Rendered from the stored spec, so its component reads are answered here,
		// for the traits rendered. One that cannot be answered holds back this
		// component's traits only, and is not a failure.
		scope, err := h.componentReads().deliver(reqCtx, withRenderedTraits(comp, wl.Traits, postDispatchTraits),
			af.Components, svc.Cluster, svc.Namespace)
		if err != nil {
			if sources.IsComponentReadNotReady(err) {
				h.recordWaiting(comp, svc.Cluster, svc.Namespace, err)
			} else {
				errs = append(errs, errors.WithMessagef(err, "failed to deliver component reads to %s for PostDispatch traits", svc.Name))
			}
			continue
		}

		wl.Traits = postDispatchTraits

		// Generate manifest with context that includes live workload status.
		// noLiveOutput is why it does not, when it does not: a trait that reads
		// context.output.status then fails, and its error has to say so.
		var noLiveOutput string
		manifest, err := af.GenerateComponentManifest(wl, func(ctxData *velaprocess.ContextData) {
			withComponentScope(ctxData, scope)
			if svc.Namespace != "" {
				ctxData.Namespace = svc.Namespace
			}
			if svc.Cluster != "" {
				ctxData.Cluster = svc.Cluster
			} else {
				ctxData.Cluster = pkgmulticluster.Local
			}
			ctxData.ClusterVersion = multicluster.GetVersionInfoFromObject(
				pkgmulticluster.WithCluster(ctx.GetContext(), types.ClusterLocalName),
				h.Client,
				ctxData.Cluster,
			)

			// Fetch live workload status for PostDispatch traits to use if it's created on the cluster
			object, refused, err := h.liveWorkloadOutput(reqCtx, wl, ctxData)
			if err != nil {
				ctx.Error(err, "failed to fetch workload output resource for component %s", comp.Name)
				noLiveOutput = err.Error()
				return
			}
			noLiveOutput = refused
			if object != nil {
				ctxData.Output = object
			}
		})
		if err != nil {
			err = postDispatchManifestError(err, comp.Name, noLiveOutput)
			errs = append(errs, err)
			h.addServiceStatus(true, withFailedPostDispatchTraits(svc, postDispatchTraits, err.Error()))
			continue
		}
		if err := af.SetOAMContract(manifest); err != nil {
			return errors.WithMessagef(err, "failed to set the OAM contract on PostDispatch traits of component %s", comp.Name)
		}

		// Render traits
		_, readyTraits, err := renderComponentsAndTraits(manifest, h.currentAppRev, svc.Cluster, svc.Namespace)
		if err != nil {
			errs = append(errs, errors.WithMessagef(err, "failed to render PostDispatch traits for component %s", comp.Name))
			continue
		}

		// Add app ownership labels
		for _, trait := range readyTraits {
			util.AddLabels(trait, map[string]string{
				oam.LabelAppName:      h.app.GetName(),
				oam.LabelAppNamespace: h.app.GetNamespace(),
			})
		}

		// Dispatch the traits, adopting any a Component of this component still controls.
		dispatchCtx := contextWithAdoptFrom(multicluster.ContextWithClusterName(ctx.GetContext(), svc.Cluster), h.dispatchedFrom(comp.Name))
		if err := h.Dispatch(dispatchCtx, h.Client, svc.Cluster, common.WorkflowResourceCreator, readyTraits...); err != nil {
			errs = append(errs, errors.WithMessagef(err, "failed to dispatch PostDispatch traits for component %s", comp.Name))
			continue
		}
		// Restore all traits and collect health status to update the application status.
		//
		// Why this is necessary:
		// When the workflow is in "executing" state (e.g., one component is unhealthy),
		// the reconcile loop returns early after applyPostDispatchTraits() and does NOT
		// call evalStatus(). This means collectHealthStatus() would never be called for
		// the healthy component's traits.
		//
		// During the initial workflow apply, prepareWorkloadAndManifests() filters out
		// PostDispatch traits when serviceHealthy=false, so the status only contains
		// non-PostDispatch traits (like "scaler"). Without this explicit call here,
		// PostDispatch traits would be dispatched to the cluster but never reflected
		// in the application status.
		//
		healthCtx := multicluster.ContextWithClusterName(reqCtx, svc.Cluster)
		// Health and status templates read live objects through the component's
		// own context, as in the workflow's apply.
		wl.Ctx.SetCtx(healthCtx)
		if _, _, _, _, err := h.collectHealthStatus(healthCtx, wl, svc.Namespace, false); err != nil {
			ctx.Error(err, "failed to refresh PostDispatch trait status", "component", comp.Name)
		}
	}
	return velaerrors.AggregateErrors(errs)
}

// withFailedPostDispatchTraits returns svc with traits recorded as unhealthy
// with msg, in place of any status they had, so a trait that fails to render
// shows in status.services instead of being left out.
func withFailedPostDispatchTraits(svc common.ApplicationComponentStatus, traits []*appfile.Trait, msg string) common.ApplicationComponentStatus {
	failed := make(map[string]bool, len(traits))
	for _, tr := range traits {
		failed[tr.Name] = true
	}
	statuses := make([]common.ApplicationTraitStatus, 0, len(svc.Traits)+len(traits))
	for _, ts := range svc.Traits {
		if !failed[ts.Type] {
			statuses = append(statuses, ts)
		}
	}
	for _, tr := range traits {
		statuses = append(statuses, common.ApplicationTraitStatus{Type: tr.Name, Healthy: false, Message: msg})
	}
	svc.Traits = statuses
	svc.Healthy = false
	return svc
}

// postDispatchManifestError is the failure to generate a component's PostDispatch
// traits. noLiveOutput is why context.output held no live workload, when it did
// not: a trait that reads its status fails for that reason, so the error names it.
func postDispatchManifestError(err error, component, noLiveOutput string) error {
	err = errors.WithMessagef(err, "failed to generate manifest for PostDispatch traits of component %s", component)
	if noLiveOutput == "" {
		return err
	}
	return errors.WithMessagef(err, "context.output is the rendered workload, with no live status (%s)", noLiveOutput)
}

// Phases reported on AppStatus.Sources, from the package that writes them.
const (
	sourcePhaseResolved = sources.PhaseResolved
	sourcePhaseStale    = sources.PhaseStale
	sourcePhaseFailed   = sources.PhaseFailed
	sourcePhaseUnused   = sources.PhaseUnused
)

// reportedSourcePhase names a resolution in the Application's own vocabulary.
// The resolver reports a value served past its TTL as resolved and flags it,
// because a value is in hand; Stale is this layer's word for that pair.
func reportedSourcePhase(rs sources.SourceResolutionStatus) string {
	if rs.Stale && rs.Phase == sourcePhaseResolved {
		return sourcePhaseStale
	}
	return rs.Phase
}

// sourcePhaseRank orders the phases a reader can report, worst highest, so a
// binding keeps the worst any reader saw rather than whichever cluster
// reconciled last. Unused is not ranked: it is the value a binding starts at
// when nothing read it, not something a reader reports.
func sourcePhaseRank(phase string) int {
	switch phase {
	case sourcePhaseFailed:
		return 3
	case sourcePhaseStale:
		return 2
	case sourcePhaseResolved:
		return 1
	default:
		return 0
	}
}

// Definition kinds reported on SourceConsumer.
const (
	sourceKindComponent    = "component"
	sourceKindTrait        = "trait"
	sourceKindWorkflowStep = "workflowstep"
	sourceKindPolicy       = "policy"
)

// unwrapValue pulls the single value back out of the envelope mapToRawExtension
// requires, so a read reports its value directly rather than nested under a key.
func unwrapValue(raw *runtime.RawExtension) *runtime.RawExtension {
	var wrapper map[string]json.RawMessage
	if err := json.Unmarshal(raw.Raw, &wrapper); err != nil {
		return nil
	}
	inner, ok := wrapper["v"]
	if !ok {
		return nil
	}
	return &runtime.RawExtension{Raw: inner}
}
