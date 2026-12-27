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
	"maps"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/pkg/errors"
	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	monitorContext "github.com/kubevela/pkg/monitor/context"
	pkgmulticluster "github.com/kubevela/pkg/multicluster"
	terraformtypes "github.com/oam-dev/terraform-controller/api/types"
	terraforv1beta1 "github.com/oam-dev/terraform-controller/api/v1beta1"
	terraforv1beta2 "github.com/oam-dev/terraform-controller/api/v1beta2"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/appfile"
	"github.com/oam-dev/kubevela/pkg/auth"
	velaprocess "github.com/oam-dev/kubevela/pkg/cue/process"
	"github.com/oam-dev/kubevela/pkg/features"
	"github.com/oam-dev/kubevela/pkg/monitor/metrics"
	"github.com/oam-dev/kubevela/pkg/multicluster"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/oam/util"
	"github.com/oam-dev/kubevela/pkg/resourcekeeper"
	"github.com/oam-dev/kubevela/pkg/resourcetracker"
	velaerrors "github.com/oam-dev/kubevela/pkg/utils/errors"
)

// AppHandler handles application reconcile
type AppHandler struct {
	client.Client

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

	// recordRefusal is a dispatch's refusal at the tracker decode ceiling in this reconcile
	// (keepRecordRefusal), reported as resourcesRecordedCondition.
	recordRefusal atomic.Pointer[resourcetracker.RecordRefusedError]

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
	resourceHandler, err := resourcekeeper.NewResourceKeeper(ctx, r.Client, app)
	if err != nil {
		return nil, errors.Wrapf(err, "failed to create resourceKeeper")
	}
	return &AppHandler{
		Client:                      r.Client,
		app:                         app,
		resourceKeeper:              resourceHandler,
		applicationScopedPolicyDefs: make(map[string]*v1beta1.PolicyDefinition),
	}, nil
}

// Dispatch apply manifests into k8s.
func (h *AppHandler) Dispatch(ctx context.Context, _ client.Client, cluster string, owner string, manifests ...*unstructured.Unstructured) error {
	manifests = multicluster.ResourcesWithClusterName(cluster, manifests...)
	if err := h.resourceKeeper.Dispatch(ctx, manifests, nil); err != nil {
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
	traitHealthy := true
	for _, ts := range traitStatusByKey {
		if ts.Pending {
			continue
		}
		if !ts.Healthy {
			traitHealthy = false
			break
		}
	}
	if !skipWorkload {
		status.Healthy = status.WorkloadHealthy && traitHealthy
	} else if !traitHealthy {
		status.Healthy = false
		if status.Message == "" {
			status.Message = "traits are not healthy"
		}
	}
	status.Traits = slices.Collect(maps.Values(traitStatusByKey))
	h.addServiceStatus(true, status)
	return &status, output, outputs, isHealth, nil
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

		// The traits render and dispatch together, so a failure is recorded on
		// each of them. The workload stays healthy, as judged above, so that the
		// next reconcile tries the traits again.
		fail := func(err error) {
			errs = append(errs, err)
			failed := withFailedPostDispatchTraits(svc, postDispatchTraits, err.Error())
			failed.WorkloadHealthy = workloadHealthy
			h.addServiceStatus(true, failed)
		}

		wl.Traits = postDispatchTraits

		// Generate manifest with context that includes live workload status.
		// noLiveOutput is why it does not, when it does not: a trait that reads
		// context.output.status then fails, and its error has to say so.
		var noLiveOutput string
		manifest, err := af.GenerateComponentManifest(wl, func(ctxData *velaprocess.ContextData) {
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
			fail(postDispatchManifestError(err, comp.Name, noLiveOutput))
			continue
		}

		// Render traits
		_, readyTraits, err := renderComponentsAndTraits(manifest, h.currentAppRev, svc.Cluster, svc.Namespace)
		if err != nil {
			fail(errors.WithMessagef(err, "failed to render PostDispatch traits for component %s", comp.Name))
			continue
		}

		// Add app ownership labels
		for _, trait := range readyTraits {
			util.AddLabels(trait, map[string]string{
				oam.LabelAppName:      h.app.GetName(),
				oam.LabelAppNamespace: h.app.GetNamespace(),
			})
		}

		// Dispatch the traits
		dispatchCtx := multicluster.ContextWithClusterName(ctx.GetContext(), svc.Cluster)
		if err := h.Dispatch(dispatchCtx, h.Client, svc.Cluster, common.WorkflowResourceCreator, readyTraits...); err != nil {
			fail(errors.WithMessagef(err, "failed to dispatch PostDispatch traits for component %s", comp.Name))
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
// or dispatch shows in status.services instead of being left out.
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
