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
	"encoding/json"
	"errors"
	"strings"

	"cuelang.org/go/cue"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	wfTypesv1alpha1 "github.com/kubevela/pkg/apis/oam/v1alpha1"
	"github.com/kubevela/workflow/pkg/cue/model"
	"github.com/kubevela/workflow/pkg/cue/model/sets"
	"github.com/kubevela/workflow/pkg/cue/process"
	wfTypes "github.com/kubevela/workflow/pkg/types"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1alpha1"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/appfile"
	"github.com/oam-dev/kubevela/pkg/auth"
	"github.com/oam-dev/kubevela/pkg/cue/definition"
	"github.com/oam-dev/kubevela/pkg/cue/definition/health"
	velaprocess "github.com/oam-dev/kubevela/pkg/cue/process"
	"github.com/oam-dev/kubevela/pkg/multicluster"
	"github.com/oam-dev/kubevela/pkg/oam"
	oamprovidertypes "github.com/oam-dev/kubevela/pkg/workflow/providers/types"
	wfsteps "github.com/oam-dev/kubevela/pkg/workflow/step"
)

// checkAppliedComponentHealth is checkComponentHealth for a component whose
// workflow has finished: it takes the names of the component's objects from what
// the resource tracker records as applied, where that accounts for all of them,
// instead of rendering the component to learn them. The objects are still read
// live, and the health and status templates evaluated, on every call. Any other
// component is rendered.
func (h *AppHandler) checkAppliedComponentHealth(appParser *appfile.Parser, af *appfile.Appfile) oamprovidertypes.ComponentHealthCheck {
	rendered := h.checkComponentHealth(appParser, af)
	return func(baseCtx context.Context, comp common.ApplicationComponent, patcher *cue.Value, clusterName string, overrideNamespace string) (bool, *common.ApplicationComponentStatus, *unstructured.Unstructured, []*unstructured.Unstructured, error) {
		ctx := multicluster.ContextWithClusterName(baseCtx, clusterName)
		wl, ok := h.appliedComponent(ctx, appParser, af, comp, patcher, clusterName, overrideNamespace)
		if !ok {
			return rendered(baseCtx, comp, patcher, clusterName, overrideNamespace)
		}
		status, output, outputs, isHealth, err := h.collectHealthStatus(wl.Ctx.GetCtx(), wl, overrideNamespace, false)
		if err != nil {
			return false, nil, nil, nil, err
		}
		return isHealth, status, output, outputs, nil
	}
}

// appliedComponent is comp parsed, with references to its applied objects in its
// context where a render would leave the objects themselves. ok is false when
// comp has to be rendered: the render reports something the Application's status
// shows, or the resource tracker does not account for every object.
func (h *AppHandler) appliedComponent(ctx context.Context, appParser *appfile.Parser, af *appfile.Appfile, comp common.ApplicationComponent, patcher *cue.Value, cluster, namespace string) (wl *appfile.Component, ok bool) {
	if patcher != nil || namespace == "" || len(af.Sources) > 0 {
		return nil, false
	}
	if reads := h.componentReads(); reads.enabled {
		if found, err := reads.readsOf(comp); err != nil || len(found) > 0 {
			return nil, false
		}
	}
	wl, err := appParser.ParseComponentFromRevisionAndClient(ctx, comp, h.currentAppRev)
	if err != nil || wl.CapabilityCategory == types.TerraformCategory {
		return nil, false
	}
	if healthReadsParameters(wl) && appliedWithOtherParameters(comp, af) {
		return nil, false
	}
	allTraits := wl.Traits
	wl.Traits = h.renderedTraits(comp, wl.Traits, af)
	checkSkipApplyWorkload(wl)

	workload, outputs, ok := h.appliedObjects(wl, allTraits, cluster, namespace)
	if !ok {
		return nil, false
	}
	ctxData := appfile.GenerateContextDataFromAppFile(af, comp.Name)
	ctxData.Namespace = namespace
	ctxData.Cluster = normaliseCluster(cluster)
	wl.Ctx = appfile.NewBasicContext(ctxData, wl.Params)
	wl.Ctx.SetCtx(auth.ContextWithUserInfo(ctx, h.app))
	if workload != nil {
		if err := wl.Ctx.SetBase(workload); err != nil {
			return nil, false
		}
	}
	if err := wl.Ctx.AppendAuxiliaries(outputs...); err != nil {
		return nil, false
	}
	return wl, true
}

// appliedObjects is references to the workload and outputs the resource tracker
// records for wl at one placement. ok is false unless the current revision
// applied every one of them there, each under a name of its own.
func (h *AppHandler) appliedObjects(wl *appfile.Component, allTraits []*appfile.Trait, cluster, namespace string) (workload model.Instance, outputs []process.Auxiliary, ok bool) {
	known := map[string]bool{definition.AuxiliaryWorkload: true}
	for _, tr := range allTraits {
		if tr.FullTemplate.TraitDefinition.Spec.ControlPlaneOnly {
			return nil, nil, false
		}
		known[tr.GetTypeLabel()] = true
	}
	type outputKey struct{ traitType, name string }
	seen := map[outputKey]bool{}
	recorded := map[string]bool{}
	for _, r := range h.resourceKeeper.ComponentManifestLabels(wl.Name) {
		if normaliseCluster(r.Cluster) != normaliseCluster(cluster) {
			if !h.placedOn(wl.Name, r.Cluster) {
				return nil, nil, false
			}
			continue
		}
		if (r.Namespace != "" && r.Namespace != namespace) ||
			r.Labels[oam.LabelAppRevision] != h.currentAppRev.Name || r.Labels[oam.LabelReplicaKey] != "" {
			return nil, nil, false
		}
		ref := appliedReference{r.ManagedResource}
		if r.Trait == "" {
			if workload != nil {
				return nil, nil, false
			}
			workload = ref
			continue
		}
		key := outputKey{r.Trait, r.Labels[oam.TraitResource]}
		if !known[r.Trait] || seen[key] {
			return nil, nil, false
		}
		seen[key], recorded[r.Trait] = true, true
		outputs = append(outputs, process.Auxiliary{Ins: ref, Type: r.Trait, Name: key.name})
	}
	if workload == nil && !wl.SkipApplyWorkload {
		return nil, nil, false
	}
	for _, tr := range wl.Traits {
		// A post-dispatch trait is applied after its component is healthy, so
		// nothing recorded for it can mean it is still to be applied.
		if tr.FullTemplate.TraitDefinition.Spec.Stage == v1beta1.PostDispatch && !recorded[tr.GetTypeLabel()] {
			return nil, nil, false
		}
	}
	return workload, outputs, true
}

// appliedWithOtherParameters is whether comp may have been applied with
// parameters its spec does not hold: a workflow input, a step run per item or a
// custom step fills them in, or an override policy patches them.
func appliedWithOtherParameters(comp common.ApplicationComponent, af *appfile.Appfile) bool {
	if len(comp.Inputs) > 0 {
		return true
	}
	for _, step := range af.WorkflowSteps {
		if step.ForEach != nil || mayChangeParameters(comp.Name, step.WorkflowStepBase) {
			return true
		}
		for _, sub := range step.SubSteps {
			if mayChangeParameters(comp.Name, sub) {
				return true
			}
		}
	}
	for _, policy := range af.Policies {
		if policy.Type != v1alpha1.OverridePolicyType || policy.Properties == nil {
			continue
		}
		override := v1alpha1.OverridePolicySpec{}
		if err := json.Unmarshal(policy.Properties.Raw, &override); err != nil || len(override.Components) > 0 {
			return true
		}
	}
	return false
}

// mayChangeParameters is whether step may apply the named component with
// parameters its spec does not hold: through the step's inputs, or in the
// template of a step of any type but those that apply a component as written.
func mayChangeParameters(component string, step wfTypesv1alpha1.WorkflowStepBase) bool {
	switch step.Type {
	case wfTypes.WorkflowStepTypeSuspend, wfTypes.WorkflowStepTypeStepGroup, wfsteps.DeployWorkflowStep:
		return len(step.Inputs) > 0
	case wfTypes.WorkflowStepTypeApplyComponent, wfTypes.WorkflowStepTypeBuiltinApplyComponent:
	default:
		return true
	}
	if len(step.Inputs) == 0 {
		return false
	}
	if step.Properties == nil {
		return true
	}
	applies := struct {
		Component string `json:"component"`
	}{}
	err := json.Unmarshal(step.Properties.Raw, &applies)
	return err != nil || applies.Component == "" || applies.Component == component
}

// healthReadsParameters is whether any health or status template of wl and its
// traits names the parameters.
func healthReadsParameters(wl *appfile.Component) bool {
	reads := func(t *appfile.Template) bool {
		if t == nil {
			return false
		}
		for _, s := range append([]health.Snippets{{Health: t.Health, Custom: t.CustomStatus, Details: t.Details}}, t.AncestorStatus...) {
			if strings.Contains(s.Health+s.Custom+s.Details, velaprocess.ParameterFieldName) {
				return true
			}
		}
		return false
	}
	if reads(wl.FullTemplate) {
		return true
	}
	for _, tr := range wl.Traits {
		if reads(tr.FullTemplate) {
			return true
		}
	}
	return false
}

// placedOn is whether the Application's status has component on cluster.
func (h *AppHandler) placedOn(component, cluster string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, svc := range h.services {
		if svc.Name == component && normaliseCluster(svc.Cluster) == normaliseCluster(cluster) {
			return true
		}
	}
	return false
}

// appliedReference stands in a component's context for an object it has applied.
// It holds what finding the object takes, its kind, name and namespace, and no
// content for a template to read.
type appliedReference struct {
	resource v1beta1.ManagedResource
}

var _ model.Instance = appliedReference{}

var errReferenceOnly = errors.New("a reference to an applied object has no rendered content")

func (r appliedReference) Unstructured() (*unstructured.Unstructured, error) {
	return r.resource.ToUnstructured(), nil
}

func (r appliedReference) IsBase() bool { return r.resource.Trait == "" }

func (r appliedReference) Value() cue.Value { return cue.Value{} }

func (r appliedReference) String() (string, error) { return "", errReferenceOnly }

func (r appliedReference) Compile() ([]byte, error) { return nil, errReferenceOnly }

func (r appliedReference) Unify(cue.Value, ...sets.UnifyOption) error { return errReferenceOnly }
