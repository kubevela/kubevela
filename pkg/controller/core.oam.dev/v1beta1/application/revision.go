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
	"sort"
	"strconv"
	"strings"

	"github.com/hashicorp/go-version"
	"github.com/kubevela/pkg/util/k8s"
	"github.com/pkg/errors"
	corev1 "k8s.io/api/core/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ktypes "k8s.io/apimachinery/pkg/types"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	"k8s.io/klog/v2"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubevela/pkg/util/compression"

	wfTypesv1alpha1 "github.com/kubevela/pkg/apis/oam/v1alpha1"
	"github.com/kubevela/pkg/controller/sharding"
	monitorContext "github.com/kubevela/pkg/monitor/context"
	workflowv1alpha1 "github.com/kubevela/workflow/api/v1alpha1"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1alpha1"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/appfile"
	"github.com/oam-dev/kubevela/pkg/appkeeper"
	"github.com/oam-dev/kubevela/pkg/cache"
	"github.com/oam-dev/kubevela/pkg/component"
	common2 "github.com/oam-dev/kubevela/pkg/controller/common"
	"github.com/oam-dev/kubevela/pkg/controller/utils"
	"github.com/oam-dev/kubevela/pkg/features"
	"github.com/oam-dev/kubevela/pkg/legacy"
	"github.com/oam-dev/kubevela/pkg/monitor/metrics"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/oam/util"
	"github.com/oam-dev/kubevela/pkg/resourcetracker"
	"github.com/oam-dev/kubevela/pkg/sources"
)

type contextKey int

var (
	// DisableAllComponentRevision disable component revision creation
	DisableAllComponentRevision = false
	// DisableAllApplicationRevision disable application revision creation
	DisableAllApplicationRevision = false
)

func contextWithComponentNamespace(ctx context.Context, ns string) context.Context {
	return context.WithValue(ctx, ComponentNamespaceContextKey, ns)
}

func componentNamespaceFromContext(ctx context.Context) string {
	ns, _ := ctx.Value(ComponentNamespaceContextKey).(string)
	return ns
}

func contextWithReplicaKey(ctx context.Context, key string) context.Context {
	return context.WithValue(ctx, ReplicaKeyContextKey, key)
}

func replicaKeyFromContext(ctx context.Context) string {
	key, _ := ctx.Value(ReplicaKeyContextKey).(string)
	return key
}

// PrepareCurrentAppRevision will generate a pure revision without metadata and rendered result
// the generated revision will be compare with the last revision to see if there's any difference.
func (h *AppHandler) PrepareCurrentAppRevision(ctx context.Context, af *appfile.Appfile) error {
	if ctx, ok := ctx.(monitorContext.Context); ok {
		subCtx := ctx.Fork("prepare-current-appRevision", monitorContext.DurationMetric(func(v float64) {
			metrics.AppReconcileStageDurationHistogram.WithLabelValues("prepare-current-apprev").Observe(v)
		}))
		defer subCtx.Commit("finish prepare current appRevision")
	}

	if af.AppRevision != nil {
		h.isNewRevision = false
		h.latestAppRev = af.AppRevision
		h.currentAppRev = af.AppRevision
		h.currentRevHash = af.AppRevisionHash
		return nil
	}

	appRev, appRevisionHash, err := h.gatherRevisionSpec(af)
	if err != nil {
		return err
	}
	h.currentAppRev = appRev
	h.currentRevHash = appRevisionHash
	if err := h.getLatestAppRevision(ctx); err != nil {
		return err
	}

	var needGenerateRevision bool
	h.listedRevisionNames = nil
	h.isNewRevision, needGenerateRevision, err = h.currentAppRevIsNew(ctx)
	if err != nil {
		return err
	}
	if h.isNewRevision && needGenerateRevision {
		// Name it after every existing revision, not just the latest: an app
		// edited back to an older spec points its latest revision at that older
		// one, and latest+1 would overwrite a revision that is already there.
		names, err := h.revisionNames(ctx)
		if err != nil {
			return err
		}
		h.currentAppRev.Name, _ = utils.NextAppRevision(h.app, names)
	}

	// MUST pass app revision name to appfile
	// appfile depends it to render resources and do health checking
	af.AppRevisionName = h.currentAppRev.Name
	af.AppRevisionHash = h.currentRevHash
	return nil
}

// revisionNames returns the names of the app's revisions, reusing the list
// currentAppRevIsNew made. With revisions disabled none are kept, so there is
// nothing to list.
func (h *AppHandler) revisionNames(ctx context.Context) ([]string, error) {
	if h.listedRevisionNames != nil || DisableAllApplicationRevision {
		return h.listedRevisionNames, nil
	}
	revs, err := GetAppRevisions(ctx, h.Client, h.app.Name, h.app.Namespace)
	if err != nil {
		return nil, errors.Wrap(err, "failed to list app revisions")
	}
	names := make([]string, 0, len(revs))
	for _, rev := range revs {
		names = append(names, rev.Name)
	}
	return names, nil
}

// gatherRevisionSpec will gather all revision spec without metadata and rendered result.
// the gathered Revision spec will be enough to calculate the hash and compare with the old revision
func (h *AppHandler) gatherRevisionSpec(af *appfile.Appfile) (*v1beta1.ApplicationRevision, string, error) {
	copiedApp := h.app.DeepCopy()
	// We better to remove all object status in the appRevision
	copiedApp.Status = common.AppStatus{}

	// Normalize component properties (RawExtension) to ensure consistent JSON encoding
	// This prevents spurious revision creation due to JSON field order/formatting differences
	for i := range copiedApp.Spec.Components {
		if copiedApp.Spec.Components[i].Properties != nil && copiedApp.Spec.Components[i].Properties.Raw != nil {
			// Decode and re-encode to normalize JSON
			var obj map[string]interface{}
			if err := json.Unmarshal(copiedApp.Spec.Components[i].Properties.Raw, &obj); err == nil {
				if normalized, err := json.Marshal(obj); err == nil {
					copiedApp.Spec.Components[i].Properties.Raw = normalized
				}
			}
		}
	}

	appRev := &v1beta1.ApplicationRevision{
		Spec: v1beta1.ApplicationRevisionSpec{
			ApplicationRevisionCompressibleFields: v1beta1.ApplicationRevisionCompressibleFields{
				Application:             *copiedApp,
				ComponentDefinitions:    make(map[string]*v1beta1.ComponentDefinition),
				WorkloadDefinitions:     make(map[string]v1beta1.WorkloadDefinition),
				TraitDefinitions:        make(map[string]*v1beta1.TraitDefinition),
				PolicyDefinitions:       make(map[string]v1beta1.PolicyDefinition),
				WorkflowStepDefinitions: make(map[string]*v1beta1.WorkflowStepDefinition),
				SourceDefinitions:       make(map[string]*v1beta1.SourceDefinition),
				Policies:                make(map[string]v1alpha1.Policy),
			},
		},
	}

	// If af is nil, skip gathering definitions from appfile
	// This can happen in tests that only need to test the JSON normalization behavior
	if af == nil {
		hash, err := ComputeAppRevisionHash(appRev)
		if err != nil {
			return nil, "", errors.Wrapf(err, "failed to compute hash for application revision")
		}
		return appRev, hash, nil
	}

	for _, w := range af.ParsedComponents {
		if w == nil {
			continue
		}
		if w.FullTemplate.ComponentDefinition != nil {
			cd := w.FullTemplate.ComponentDefinition.DeepCopy()
			cd.Status = v1beta1.ComponentDefinitionStatus{}
			appRev.Spec.ComponentDefinitions[w.FullTemplate.ComponentDefinition.Name] = cd.DeepCopy()
		}
		if w.FullTemplate.WorkloadDefinition != nil {
			wd := w.FullTemplate.WorkloadDefinition.DeepCopy()
			wd.Status = v1beta1.WorkloadDefinitionStatus{}
			appRev.Spec.WorkloadDefinitions[w.FullTemplate.WorkloadDefinition.Name] = *wd
		}
		for _, t := range w.Traits {
			if t == nil {
				continue
			}
			if t.FullTemplate.TraitDefinition != nil {
				td := t.FullTemplate.TraitDefinition.DeepCopy()
				td.Status = v1beta1.TraitDefinitionStatus{}
				appRev.Spec.TraitDefinitions[t.FullTemplate.TraitDefinition.Name] = td.DeepCopy()
			}
		}
	}
	for _, p := range af.ParsedPolicies {
		if p == nil || p.FullTemplate == nil {
			continue
		}
		if p.FullTemplate.PolicyDefinition != nil {
			pd := p.FullTemplate.PolicyDefinition.DeepCopy()
			pd.Status = v1beta1.PolicyDefinitionStatus{}
			appRev.Spec.PolicyDefinitions[p.FullTemplate.PolicyDefinition.Name] = *pd
			// Each pinned revision also goes under its reference, as components do.
			if strings.Contains(p.Reference, "@") {
				appRev.Spec.PolicyDefinitions[p.Reference] = *pd.DeepCopy()
			}
		}
	}
	for name, def := range af.RelatedComponentDefinitions {
		appRev.Spec.ComponentDefinitions[name] = def.DeepCopy()
	}
	for name, def := range af.RelatedTraitDefinitions {
		appRev.Spec.TraitDefinitions[name] = def.DeepCopy()
	}
	for name, def := range af.RelatedWorkflowStepDefinitions {
		appRev.Spec.WorkflowStepDefinitions[name] = def.DeepCopy()
	}
	for name, def := range af.RelatedSourceDefinitions {
		appRev.Spec.SourceDefinitions[name] = def.DeepCopy()
	}
	for name, po := range af.ExternalPolicies {
		appRev.Spec.Policies[name] = *po
	}

	// Add Application-scoped PolicyDefinitions that were resolved and applied
	// These are stored in the ApplicationRevision (like ComponentDefinitions)
	if h.applicationScopedPolicyDefs != nil {
		for name, pd := range h.applicationScopedPolicyDefs {
			pdCopy := pd.DeepCopy()
			pdCopy.Status = v1beta1.PolicyDefinitionStatus{} // Clear status
			appRev.Spec.PolicyDefinitions[name] = *pdCopy
		}
	}

	// Add policy version metadata for observability
	if len(h.policyVersions) > 0 {
		appRev.Spec.PolicyVersions = make(map[string]v1beta1.PolicyVersionMetadata)
		for name, versionInfo := range h.policyVersions {
			appRev.Spec.PolicyVersions[name] = versionInfo
		}
		klog.V(common2.LogDebug).InfoS("Stored PolicyVersions in ApplicationRevision", "count", len(h.policyVersions), "policies", h.policyVersions)
	} else {
		klog.V(common2.LogDebug).InfoS("No PolicyVersions to store in ApplicationRevision", "policyVersionsNil", h.policyVersions == nil, "count", len(h.policyVersions))
	}

	var err error
	if appRev.Spec.ReferredObjects, err = component.ConvertUnstructuredsToReferredObjects(appfile.ReferredObjectsForRevision(h.app, af.ReferredObjects)); err != nil {
		return nil, "", errors.Wrapf(err, "failed to marshal referred object")
	}
	appRev.Spec.Workflow = af.ExternalWorkflow

	appRevisionHash, err := ComputeAppRevisionHash(appRev)
	if err == nil {
		appRevisionHash, err = withDispatchMode(appRevisionHash, dispatchMode(h.app))
	}
	if err != nil {
		klog.ErrorS(err, "Failed to compute hash of appRevision for application", "application", klog.KObj(h.app))
		return appRev, "", errors.Wrapf(err, "failed to compute app revision hash")
	}
	return appRev, appRevisionHash, nil
}

func (h *AppHandler) getLatestAppRevision(ctx context.Context) error {
	if DisableAllApplicationRevision {
		return nil
	}
	if h.app.Status.LatestRevision == nil || len(h.app.Status.LatestRevision.Name) == 0 {
		return nil
	}
	latestRevName := h.app.Status.LatestRevision.Name
	latestAppRev := &v1beta1.ApplicationRevision{}
	if err := h.Get(ctx, client.ObjectKey{Name: latestRevName, Namespace: h.app.Namespace}, latestAppRev); err != nil {
		klog.ErrorS(err, "Failed to get latest app revision", "appRevisionName", latestRevName)
		return errors.Wrapf(err, "fail to get latest app revision %s", latestRevName)
	}
	if err := latestAppRev.Spec.DecodeError(); err != nil {
		return fmt.Errorf("latest app revision %s: %w. The Application is not reconciled until it is dealt with: %s",
			latestRevName, err, resourcetracker.DecodeRemedy(err))
	}
	h.latestAppRev = latestAppRev
	return nil
}

// ComputeAppRevisionHash computes a single hash value for an appRevision object
// Spec of Application/WorkloadDefinitions/ComponentDefinitions/TraitDefinitions/ScopeDefinitions will be taken into compute
func ComputeAppRevisionHash(appRevision *v1beta1.ApplicationRevision) (string, error) {
	// Calculate Hash for New Mode with workflow and policy
	revHash := struct {
		ApplicationSpecHash        string
		WorkloadDefinitionHash     map[string]string
		ComponentDefinitionHash    map[string]string
		TraitDefinitionHash        map[string]string
		ScopeDefinitionHash        map[string]string
		PolicyDefinitionHash       map[string]string
		WorkflowStepDefinitionHash map[string]string
		SourceDefinitionHash       map[string]string
		PolicyHash                 map[string]string
		WorkflowHash               string
		ReferredObjectsHash        string
	}{
		WorkloadDefinitionHash:     make(map[string]string),
		ComponentDefinitionHash:    make(map[string]string),
		TraitDefinitionHash:        make(map[string]string),
		ScopeDefinitionHash:        make(map[string]string),
		PolicyDefinitionHash:       make(map[string]string),
		WorkflowStepDefinitionHash: make(map[string]string),
		SourceDefinitionHash:       make(map[string]string),
		PolicyHash:                 make(map[string]string),
	}
	var err error
	revHash.ApplicationSpecHash, err = utils.ComputeSpecHash(appRevision.Spec.Application.Spec)
	if err != nil {
		return "", err
	}
	for key, wd := range appRevision.Spec.WorkloadDefinitions {
		wdCopy := wd
		hash, err := utils.ComputeSpecHash(&wdCopy.Spec)
		if err != nil {
			return "", err
		}
		revHash.WorkloadDefinitionHash[key] = hash
	}
	for key, cd := range appRevision.Spec.ComponentDefinitions {
		c := cd
		hash, err := utils.ComputeSpecHash(&c.Spec)
		if err != nil {
			return "", err
		}
		revHash.ComponentDefinitionHash[key] = hash
	}
	for key, td := range appRevision.Spec.TraitDefinitions {
		t := td
		hash, err := utils.ComputeSpecHash(&t.Spec)
		if err != nil {
			return "", err
		}
		revHash.TraitDefinitionHash[key] = hash
	}
	for key, pd := range appRevision.Spec.PolicyDefinitions {
		pdCopy := pd
		hash, err := utils.ComputeSpecHash(&pdCopy.Spec)
		if err != nil {
			return "", err
		}
		revHash.PolicyDefinitionHash[key] = hash
	}
	for key, wd := range appRevision.Spec.WorkflowStepDefinitions {
		w := wd
		hash, err := utils.ComputeSpecHash(&w.Spec)
		if err != nil {
			return "", err
		}
		revHash.WorkflowStepDefinitionHash[key] = hash
	}
	for key, sd := range appRevision.Spec.SourceDefinitions {
		s := sd
		hash, err := utils.ComputeSpecHash(&s.Spec)
		if err != nil {
			return "", err
		}
		revHash.SourceDefinitionHash[key] = hash
	}
	for key, po := range appRevision.Spec.Policies {
		hash, err := utils.ComputeSpecHash(po.Properties)
		if err != nil {
			return "", err
		}
		revHash.PolicyHash[key] = hash + po.Type
	}
	if appRevision.Spec.Workflow != nil {
		revHash.WorkflowHash, err = utils.ComputeSpecHash(appRevision.Spec.Workflow.Steps)
		if err != nil {
			return "", err
		}
	}
	revHash.ReferredObjectsHash, err = utils.ComputeSpecHash(appRevision.Spec.ReferredObjects)
	if err != nil {
		return "", err
	}
	return utils.ComputeSpecHash(&revHash)
}

// currentAppRevIsNew check application revision already exist or not
func (h *AppHandler) currentAppRevIsNew(ctx context.Context) (bool, bool, error) {
	// the last revision doesn't exist.
	if h.app.Status.LatestRevision == nil || DisableAllApplicationRevision {
		return true, true, nil
	}

	isLatestRev := deepEqualAppInRevision(h.latestAppRev, h.currentAppRev)
	if util.IsAutoUpdate(h.app.Annotations) {
		isLatestRev = h.app.Status.LatestRevision.RevisionHash == h.currentRevHash && DeepEqualRevision(h.latestAppRev, h.currentAppRev)
	}
	if h.latestAppRev != nil && oam.GetPublishVersion(h.app) != oam.GetPublishVersion(h.latestAppRev) {
		isLatestRev = false
	}
	if h.latestAppRev != nil && dispatchMode(h.app) != dispatchMode(h.latestAppRev) {
		isLatestRev = false
	}
	if h.policyUpdatesAdopted {
		isLatestRev = false
	}

	// diff the latest revision first
	if isLatestRev {
		appSpec := h.currentAppRev.Spec.Application.Spec
		traitDef := h.currentAppRev.Spec.TraitDefinitions
		workflowStepDef := h.currentAppRev.Spec.WorkflowStepDefinitions
		sourceDef := h.currentAppRev.Spec.SourceDefinitions
		h.currentAppRev = h.latestAppRev.DeepCopy()
		h.currentRevHash = h.app.Status.LatestRevision.RevisionHash
		h.currentAppRev.Spec.Application.Spec = appSpec
		h.currentAppRev.Spec.TraitDefinitions = traitDef
		h.currentAppRev.Spec.WorkflowStepDefinitions = workflowStepDef
		h.currentAppRev.Spec.SourceDefinitions = sourceDef
		return false, false, nil
	}

	revs, err := GetAppRevisions(ctx, h.Client, h.app.Name, h.app.Namespace)
	if err != nil {
		klog.ErrorS(err, "Failed to list app revision", "appName", h.app.Name)
		return false, false, errors.Wrap(err, "failed to list app revision")
	}
	h.listedRevisionNames = make([]string, 0, len(revs))
	for _, rev := range revs {
		h.listedRevisionNames = append(h.listedRevisionNames, rev.Name)
	}

	for _, _rev := range revs {
		rev := _rev.DeepCopy()
		hashMatches := rev.GetLabels()[oam.LabelAppRevisionHash] == h.currentRevHash
		deepEqual := DeepEqualRevision(rev, h.currentAppRev)
		publishVersionMatches := oam.GetPublishVersion(rev) == oam.GetPublishVersion(h.app)
		dispatchMatches := dispatchMode(rev) == dispatchMode(h.app)

		if hashMatches && deepEqual && publishVersionMatches && dispatchMatches {
			// we set currentAppRev to existRevision
			h.currentAppRev = rev
			return true, false, nil
		}
	}

	// if reach here, it has different spec
	return true, true, nil
}

// DeepEqualRevision will compare the spec of Application and Definition to see if the Application is the same revision
// Spec of AC and Component will not be compared as they are generated by the application and definitions
// Note the Spec compare can only work when the RawExtension are decoded well in the RawExtension.Object instead of in RawExtension.Raw(bytes)
func DeepEqualRevision(old, new *v1beta1.ApplicationRevision) bool {
	if len(old.Spec.WorkloadDefinitions) != len(new.Spec.WorkloadDefinitions) {
		return false
	}
	oldTraitDefinitions := old.Spec.TraitDefinitions
	newTraitDefinitions := new.Spec.TraitDefinitions
	if len(oldTraitDefinitions) != len(newTraitDefinitions) {
		return false
	}
	oldSourceDefinitions := old.Spec.SourceDefinitions
	newSourceDefinitions := new.Spec.SourceDefinitions
	if len(oldSourceDefinitions) != len(newSourceDefinitions) {
		return false
	}
	if len(old.Spec.ComponentDefinitions) != len(new.Spec.ComponentDefinitions) {
		return false
	}
	for key, wd := range new.Spec.WorkloadDefinitions {
		oldWd, exists := old.Spec.WorkloadDefinitions[key]
		if !exists || !apiequality.Semantic.DeepEqual(oldWd.Spec, wd.Spec) {
			return false
		}
	}
	for key, cd := range new.Spec.ComponentDefinitions {
		oldCd, exists := old.Spec.ComponentDefinitions[key]
		if !exists || !apiequality.Semantic.DeepEqual(oldCd.Spec, cd.Spec) {
			return false
		}
	}
	for key, td := range newTraitDefinitions {
		oldTd, exists := oldTraitDefinitions[key]
		if !exists || !apiequality.Semantic.DeepEqual(oldTd.Spec, td.Spec) {
			return false
		}
	}
	for key, sd := range newSourceDefinitions {
		oldSd, exists := oldSourceDefinitions[key]
		if !exists {
			return false
		}
		if (oldSd == nil) != (sd == nil) {
			return false
		}
		if oldSd != nil && !apiequality.Semantic.DeepEqual(oldSd.Spec, sd.Spec) {
			return false
		}
	}
	return deepEqualAppInRevision(old, new)
}

func deepEqualPolicy(old, new v1alpha1.Policy) bool {
	return old.Type == new.Type && apiequality.Semantic.DeepEqual(old.Properties, new.Properties)
}

func deepEqualWorkflow(old, new wfTypesv1alpha1.Workflow) bool {
	return apiequality.Semantic.DeepEqual(old.Steps, new.Steps)
}

const velaVersionNumberToCompareWorkflow = "v1.5.7"

func deepEqualAppSpec(old, new *v1beta1.Application) bool {
	oldSpec, newSpec := old.Spec.DeepCopy(), new.Spec.DeepCopy()
	// legacy code: KubeVela version before v1.5.7 & v1.6.0-alpha.4 does not
	// record workflow in application spec in application revision. The comparison
	// need to bypass the equality check of workflow to prevent unintended rerun
	curVerNum := k8s.GetAnnotation(old, oam.AnnotationKubeVelaVersion)
	publishVersion := k8s.GetAnnotation(old, oam.AnnotationPublishVersion)
	if publishVersion == "" && curVerNum != "" {
		cmpVer, _ := version.NewVersion(velaVersionNumberToCompareWorkflow)
		if curVer, err := version.NewVersion(curVerNum); err == nil && curVer.LessThan(cmpVer) {
			oldSpec.Workflow = nil
			newSpec.Workflow = nil
		}
	}
	return apiequality.Semantic.DeepEqual(oldSpec, newSpec)
}

func deepEqualAppInRevision(old, new *v1beta1.ApplicationRevision) bool {
	if len(old.Spec.Policies) != len(new.Spec.Policies) {
		return false
	}
	for key, po := range new.Spec.Policies {
		if !deepEqualPolicy(old.Spec.Policies[key], po) {
			return false
		}
	}
	if (old.Spec.Workflow == nil) != (new.Spec.Workflow == nil) {
		return false
	}
	if old.Spec.Workflow != nil && new.Spec.Workflow != nil {
		if !deepEqualWorkflow(*old.Spec.Workflow, *new.Spec.Workflow) {
			return false
		}
	}
	return deepEqualAppSpec(&old.Spec.Application, &new.Spec.Application)
}

// FinalizeAndApplyAppRevision finalise AppRevision object and apply it
func (h *AppHandler) FinalizeAndApplyAppRevision(ctx context.Context) error {
	if DisableAllApplicationRevision {
		return nil
	}

	if ctx, ok := ctx.(monitorContext.Context); ok {
		subCtx := ctx.Fork("apply-app-revision", monitorContext.DurationMetric(func(v float64) {
			metrics.AppReconcileStageDurationHistogram.WithLabelValues("apply-apprev").Observe(v)
		}))
		defer subCtx.Commit("finish apply app revision")
	}
	appRev := h.currentAppRev
	appRev.Namespace = h.app.Namespace
	// A held revision runs while the author's later edits wait, so it keeps the generation it
	// recorded, or none: that is how the policy render tells those edits from what it holds.
	generation, recordGeneration := strconv.FormatInt(h.app.Generation, 10), true
	if h.heldByGlobalPolicy != nil {
		generation, recordGeneration = h.heldByGlobalPolicy.GetAnnotations()[oam.AnnotationAppGeneration]
	}
	appRev.SetGroupVersionKind(v1beta1.ApplicationRevisionGroupVersionKind)
	// pass application's annotations & labels to app revision
	appRev.SetAnnotations(h.app.GetAnnotations())
	delete(appRev.Annotations, oam.AnnotationLastAppliedConfiguration)
	appRev.SetLabels(h.app.GetLabels())
	util.AddLabels(appRev, map[string]string{
		oam.LabelAppName:         h.app.GetName(),
		oam.LabelAppRevisionHash: h.currentRevHash,
	})
	if recordGeneration {
		util.AddAnnotations(appRev, map[string]string{oam.AnnotationAppGeneration: generation})
	}
	// ApplicationRevision must use Application as ctrl-owner
	appRev.SetOwnerReferences([]metav1.OwnerReference{{
		APIVersion: v1beta1.SchemeGroupVersion.String(),
		Kind:       v1beta1.ApplicationKind,
		Name:       h.app.Name,
		UID:        h.app.UID,
		Controller: ptr.To(true),
	}})
	sharding.PropagateScheduledShardIDLabel(h.app, appRev)

	gotAppRev := &v1beta1.ApplicationRevision{}
	if err := h.Get(ctx, client.ObjectKey{Name: appRev.Name, Namespace: appRev.Namespace}, gotAppRev); err != nil {
		if apierrors.IsNotFound(err) {
			return h.Create(ctx, appRev)
		}
		return err
	}
	if apiequality.Semantic.DeepEqual(gotAppRev.Spec, appRev.Spec) &&
		apiequality.Semantic.DeepEqual(gotAppRev.GetLabels(), appRev.GetLabels()) &&
		apiequality.Semantic.DeepEqual(gotAppRev.GetAnnotations(), appRev.GetAnnotations()) {
		return nil
	}
	appRev.ResourceVersion = gotAppRev.ResourceVersion

	// Set compression types (if enabled)
	if utilfeature.DefaultMutableFeatureGate.Enabled(features.GzipApplicationRevision) {
		appRev.Spec.Compression.SetType(compression.Gzip)
	}
	if utilfeature.DefaultMutableFeatureGate.Enabled(features.ZstdApplicationRevision) {
		appRev.Spec.Compression.SetType(compression.Zstd)
	}

	return h.Update(ctx, appRev)
}

// UpdateAppLatestRevisionStatus only call to update app's latest revision status after applying manifests successfully
// otherwise it will override previous revision which is used during applying to do GC jobs
func (h *AppHandler) UpdateAppLatestRevisionStatus(ctx context.Context, patchStatus statusPatcher) error {
	if DisableAllApplicationRevision {
		return nil
	}
	if !h.isNewRevision {
		// skip update if app revision is not changed
		return nil
	}

	if ctx, ok := ctx.(monitorContext.Context); ok {
		subCtx := ctx.Fork("update-apprev-status", monitorContext.DurationMetric(func(v float64) {
			metrics.AppReconcileStageDurationHistogram.WithLabelValues("update-apprev-status").Observe(v)
		}))
		defer subCtx.Commit("application revision status updated")
	}
	revName := h.currentAppRev.Name
	revNum, _ := util.ExtractRevisionNum(revName, "-")
	h.app.Status.LatestRevision = &common.Revision{
		Name:         h.currentAppRev.Name,
		Revision:     int64(revNum),
		RevisionHash: h.currentRevHash,
	}

	// Save the spec before patchStatus - the merge patch operation refreshes the entire app from API server
	// This would lose any in-memory policy modifications to app.Spec
	savedSpec := h.app.Spec.DeepCopy()

	if err := patchStatus(ctx, h.app, common.ApplicationRendering); err != nil {
		klog.InfoS("Failed to update the latest appConfig revision to status", "application", klog.KObj(h.app),
			"latest revision", revName, "err", err)
		return err
	}

	// Restore the spec after patchStatus to preserve policy modifications
	h.app.Spec = *savedSpec

	klog.V(common2.LogDebug).InfoS("Successfully update application latest revision status", "application", klog.KObj(h.app),
		"latest revision", revName)

	return nil
}

// KeepRevisionTracker moves the current revision's ResourceTracker to the app's generation
// when the spec changed and was put back before a reconcile. Without a publishVersion the
// current tracker is the one recorded at the app's generation. The revision did not change,
// so the workflow does not run again and nothing records the resources at the new generation:
// the revision's tracker would read as outdated, and GC would delete everything it records.
// vela workflow rollback moves a tracker to the app's generation the same way.
func (h *AppHandler) KeepRevisionTracker(ctx context.Context) error {
	if DisableAllApplicationRevision || h.heldByGlobalPolicy != nil || h.currentAppRev == nil ||
		oam.GetPublishVersion(h.app) != "" || len(h.resourceKeeper.GetAppliedResources()) > 0 {
		return nil
	}
	_, current, history, _, err := appkeeper.ListApplicationResourceTrackers(ctx, h.Client, h.app)
	if err != nil || current != nil || len(history) == 0 {
		return err
	}
	// Only the newest tracker, and only when it is this revision's: an older one, or one
	// a publishVersion named, belongs to a revision the app has moved on from.
	newest := history[len(history)-1]
	if newest.GetDeletionTimestamp() != nil || oam.GetPublishVersion(newest) != "" ||
		newest.GetLabels()[oam.LabelAppRevision] != h.currentAppRev.Name ||
		newest.Spec.ApplicationGeneration > h.app.Generation {
		return nil
	}
	patch := client.MergeFrom(newest.DeepCopy())
	newest.Spec.ApplicationGeneration = h.app.Generation
	if err := h.Client.Patch(ctx, newest, patch); err != nil {
		return errors.Wrapf(err, "failed to move resource tracker %s to generation %d", newest.Name, h.app.Generation)
	}
	// The keeper's list can come from a cache that has not seen the patch yet.
	keeper, err := appkeeper.NewWithCurrent(ctx, h.Client, h.app, newest)
	if err != nil {
		return errors.Wrapf(err, "failed to create resourceKeeper")
	}
	h.resourceKeeper = keeper
	klog.InfoS("Moved the revision's resource tracker to the application's generation", "application", klog.KObj(h.app),
		"resourcetracker", newest.Name, "revision", h.currentAppRev.Name, "generation", h.app.Generation)
	return nil
}

// UpdateApplicationRevisionStatus update application revision status
func (h *AppHandler) UpdateApplicationRevisionStatus(ctx context.Context, appRev *v1beta1.ApplicationRevision, wfStatus *common.WorkflowStatus) {
	if appRev == nil || DisableAllApplicationRevision {
		return
	}
	appRev.Status.Succeeded = wfStatus.Phase == workflowv1alpha1.WorkflowStateSucceeded
	appRev.Status.Workflow = wfStatus

	// Versioned the context backend values.
	if data, ok := h.ownWorkflowContext(ctx, wfStatus.ContextBackend); ok {
		appRev.Status.WorkflowContext = withoutPinnedSources(data)
	}

	if err := h.Client.Status().Update(ctx, appRev); err != nil {
		if logCtx, ok := ctx.(monitorContext.Context); ok {
			logCtx.Error(err, "[UpdateApplicationRevisionStatus] failed to update application revision status", "ApplicationRevision", appRev.Name)
		} else {
			klog.Error(err, "[UpdateApplicationRevisionStatus] failed to update application revision status", "ApplicationRevision", appRev.Name)
		}
	}
}

// FlagWorkflowContextReference is --legacy-workflow-context-reference: whether a revision may
// copy a workflow context ConfigMap that is not the Application's own.
const FlagWorkflowContextReference = "workflow-context-reference"

// LegacyWorkflowContextReference is --legacy-workflow-context-reference.
var LegacyWorkflowContextReference = legacy.Off

// ownWorkflowContext returns the data of the workflow context ConfigMap that ref names, but
// only if it is the one the workflow engine created for the Application being reconciled. The
// reference comes from the Application's status, which its users can write and admission does
// not check, and the read runs as the controller. So the namespace is always the Application's,
// the name must be the engine's context name for this Application (workflow-<app>-context, or
// that name with the engine's five-character suffix), and the ConfigMap must be controlled by
// this Application's UID. Anything else is ignored, unless --legacy-workflow-context-reference
// allows reading the reference as written, in the namespace it names.
func (h *AppHandler) ownWorkflowContext(ctx context.Context, ref *corev1.ObjectReference) (map[string]string, bool) {
	if ref == nil || h.app == nil {
		return nil, false
	}
	if ref.Namespace != "" && ref.Namespace != h.app.Namespace && LegacyWorkflowContextReference.Allows() {
		return h.referencedWorkflowContext(ctx, ref, "is not in the Application's namespace")
	}
	want := fmt.Sprintf("workflow-%s-context", h.app.Name)
	if suffix, found := strings.CutPrefix(ref.Name, want); !found || (suffix != "" && (len(suffix) != 6 || suffix[0] != '-')) {
		return h.referencedWorkflowContext(ctx, ref, "is not named for the Application")
	}
	var cm corev1.ConfigMap
	if err := h.Client.Get(ctx, ktypes.NamespacedName{Namespace: h.app.Namespace, Name: ref.Name}, &cm); err != nil {
		klog.Error(err, "[UpdateApplicationRevisionStatus] failed to load the context values", "application", klog.KObj(h.app))
		return nil, false
	}
	if !metav1.IsControlledBy(&cm, h.app) {
		return h.referencedWorkflowContext(ctx, ref, "is not controlled by the Application")
	}
	return cm.Data, true
}

// referencedWorkflowContext reads the ConfigMap ref names, as written, when
// --legacy-workflow-context-reference allows it.
func (h *AppHandler) referencedWorkflowContext(ctx context.Context, ref *corev1.ObjectReference, reason string) (map[string]string, bool) {
	namespace := ref.Namespace
	if namespace == "" {
		namespace = h.app.Namespace
	}
	detail := fmt.Sprintf("workflow context ConfigMap %s/%s copied into the revision %s", namespace, ref.Name, reason)
	if err := LegacyWorkflowContextReference.Check(ctx, nil, nil, FlagWorkflowContextReference, detail); err != nil {
		klog.InfoS("Ignored a workflow context reference that is not this Application's", "application", klog.KObj(h.app), "configmap", ref.Name, "reason", err.Error())
		return nil, false
	}
	var cm corev1.ConfigMap
	if err := h.Client.Get(ctx, ktypes.NamespacedName{Namespace: namespace, Name: ref.Name}, &cm); err != nil {
		klog.Error(err, "[UpdateApplicationRevisionStatus] failed to load the context values", "application", klog.KObj(h.app))
		return nil, false
	}
	return cm.Data, true
}

// GetAppRevisions get application revisions by label
func GetAppRevisions(ctx context.Context, cli client.Client, appName string, appNs string) ([]v1beta1.ApplicationRevision, error) {
	appRevisionList := new(v1beta1.ApplicationRevisionList)
	var err error
	if cache.OptimizeListOp {
		err = cli.List(ctx, appRevisionList, client.MatchingFields{cache.AppIndex: appNs + "/" + appName})
	} else {
		err = cli.List(ctx, appRevisionList, client.InNamespace(appNs), client.MatchingLabels{oam.LabelAppName: appName})
	}
	if err != nil {
		return nil, err
	}
	return appRevisionList.Items, nil
}

// GetSortedAppRevisions get application revisions by revision number
func GetSortedAppRevisions(ctx context.Context, cli client.Client, appName string, appNs string) ([]v1beta1.ApplicationRevision, error) {
	revs, err := GetAppRevisions(ctx, cli, appName, appNs)
	if err != nil {
		return nil, err
	}
	sort.Slice(revs, func(i, j int) bool {
		ir, _ := util.ExtractRevisionNum(revs[i].Name, "-")
		ij, _ := util.ExtractRevisionNum(revs[j].Name, "-")
		return ir < ij
	})
	return revs, nil
}

// withoutPinnedSources is a workflow context without the sources its run pinned, which hold
// for that run only and may hold values read from Secrets.
func withoutPinnedSources(data map[string]string) map[string]string {
	if _, ok := data[sources.PinnedSourcesKey]; !ok {
		return data
	}
	out := make(map[string]string, len(data))
	for k, v := range data {
		if k != sources.PinnedSourcesKey {
			out[k] = v
		}
	}
	return out
}

// dispatchMode is how an Application's components reach their clusters, as its
// app.oam.dev/dispatch annotation says; empty for in-process. A change of mode is a new
// revision, so the workflow runs again and each mode's records sit in their own tracker.
func dispatchMode(obj metav1.Object) string {
	return obj.GetAnnotations()[oam.AnnotationDispatch]
}

// withDispatchMode folds a dispatch mode into a revision hash. An in-process Application's
// hash is left as it is.
func withDispatchMode(hash, mode string) (string, error) {
	if mode == "" {
		return hash, nil
	}
	return utils.ComputeSpecHash(struct{ Hash, Dispatch string }{hash, mode})
}
