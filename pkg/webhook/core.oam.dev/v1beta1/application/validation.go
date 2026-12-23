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
	stderrors "errors"
	"fmt"
	"reflect"
	"strings"
	"time"

	"github.com/kubevela/pkg/controller/sharding"
	"github.com/kubevela/pkg/util/singleton"
	authv1 "k8s.io/api/authorization/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/util/validation/field"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1alpha1"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/appfile"
	"github.com/oam-dev/kubevela/pkg/auth"
	commonconfig "github.com/oam-dev/kubevela/pkg/controller/common"
	"github.com/oam-dev/kubevela/pkg/features"
	"github.com/oam-dev/kubevela/pkg/legacy"
	"github.com/oam-dev/kubevela/pkg/oam"
	oamutil "github.com/oam-dev/kubevela/pkg/oam/util"
	"github.com/oam-dev/kubevela/pkg/policy/envbinding"
	webhookutils "github.com/oam-dev/kubevela/pkg/webhook/utils"
)

// ValidateWorkflow validates the Application workflow
func (h *ValidatingHandler) ValidateWorkflow(_ context.Context, app *v1beta1.Application) field.ErrorList {
	var errs field.ErrorList
	if app.Spec.Workflow != nil {
		stepName := make(map[string]interface{})
		for _, step := range app.Spec.Workflow.Steps {
			if _, ok := stepName[step.Name]; ok {
				errs = append(errs, field.Invalid(field.NewPath("spec", "workflow", "steps"), step.Name, "duplicated step name"))
			}
			stepName[step.Name] = nil
			if step.Timeout != "" {
				errs = append(errs, h.ValidateTimeout(field.NewPath("spec", "workflow", "steps").Child("timeout"), step.Name, step.Timeout)...)
			}
			for _, sub := range step.SubSteps {
				if _, ok := stepName[sub.Name]; ok {
					errs = append(errs, field.Invalid(field.NewPath("spec", "workflow", "steps", "subSteps"), sub.Name, "duplicated step name"))
				}
				stepName[sub.Name] = nil
				if sub.Timeout != "" {
					errs = append(errs, h.ValidateTimeout(field.NewPath("spec", "workflow", "steps").Child("subSteps", "timeout"), sub.Name, sub.Timeout)...)
				}
			}
		}
	}
	return errs
}

// ValidateTimeout validates the timeout of the step or sub-step called name, whose field is at path
func (h *ValidatingHandler) ValidateTimeout(path *field.Path, name, timeout string) field.ErrorList {
	var errs field.ErrorList
	_, err := time.ParseDuration(timeout)
	if err != nil {
		errs = append(errs, field.Invalid(path, name, "invalid timeout, please use the format of timeout like 1s, 1m or 1h"))
	}
	return errs
}

// appRevBypassCacheClient
type appRevBypassCacheClient struct {
	client.Client
}

// Get retrieve appRev directly from request if sharding enabled
func (in *appRevBypassCacheClient) Get(ctx context.Context, key client.ObjectKey, obj client.Object, _ ...client.GetOption) error {
	if _, ok := obj.(*v1beta1.ApplicationRevision); ok && sharding.EnableSharding {
		return singleton.KubeClient.Get().Get(ctx, key, obj)
	}
	return in.Client.Get(ctx, key, obj)
}

// ValidateComponents validates the Application components
func (h *ValidatingHandler) ValidateComponents(ctx context.Context, app *v1beta1.Application) field.ErrorList {
	if sharding.EnableSharding && !utilfeature.DefaultMutableFeatureGate.Enabled(features.ValidateComponentWhenSharding) {
		return nil
	}
	var componentErrs field.ErrorList
	// The Application the render is for, which a template may not substitute (vela/helm).
	ctx = auth.WithApplicationIdentity(ctx, app)
	// A use the render makes of an old behaviour a --legacy-* flag at audit keeps is logged
	// with this Application's name. No Event: the object may not exist yet, and the
	// controller reports the same use on it when it renders.
	ctx = legacy.WithSubject(ctx, nil, app)
	// try to generate an app file
	cli := &appRevBypassCacheClient{Client: h.Client}
	appParser := appfile.NewApplicationParser(cli)

	af, err := appParser.GenerateAppFile(ctx, app)
	if err != nil {
		componentErrs = append(componentErrs, field.Invalid(field.NewPath("spec"), app, err.Error()))
		// cannot generate appfile, no need to validate further
		return componentErrs
	}
	if i, err := appParser.ValidateComponentNames(app); err != nil {
		componentErrs = append(componentErrs, field.Invalid(field.NewPath(fmt.Sprintf("components[%d].name", i)), app, err.Error()))
	}
	// An Application with large parameters is rendered first in the bounded
	// evaluator; the render below then runs as before.
	if err := webhookutils.GuardApplication(ctx, app, af); err != nil {
		msg := "rendering the components with their properties: " + err.Error()
		// A budget refusal says what was rendered itself.
		var budget *webhookutils.ApplicationBudgetError
		if stderrors.As(err, &budget) {
			msg = err.Error()
		}
		return append(componentErrs, field.Invalid(field.NewPath("spec"), app.Name, msg))
	}
	// The render takes memory in proportion to the parameters, so how many run
	// at once is bounded too. Only the components it renders count.
	release, err := webhookutils.AcquireApplicationRender(ctx, app, af)
	if err != nil {
		return append(componentErrs, field.Invalid(field.NewPath("spec"), app.Name,
			"rendering the components with their properties: "+err.Error()))
	}
	defer release()
	if err := appParser.ValidateCUESchematicAppfile(ctx, af); err != nil {
		componentErrs = append(componentErrs, field.Invalid(field.NewPath("schematic"), app, err.Error()))
	}
	return componentErrs
}

// checkDefinitionPermission checks if user has permission to access a definition in either system namespace or app namespace
func (h *ValidatingHandler) checkDefinitionPermission(ctx context.Context, req admission.Request, resource, definitionType, appNamespace string) (bool, error) {
	// Check permission in vela-system namespace first since most definitions are there
	// This optimizes for the common case and reduces API calls
	systemNsSar := requesterReview(req, authv1.ResourceAttributes{
		Verb:      "get",
		Group:     "core.oam.dev",
		Version:   "v1beta1",
		Resource:  resource,
		Namespace: oam.SystemDefinitionNamespace,
		Name:      definitionType,
	})

	if err := h.Client.Create(ctx, systemNsSar); err != nil {
		return false, fmt.Errorf("failed to check %s permission in system namespace: %w", resource, err)
	}

	if systemNsSar.Status.Allowed {
		// User has permission in system namespace
		// Verify the definition actually exists in vela-system
		if exists, err := h.definitionExistsInNamespace(ctx, resource, definitionType, oam.SystemDefinitionNamespace); err != nil {
			klog.Errorf("Failed to check if %s %q exists in vela-system: %v", resource, definitionType, err)
			// On error checking existence, propagate the error so caller can distinguish system failures from permission denials
			return false, err
		} else if !exists {
			klog.V(4).Infof("%s %q does not exist in vela-system, checking app namespace", resource, definitionType)
			// Definition doesn't exist in vela-system, fall through to check app namespace
		} else {
			// Definition exists in vela-system and user has permission
			return true, nil
		}
	}

	// If not in system namespace and app namespace is different, check app namespace
	if appNamespace != oam.SystemDefinitionNamespace {
		appNsSar := requesterReview(req, authv1.ResourceAttributes{
			Verb:      "get",
			Group:     "core.oam.dev",
			Version:   "v1beta1",
			Resource:  resource,
			Namespace: appNamespace,
			Name:      definitionType,
		})

		if err := h.Client.Create(ctx, appNsSar); err != nil {
			return false, fmt.Errorf("failed to check %s permission in namespace %s: %w", resource, appNamespace, err)
		}

		if appNsSar.Status.Allowed {
			// User has permission in app namespace
			// But we need to verify the definition actually exists in the app namespace
			// to prevent users with wildcard permissions from using definitions that only exist in vela-system
			if exists, err := h.definitionExistsInNamespace(ctx, resource, definitionType, appNamespace); err != nil {
				klog.V(4).Infof("Failed to check if %s %q exists in namespace %q: %v", resource, definitionType, appNamespace, err)
				// On error checking existence, propagate the error
				return false, err
			} else if !exists {
				klog.V(4).Infof("%s %q does not exist in namespace %q, denying access", resource, definitionType, appNamespace)
				return false, nil
			}
			// Definition exists and user has permission
			return true, nil
		}
	}

	// User doesn't have permission in either namespace
	return false, nil
}

// definitionExistsInNamespace checks if a definition actually exists in the specified namespace
func (h *ValidatingHandler) definitionExistsInNamespace(ctx context.Context, resource, name, namespace string) (bool, error) {
	// Determine the object type based on the resource
	var obj client.Object
	switch resource {
	case "componentdefinitions":
		obj = &v1beta1.ComponentDefinition{}
	case "traitdefinitions":
		obj = &v1beta1.TraitDefinition{}
	case "policydefinitions":
		obj = &v1beta1.PolicyDefinition{}
	case "workflowstepdefinitions":
		obj = &v1beta1.WorkflowStepDefinition{}
	default:
		return false, fmt.Errorf("unknown resource type: %s", resource)
	}

	// Try to get the definition from the namespace
	key := client.ObjectKey{Name: name, Namespace: namespace}
	if err := h.Client.Get(ctx, key, obj); err != nil {
		if !errors.IsNotFound(err) {
			// Handle other errors than not found
			return false, err
		}
		// Definition not found
		return false, nil
	}

	// Definition exists
	return true, nil
}

// workflowStepLocation represents the location of a workflow step
type workflowStepLocation struct {
	StepIndex    int
	SubStepIndex int // -1 if not a sub-step
	IsSubStep    bool
}

// definitionUsage tracks where each definition type is used in the application
type definitionUsage struct {
	componentTypes    map[string][]int
	traitTypes        map[string][][2]int
	policyTypes       map[string][]int
	workflowStepTypes map[string][]workflowStepLocation
}

// collectDefinitionUsage collects all unique definition types and their locations in the application
func collectDefinitionUsage(app *v1beta1.Application) *definitionUsage {
	usage := &definitionUsage{
		componentTypes:    make(map[string][]int),
		traitTypes:        make(map[string][][2]int),
		policyTypes:       make(map[string][]int),
		workflowStepTypes: make(map[string][]workflowStepLocation),
	}

	// Collect component and trait types
	for i, comp := range app.Spec.Components {
		usage.componentTypes[comp.Type] = append(usage.componentTypes[comp.Type], i)

		for j, trait := range comp.Traits {
			usage.traitTypes[trait.Type] = append(usage.traitTypes[trait.Type], [2]int{i, j})
		}
	}

	// Collect policy types
	for i, policy := range app.Spec.Policies {
		usage.policyTypes[policy.Type] = append(usage.policyTypes[policy.Type], i)
	}

	// Collect workflow step types (including sub-steps)
	if app.Spec.Workflow != nil {
		for i, step := range app.Spec.Workflow.Steps {
			location := workflowStepLocation{
				StepIndex:    i,
				SubStepIndex: -1,
				IsSubStep:    false,
			}
			usage.workflowStepTypes[step.Type] = append(usage.workflowStepTypes[step.Type], location)

			// Also check sub-steps
			for j, subStep := range step.SubSteps {
				subLocation := workflowStepLocation{
					StepIndex:    i,
					SubStepIndex: j,
					IsSubStep:    true,
				}
				usage.workflowStepTypes[subStep.Type] = append(usage.workflowStepTypes[subStep.Type], subLocation)
			}
		}
	}

	return usage
}

// processDefinitionPermissionCheck handles the common logic for processing permission check results
func (h *ValidatingHandler) processDefinitionPermissionCheck(
	allowed bool,
	err error,
	req admission.Request,
	definitionKind string,
	definitionType string,
	appNamespace string,
	fieldPaths []*field.Path,
) field.ErrorList {
	var errs field.ErrorList

	if err != nil {
		klog.Errorf("Failed to check %s permission for user %s: %v", definitionKind, req.UserInfo.Username, err)
		for _, fieldPath := range fieldPaths {
			errs = append(errs, field.Forbidden(fieldPath,
				fmt.Sprintf("unable to verify permissions for %s %q: %v", definitionKind, definitionType, err)))
		}
		return errs
	}

	if !allowed {
		klog.Infof("User %q does not have permission to access %s %q in namespace %q or %q",
			req.UserInfo.Username, definitionKind, definitionType, appNamespace, oam.SystemDefinitionNamespace)
		for _, fieldPath := range fieldPaths {
			errs = append(errs, field.Forbidden(fieldPath,
				fmt.Sprintf("user %q cannot get %s %q in namespace %q or %q",
					req.UserInfo.Username, definitionKind, definitionType, appNamespace, oam.SystemDefinitionNamespace)))
		}
	}

	return errs
}

// fieldPathBuilder is a function that builds field paths for a given definition usage
type fieldPathBuilder func(interface{}) []*field.Path

// validateDefinitions is a generic function to validate any definition type
func (h *ValidatingHandler) validateDefinitions(
	ctx context.Context,
	req admission.Request,
	appNamespace string,
	definitionType reflect.Type,
	usageMap interface{},
	buildFieldPaths fieldPathBuilder,
) field.ErrorList {
	var errs field.ErrorList

	// Get the definition info for the given type
	defInfo, ok := v1beta1.DefinitionTypeMap[definitionType]
	if !ok {
		klog.Errorf("Unknown definition type: %v", definitionType)
		return errs
	}

	switch typedMap := usageMap.(type) {
	case map[string][]int:
		for defType, indices := range typedMap {
			allowed, err := h.checkDefinitionPermission(ctx, req, defInfo.GVR.Resource, defType, appNamespace)
			fieldPaths := buildFieldPaths(indices)
			errs = append(errs, h.processDefinitionPermissionCheck(
				allowed, err, req, defInfo.Kind, defType, appNamespace, fieldPaths)...)
		}
	case map[string][][2]int:
		for defType, locations := range typedMap {
			allowed, err := h.checkDefinitionPermission(ctx, req, defInfo.GVR.Resource, defType, appNamespace)
			fieldPaths := buildFieldPaths(locations)
			errs = append(errs, h.processDefinitionPermissionCheck(
				allowed, err, req, defInfo.Kind, defType, appNamespace, fieldPaths)...)
		}
	case map[string][]workflowStepLocation:
		for defType, locations := range typedMap {
			allowed, err := h.checkDefinitionPermission(ctx, req, defInfo.GVR.Resource, defType, appNamespace)
			fieldPaths := buildFieldPaths(locations)
			errs = append(errs, h.processDefinitionPermissionCheck(
				allowed, err, req, defInfo.Kind, defType, appNamespace, fieldPaths)...)
		}
	}

	return errs
}

// ValidateDefinitionPermissions validates that the user has permissions to access all definition types
func (h *ValidatingHandler) ValidateDefinitionPermissions(ctx context.Context, app *v1beta1.Application, req admission.Request) field.ErrorList {
	// Check if definition validation is enabled
	if !utilfeature.DefaultMutableFeatureGate.Enabled(features.ValidateDefinitionPermissions) {
		return nil
	}

	var errs field.ErrorList
	usage := collectDefinitionUsage(app)

	// Validate ComponentDefinitions
	errs = append(errs, h.validateDefinitions(ctx, req, app.Namespace,
		reflect.TypeOf(v1beta1.ComponentDefinition{}), usage.componentTypes,
		func(indices interface{}) []*field.Path {
			var paths []*field.Path
			for _, idx := range indices.([]int) {
				paths = append(paths, field.NewPath("spec", "components").Index(idx).Child("type"))
			}
			return paths
		})...)

	// Validate TraitDefinitions
	errs = append(errs, h.validateDefinitions(ctx, req, app.Namespace,
		reflect.TypeOf(v1beta1.TraitDefinition{}), usage.traitTypes,
		func(locations interface{}) []*field.Path {
			var paths []*field.Path
			for _, loc := range locations.([][2]int) {
				paths = append(paths,
					field.NewPath("spec", "components").Index(loc[0]).Child("traits").Index(loc[1]).Child("type"))
			}
			return paths
		})...)

	// Validate PolicyDefinitions
	errs = append(errs, h.validateDefinitions(ctx, req, app.Namespace,
		reflect.TypeOf(v1beta1.PolicyDefinition{}), usage.policyTypes,
		func(indices interface{}) []*field.Path {
			var paths []*field.Path
			for _, idx := range indices.([]int) {
				paths = append(paths, field.NewPath("spec", "policies").Index(idx).Child("type"))
			}
			return paths
		})...)

	// Validate WorkflowStepDefinitions
	errs = append(errs, h.validateDefinitions(ctx, req, app.Namespace,
		reflect.TypeOf(v1beta1.WorkflowStepDefinition{}), usage.workflowStepTypes,
		func(locations interface{}) []*field.Path {
			var paths []*field.Path
			for _, loc := range locations.([]workflowStepLocation) {
				paths = append(paths, getWorkflowStepFieldPath(loc))
			}
			return paths
		})...)

	errs = append(errs, h.validateIndirectReach(ctx, app, req)...)

	return errs
}

// getWorkflowStepFieldPath constructs the field path for a workflow step or sub-step
func getWorkflowStepFieldPath(loc workflowStepLocation) *field.Path {
	if !loc.IsSubStep {
		// Regular step
		return field.NewPath("spec", "workflow", "steps").Index(loc.StepIndex).Child("type")
	}
	// Sub-step
	return field.NewPath("spec", "workflow", "steps").Index(loc.StepIndex).Child("subSteps").Index(loc.SubStepIndex).Child("type")
}

// ValidateAnnotations validates whether the application has both autoupdate and publish version annotations
func (h *ValidatingHandler) ValidateAnnotations(_ context.Context, app, oldApp *v1beta1.Application) field.ErrorList {
	var annotationsErrs field.ErrorList

	// Only adding the opt-out is refused, and only while global policies apply at all. An app
	// that already carries it stays updatable; the controller ignores the annotation there.
	carriedForward := oldApp != nil && oldApp.Annotations[oam.AnnotationSkipGlobalPolicies] == "true"
	globalsApply := utilfeature.DefaultMutableFeatureGate.Enabled(features.EnableApplicationScopedPolicies) &&
		utilfeature.DefaultMutableFeatureGate.Enabled(features.EnableGlobalPolicies)
	if app.Annotations[oam.AnnotationSkipGlobalPolicies] == "true" && !carriedForward && globalsApply && !commonconfig.AllowSkipGlobalPolicies {
		annotationsErrs = append(annotationsErrs, field.Forbidden(
			field.NewPath("metadata", "annotations").Key(oam.AnnotationSkipGlobalPolicies),
			"global platform policies are mandatory; applications cannot opt out of them"))
	}

	// app.oam.dev/restart-workflow: a recurring interval below oam.MinWorkflowRestartInterval
	// changed or added on update is refused here, where the author sees why. A value already
	// stored is carried forward, so an Application admitted before this check stays updatable
	// (by the controller as well); the controller treats it as the minimum. On create it is
	// admitted with a warning (workflowRestartWarnings) for the same reason: a create cannot be
	// told from the restore or GitOps replace of an Application stored with that value. A
	// malformed value is admitted with a warning; the controller ignores it.
	if v, changed := workflowRestartChanged(app, oldApp); changed && oldApp != nil {
		if restart, err := oam.ParseWorkflowRestart(v); err == nil {
			if err := restart.CheckMinimum(); err != nil {
				annotationsErrs = append(annotationsErrs, field.Invalid(
					field.NewPath("metadata", "annotations").Key(oam.AnnotationWorkflowRestart), v, err.Error()))
			}
		}
	}

	hasPublishVersion := app.Annotations[oam.AnnotationPublishVersion]
	hasAutoUpdate := app.Annotations[oam.AnnotationAutoUpdate]
	if hasAutoUpdate == "true" && hasPublishVersion != "" {
		annotationsErrs = append(annotationsErrs, field.Invalid(field.NewPath("metadata", "annotations"), app,
			"Application has both autoUpdate and publishVersion annotations. Only one can be present"))
	}
	return annotationsErrs
}

// maxTraitsPerComponent bounds the traits on one component. Every check and render that walks
// traits does work per trait (conflict checks, permission checks, and a render whose context
// grows with them), so a component with 30,000 plain traits ran the whole webhook timeout and
// failed as an InternalError. Components carry a handful of traits; at the default admission
// budgets about 800 property-less traits already exceed the render's 5s time budget (their
// render is quadratic: 2,000 took 34s in-process), so 1,000 refuses nothing admission could
// admit at its defaults, and fails fast with a clear message instead. The traits a policy patch
// adds count too (validatePatchedTraitCounts), and the controller's deploy step refuses a patch
// past it (envbinding.PatchComponents), so the cap holds for the rendered component.
const maxTraitsPerComponent = envbinding.MaxTraitsPerComponent

// validateTraitCounts refuses a component with more than maxTraitsPerComponent traits. Ratcheted
// on update: a component stored with more (before the cap existed) may still be updated as long
// as it gains no trait, so its Application does not become frozen.
func validateTraitCounts(app, oldApp *v1beta1.Application) field.ErrorList {
	var errs field.ErrorList
	for i, comp := range app.Spec.Components {
		n := len(comp.Traits)
		if n <= maxTraitsPerComponent {
			continue
		}
		if oldApp != nil && n <= storedTraitCount(oldApp, comp.Name) {
			continue
		}
		errs = append(errs, field.TooMany(field.NewPath("spec", "components").Index(i).Child("traits"), n, maxTraitsPerComponent))
	}
	return errs
}

// patchedTraitRefusal is a policy patch of an Application that takes a component past
// maxTraitsPerComponent: where it is, its key (policy, env and component names) and the refusal.
type patchedTraitRefusal struct {
	path *field.Path
	key  string
	err  *envbinding.TraitCountError
}

// patchedTraitRefusals applies app's inline override policies, in order and each to what the
// ones before it made, and each env of its env-binding policies to its components, as the
// controller's deploy step does, and returns the patches refused for the traits they add. A
// deploy step applies a subset of the override policies, or ones the workflow names, and the
// controller refuses a patch past the cap on its own; this tells the author at admission. A
// policy whose properties do not decode, or whose patch fails for another reason, is left to the
// policy's own validation.
func patchedTraitRefusals(app *v1beta1.Application) []patchedTraitRefusal {
	var out []patchedTraitRefusal
	comps := app.Spec.Components
	for i, p := range app.Spec.Policies {
		if p.Properties == nil {
			continue
		}
		path := field.NewPath("spec", "policies").Index(i).Child("properties")
		switch p.Type {
		case v1alpha1.OverridePolicyType:
			spec := &v1alpha1.OverridePolicySpec{}
			if err := json.Unmarshal(p.Properties.Raw, spec); err != nil {
				continue
			}
			patched, err := envbinding.PatchComponents(comps, spec.Components, nil)
			var tooMany *envbinding.TraitCountError
			if stderrors.As(err, &tooMany) {
				out = append(out, patchedTraitRefusal{path: path, key: p.Name + "/" + tooMany.Component, err: tooMany})
				continue
			}
			if err == nil {
				comps = patched
			}
		case v1alpha1.EnvBindingPolicyType:
			spec := &v1alpha1.EnvBindingSpec{}
			if err := json.Unmarshal(p.Properties.Raw, spec); err != nil {
				continue
			}
			for j, env := range spec.Envs {
				_, err := envbinding.PatchComponents(app.Spec.Components, env.Patch.Components, nil)
				var tooMany *envbinding.TraitCountError
				if stderrors.As(err, &tooMany) {
					out = append(out, patchedTraitRefusal{path: path.Child("envs").Index(j), key: p.Name + "/" + env.Name + "/" + tooMany.Component, err: tooMany})
				}
			}
		}
	}
	return out
}

// validatePatchedTraitCounts refuses an Application whose policy patches take a component past
// maxTraitsPerComponent (patchedTraitRefusals). Ratcheted on update as validateTraitCounts is: a
// refusal the stored Application has too, for the same policy and component and with as many
// traits or more, is let through, so an Application stored with such a policy is not frozen.
func validatePatchedTraitCounts(app, oldApp *v1beta1.Application) field.ErrorList {
	refusals := patchedTraitRefusals(app)
	if len(refusals) == 0 {
		return nil
	}
	stored := map[string]int{}
	if oldApp != nil {
		for _, r := range patchedTraitRefusals(oldApp) {
			stored[r.key] = max(stored[r.key], r.err.Count)
		}
	}
	var errs field.ErrorList
	for _, r := range refusals {
		if n, ok := stored[r.key]; ok && r.err.Count <= n {
			continue
		}
		errs = append(errs, field.Invalid(r.path, r.err.Count, r.err.Error()))
	}
	return errs
}

// storedTraitCount is how many traits app's component name has, 0 if it has none.
func storedTraitCount(app *v1beta1.Application, name string) int {
	for _, c := range app.Spec.Components {
		if c.Name == name {
			return len(c.Traits)
		}
	}
	return 0
}

// ValidateTraitConflicts validates TraitDefinition.spec.conflictsWith for traits
// attached to the same component. Kept outside ValidateComponents so it still
// runs when sharding skips component schematic validation.
func (h *ValidatingHandler) ValidateTraitConflicts(ctx context.Context, app *v1beta1.Application) field.ErrorList {
	var errs field.ErrorList
	defCtx := oamutil.SetNamespaceInCtx(ctx, app.Namespace)

	// Cache resolved TraitDefinitions across components so each trait type is fetched once.
	defCache := make(map[string]*v1beta1.TraitDefinition)
	getTraitDefinition := func(traitType string) (*v1beta1.TraitDefinition, error) {
		if def, ok := defCache[traitType]; ok {
			return def, nil
		}
		def := &v1beta1.TraitDefinition{}
		if err := oamutil.GetCapabilityDefinition(defCtx, h.Client, def, traitType, app.GetAnnotations()); err != nil {
			if errors.IsNotFound(err) {
				// Existence is validated elsewhere; missing defs are skipped here.
				defCache[traitType] = nil
				return nil, nil
			}
			return nil, err
		}
		defCache[traitType] = def
		return def, nil
	}

	for compIdx, comp := range app.Spec.Components {
		if len(comp.Traits) < 2 {
			continue
		}

		// Group the component's traits by definition, in order of first appearance.
		// Conflicts are a property of definitions, so comparing each distinct pair of
		// definitions once (and each definition with itself when it appears twice) finds
		// every conflict the trait pairs would, in time linear in the trait count.
		type traitGroup struct {
			def    *v1beta1.TraitDefinition
			first  int // index of the group's first trait
			second int // index of its second trait, or -1
		}
		var groups []*traitGroup
		groupOf := make(map[string]*traitGroup)
		for i, trait := range comp.Traits {
			if err := ctx.Err(); err != nil {
				return append(errs, field.InternalError(
					field.NewPath("spec", "components").Index(compIdx).Child("traits"),
					fmt.Errorf("trait conflict validation stopped: %w", err)))
			}
			if g, ok := groupOf[trait.Type]; ok {
				if g.second < 0 {
					g.second = i
				}
				continue
			}
			// Later copies of this definition join its group; one that fails to load or is
			// missing is reported (or skipped) once, by its first copy.
			g := &traitGroup{first: i, second: -1}
			groupOf[trait.Type] = g
			def, err := getTraitDefinition(trait.Type)
			if err != nil {
				// Fail closed so unresolved definitions cannot bypass conflict checks, but
				// log so operators can distinguish transient API/cache failures from policy rejects.
				klog.Errorf("Failed to resolve TraitDefinition %q for conflict validation: %v", trait.Type, err)
				errs = append(errs, field.InternalError(
					field.NewPath("spec", "components").Index(compIdx).Child("traits").Index(i).Child("type"),
					err))
				continue
			}
			if def == nil {
				continue
			}
			g.def = def
			groups = append(groups, g)
		}

		for i, first := range groups {
			if err := ctx.Err(); err != nil {
				return append(errs, field.InternalError(
					field.NewPath("spec", "components").Index(compIdx).Child("traits"),
					fmt.Errorf("trait conflict validation stopped: %w", err)))
			}
			// A definition that matches its own rules conflicts with a second copy of itself.
			if first.second >= 0 && traitConflictsWith(first.def, first.def) {
				errs = append(errs, field.Invalid(
					field.NewPath("spec", "components").Index(compIdx).Child("traits").Index(first.second).Child("type"),
					first.def.Name,
					fmt.Sprintf("trait %q conflicts with trait %q on component %q", first.def.Name, first.def.Name, comp.Name)))
			}
			for _, second := range groups[i+1:] {
				// Matching is unidirectional: either side declaring the other is enough.
				if traitConflictsWith(first.def, second.def) || traitConflictsWith(second.def, first.def) {
					errs = append(errs, field.Invalid(
						field.NewPath("spec", "components").Index(compIdx).Child("traits").Index(second.first).Child("type"),
						second.def.Name,
						fmt.Sprintf("trait %q conflicts with trait %q on component %q", first.def.Name, second.def.Name, comp.Name)))
				}
			}
		}
	}

	return errs
}

// traitConflictsWith reports whether def's conflictsWith rules match target.
func traitConflictsWith(def, target *v1beta1.TraitDefinition) bool {
	for _, rule := range def.Spec.ConflictsWith {
		if traitConflictRuleMatches(rule, target) {
			return true
		}
	}
	return false
}

// traitConflictRuleMatches checks a single conflictsWith rule against a TraitDefinition.
// Supported rule forms (see TraitDefinitionSpec.ConflictsWith docs):
//   - "*"                    matches any trait
//   - "<definition-name>"    matches the trait definition's name
//   - "<crd-name>"           matches the trait's referenced CRD name (definitionRef.name)
//   - "*.<group>"            matches any CRD in the given API group
//   - "labelSelector:<expr>" matches the trait definition's labels against a label selector
func traitConflictRuleMatches(rule string, target *v1beta1.TraitDefinition) bool {
	switch {
	case rule == "*":
		return true
	case strings.HasPrefix(rule, "labelSelector:"):
		selector, err := labels.Parse(strings.TrimPrefix(rule, "labelSelector:"))
		if err != nil {
			return false
		}
		return selector.Matches(labels.Set(target.GetLabels()))
	case rule == target.Name:
		return true
	case target.Spec.Reference.Name != "" && rule == target.Spec.Reference.Name:
		return true
	case strings.HasPrefix(rule, "*."):
		group := strings.TrimPrefix(rule, "*.")
		refName := target.Spec.Reference.Name
		if refName == "" {
			return false
		}
		if dot := strings.Index(refName, "."); dot >= 0 {
			return refName[dot+1:] == group
		}
		return false
	default:
		return false
	}
}

// ValidateCreate validates the Application on creation
func (h *ValidatingHandler) ValidateCreate(ctx context.Context, app *v1beta1.Application, req admission.Request) field.ErrorList {
	// First, before anything reads or compiles the Application's CUE.
	if errs := validateTraitCounts(app, nil); len(errs) > 0 {
		return errs
	}
	if errs := ValidateCUEDepth(app); len(errs) > 0 {
		return errs
	}
	// After the depth check, since it merges the policies' JSON.
	if errs := validatePatchedTraitCounts(app, nil); len(errs) > 0 {
		return errs
	}
	return h.validateSoundness(ctx, app, nil, req)
}

// workflowRestartChanged returns app's app.oam.dev/restart-workflow value and whether it is set and
// new on create, or added or changed on update.
func workflowRestartChanged(app, oldApp *v1beta1.Application) (string, bool) {
	v, ok := app.Annotations[oam.AnnotationWorkflowRestart]
	if !ok {
		return "", false
	}
	if oldApp == nil {
		return v, true
	}
	oldV, hadOld := oldApp.Annotations[oam.AnnotationWorkflowRestart]
	return v, !hadOld || oldV != v
}

// workflowRestartWarnings warns about a new or changed app.oam.dev/restart-workflow value the
// controller cannot parse and so ignores, and, on create, about a recurring interval below the
// minimum, which the controller raises to it. They are warnings, not refusals, so a typo does
// not block an otherwise valid write, nor a short interval the restore or GitOps replace of a
// stored Application.
func workflowRestartWarnings(app, oldApp *v1beta1.Application) []string {
	v, changed := workflowRestartChanged(app, oldApp)
	if !changed {
		return nil
	}
	restart, err := oam.ParseWorkflowRestart(v)
	if err != nil {
		return []string{fmt.Sprintf("metadata.annotations[%s]: %v; the controller will ignore it", oam.AnnotationWorkflowRestart, err)}
	}
	if oldApp == nil && restart.BelowMinimum() {
		return []string{fmt.Sprintf("metadata.annotations[%s]: %v; the controller raises it to %s",
			oam.AnnotationWorkflowRestart, restart.CheckMinimum(), oam.MinWorkflowRestartInterval)}
	}
	return nil
}

// validateSoundness runs the checks shared by create and update; oldApp is nil on create.
func (h *ValidatingHandler) validateSoundness(ctx context.Context, app, oldApp *v1beta1.Application, req admission.Request) field.ErrorList {
	var errs field.ErrorList

	errs = append(errs, h.ValidateAnnotations(ctx, app, oldApp)...)
	errs = append(errs, h.ValidateDefinitionPermissions(ctx, app, req)...)
	errs = append(errs, h.ValidateWorkflow(ctx, app)...)
	errs = append(errs, h.ValidateComponents(ctx, app)...)
	errs = append(errs, h.ValidateTraitConflicts(ctx, app)...)
	return errs
}

// ValidateUpdate validates the Application on update
func (h *ValidatingHandler) ValidateUpdate(ctx context.Context, newApp, oldApp *v1beta1.Application, req admission.Request) field.ErrorList {
	// First, before anything reads or compiles the Application's CUE, with the allowance
	// validateTraitCounts makes for a stored component.
	if errs := validateTraitCounts(newApp, oldApp); len(errs) > 0 {
		return errs
	}
	if errs := ValidateCUEDepth(newApp); len(errs) > 0 {
		return errs
	}
	if errs := validatePatchedTraitCounts(newApp, oldApp); len(errs) > 0 {
		return errs
	}
	errs := h.validateSoundness(ctx, newApp, oldApp, req)
	errs = append(errs, h.ValidateImmutableFields(ctx, newApp, oldApp)...)
	return errs
}
