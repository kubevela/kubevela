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

	apiequality "k8s.io/apimachinery/pkg/api/equality"

	"github.com/kubevela/pkg/controller/sharding"
	"github.com/kubevela/pkg/util/singleton"
	authv1 "k8s.io/api/authorization/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/util/validation/field"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	wfexpressions "github.com/kubevela/workflow/pkg/expressions"
	wfbuiltin "github.com/kubevela/workflow/pkg/tasks/builtin"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1alpha1"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/appfile"
	"github.com/oam-dev/kubevela/pkg/appkeeper"
	"github.com/oam-dev/kubevela/pkg/auth"
	velacache "github.com/oam-dev/kubevela/pkg/cache"
	commonconfig "github.com/oam-dev/kubevela/pkg/controller/common"
	"github.com/oam-dev/kubevela/pkg/cue/cuex/providers/validation"
	"github.com/oam-dev/kubevela/pkg/cue/cuex/providers/velaconfig"
	"github.com/oam-dev/kubevela/pkg/definition/celexpr"
	"github.com/oam-dev/kubevela/pkg/features"
	"github.com/oam-dev/kubevela/pkg/legacy"
	"github.com/oam-dev/kubevela/pkg/oam"
	oamutil "github.com/oam-dev/kubevela/pkg/oam/util"
	"github.com/oam-dev/kubevela/pkg/policy/envbinding"
	"github.com/oam-dev/kubevela/pkg/sources"
	webhookutils "github.com/oam-dev/kubevela/pkg/webhook/utils"
	"github.com/oam-dev/kubevela/pkg/workflow/step"
)

// ValidateWorkflow validates the Application workflow
func (h *ValidatingHandler) ValidateWorkflow(ctx context.Context, app *v1beta1.Application) field.ErrorList {
	var errs field.ErrorList
	if app.Spec.Workflow != nil {
		stepName := make(map[string]interface{})
		for _, step := range app.Spec.Workflow.Steps {
			if _, ok := stepName[step.Name]; ok {
				errs = append(errs, field.Invalid(field.NewPath("spec", "workflow", "steps"), step.Name, "duplicated step name"))
			}
			stepName[step.Name] = nil
			if step.Timeout != "" {
				errs = append(errs, h.ValidateTimeout(step.Name, step.Timeout)...)
			}
			for _, sub := range step.SubSteps {
				if _, ok := stepName[sub.Name]; ok {
					errs = append(errs, field.Invalid(field.NewPath("spec", "workflow", "steps", "subSteps"), sub.Name, "duplicated step name"))
				}
				stepName[sub.Name] = nil
				if step.Timeout != "" {
					errs = append(errs, h.ValidateTimeout(step.Name, step.Timeout)...)
				}
			}
		}
		// forEach.items may be an expression only in an Application that opts in,
		// where the workflow resolves it when the loop starts.
		stepsPath := field.NewPath("spec", "workflow", "steps")
		errs = append(errs, internalStepTypes(stepsPath, app.Spec.Workflow.Steps)...)
		errs = append(errs, h.referencedInternalSteps(ctx, app)...)
		enabled := sources.ExpressionsEnabledFor(app.GetAnnotations())
		errs = append(errs, wfbuiltin.ValidateForEachSteps(stepsPath, app.Spec.Workflow.Steps, enabled)...)
		errs = append(errs, wfexpressions.MisplacedConditions(stepsPath, app.Spec.Workflow.Steps)...)
		if enabled {
			errs = append(errs, wfexpressions.Validate(stepsPath, app.Spec.Workflow.Steps, app.Spec.Workflow.Mode,
				celexpr.Roots...)...)
		} else {
			errs = append(errs, wfexpressions.ConditionsWithoutExpressions(stepsPath, app.Spec.Workflow.Steps, conditionsDisabledMessage())...)
		}
	}
	return errs
}

// ValidateTimeout validates the timeout of steps
func (h *ValidatingHandler) ValidateTimeout(name, timeout string) field.ErrorList {
	var errs field.ErrorList
	_, err := time.ParseDuration(timeout)
	if err != nil {
		errs = append(errs, field.Invalid(field.NewPath("spec", "workflow", "steps", "timeout"), name, "invalid timeout, please use the format of timeout like 1s, 1m, 1h or 1d"))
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

// ValidateComponentNames reports duplicated component names.
//
// It reads only the Application, so it belongs to the soundness phase rather
// than behind appfile generation, where it would be reported only once every
// expression already type-checked.
func (h *ValidatingHandler) ValidateComponentNames(_ context.Context, app *v1beta1.Application) field.ErrorList {
	appParser := appfile.NewApplicationParser(&appRevBypassCacheClient{Client: h.Client})
	if i, err := appParser.ValidateComponentNames(app); err != nil {
		return field.ErrorList{field.Invalid(
			field.NewPath(fmt.Sprintf("components[%d].name", i)), app, err.Error())}
	}
	return nil
}

// ValidateComponents generates the appfile and renders it, which is the only way
// to learn what no static check can tell: that the templates evaluate, the traits
// apply, and the sources actually resolve.
//
// It is the expensive half of validation and the destructive-adjacent one - source
// resolution here issues whatever HTTP, git or Kubernetes reads the definitions
// perform - so ValidateCreate does not call it until everything cheaper has
// passed.
func (h *ValidatingHandler) ValidateComponents(ctx context.Context, app *v1beta1.Application) field.ErrorList {
	if sharding.EnableSharding && !utilfeature.DefaultMutableFeatureGate.Enabled(features.ValidateComponentWhenSharding) {
		return nil
	}
	var componentErrs field.ErrorList
	// The render runs the Application's definitions, so what they read keeps to its namespace.
	ctx = velaconfig.WithConsumerNamespace(ctx, app.Namespace)
	// Under authentication the render runs as the user the Application runs as: the one a
	// cross-namespace config read is reviewed for, and the one ref-objects are read as. A
	// signature not bound to the Application is dropped from a copy first, so no part of the
	// render acts as an identity the controller would not, and the admitted object is left as is.
	rendered := app
	if utilfeature.DefaultMutableFeatureGate.Enabled(features.AuthenticateApplication) {
		rendered = app.DeepCopy()
		auth.DropUnboundIdentity(rendered)
		ctx = velaconfig.WithConsumerUser(ctx, auth.GetUserInfoInAnnotation(&rendered.ObjectMeta))
	}
	// The Application the render is for, which a template may not substitute (vela/helm).
	ctx = auth.WithApplicationIdentity(ctx, rendered)
	// A use the render makes of an old behaviour a --legacy-* flag at audit keeps is logged
	// with this Application's name. No Event: the object may not exist yet, and the
	// controller reports the same use on it when it renders.
	ctx = legacy.WithSubject(ctx, nil, app)
	// try to generate an app file
	cli := &appRevBypassCacheClient{Client: h.Client}
	appParser := appfile.NewApplicationParser(cli)

	// A type: addon or type: crate component renders to a package's own
	// Application, which the provider would otherwise fetch from a remote
	// registry while the apiserver holds this request open. See
	// validation.WithValidationOnly.
	af, err := appParser.GenerateAppFile(validation.WithValidationOnly(ctx), rendered)
	if err != nil {
		componentErrs = append(componentErrs, field.Invalid(field.NewPath("spec"), app, err.Error()))
		// cannot generate appfile, no need to validate further
		return componentErrs
	}
	af.PolicyContext = h.policyContextView(ctx, rendered, af)
	// An Application with large parameters is rendered first in the bounded
	// evaluator; the render below then runs as before.
	if err := webhookutils.GuardApplication(ctx, rendered, af); err != nil {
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
	release, err := webhookutils.AcquireApplicationRender(ctx, rendered, af)
	if err != nil {
		return append(componentErrs, field.Invalid(field.NewPath("spec"), app.Name,
			"rendering the components with their properties: "+err.Error()))
	}
	defer release()
	if err := appParser.ValidateCUESchematicAppfile(ctx, af); err != nil {
		componentErrs = append(componentErrs, field.Invalid(field.NewPath("schematic"), app, conciseSchematicError(err)))
	}
	return componentErrs
}

// conciseSchematicError renders a schematic validation error for admission. A
// failed provider call names its path and the provider's own error, without the
// call's parameters, so credentials passed to the provider stay out of the
// response.
func conciseSchematicError(err error) string {
	return err.Error()
}

// checkDefinitionPermission checks if user has permission to access a definition in either system namespace or app namespace
func (h *ValidatingHandler) checkDefinitionPermission(ctx context.Context, req admission.Request, resource, definitionType, appNamespace string) (bool, error) {
	return appfile.UserCanGetDefinition(ctx, h.Client, req.UserInfo, resource, definitionType, appNamespace)
}

// baseDefinitionName strips the revision a type may pin, leaving the definition
// name. Types carrying no version are returned unchanged.
func baseDefinitionName(definitionType string) string {
	return velacache.BaseTypeName(definitionType)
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
	sourceTypes       map[string][]int
	// overrideComponentTypes and overrideTraitTypes are the types override
	// policies set, by the path each is set at.
	overrideComponentTypes map[string][]*field.Path
	overrideTraitTypes     map[string][]*field.Path
}

// collectDefinitionUsage collects all unique definition types and their locations in the application
func collectDefinitionUsage(app *v1beta1.Application) *definitionUsage {
	usage := &definitionUsage{
		componentTypes:    make(map[string][]int),
		traitTypes:        make(map[string][][2]int),
		policyTypes:       make(map[string][]int),
		workflowStepTypes: make(map[string][]workflowStepLocation),
		sourceTypes:       make(map[string][]int),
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
	for i, source := range app.Spec.Sources {
		usage.sourceTypes[source.Type] = append(usage.sourceTypes[source.Type], i)
	}
	usage.overrideComponentTypes, usage.overrideTraitTypes = overrideTypes(app)

	return usage
}

// overrideTypes collects the component and trait types the Application's
// override policies set, with the path of each. A policy whose properties do
// not decode is left to the policy's own validation.
func overrideTypes(app *v1beta1.Application) (map[string][]*field.Path, map[string][]*field.Path) {
	comps, traits := map[string][]*field.Path{}, map[string][]*field.Path{}
	for i, p := range app.Spec.Policies {
		if p.Type != v1alpha1.OverridePolicyType || p.Properties == nil {
			continue
		}
		spec := &v1alpha1.OverridePolicySpec{}
		if err := json.Unmarshal(p.Properties.Raw, spec); err != nil {
			continue
		}
		base := field.NewPath("spec", "policies").Index(i).Child("properties", "components")
		for j, c := range spec.Components {
			if c.Type != "" {
				comps[c.Type] = append(comps[c.Type], base.Index(j).Child("type"))
			}
			for k, t := range c.Traits {
				if t.Type != "" {
					traits[t.Type] = append(traits[t.Type], base.Index(j).Child("traits").Index(k).Child("type"))
				}
			}
		}
	}
	return comps, traits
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

	resolveAndCheck := func(defType string, fieldPaths []*field.Path) field.ErrorList {
		return h.permitDefinition(ctx, req, appNamespace, definitionType, defType, fieldPaths)
	}

	switch typedMap := usageMap.(type) {
	case map[string][]int:
		for defType, indices := range typedMap {
			errs = append(errs, resolveAndCheck(defType, buildFieldPaths(indices))...)
		}
	case map[string][][2]int:
		for defType, locations := range typedMap {
			errs = append(errs, resolveAndCheck(defType, buildFieldPaths(locations))...)
		}
	case map[string][]workflowStepLocation:
		for defType, locations := range typedMap {
			errs = append(errs, resolveAndCheck(defType, buildFieldPaths(locations))...)
		}
	}

	return errs
}

// permitDefinition resolves a type string to its installed name, checks the requester may use it,
// then that it exists, reporting each problem at fieldPaths. Resolution and existence errors are
// field errors so the user sees them at apply time rather than in the application status.
func (h *ValidatingHandler) permitDefinition(ctx context.Context, req admission.Request, appNamespace string,
	definitionType reflect.Type, defType string, fieldPaths []*field.Path) field.ErrorList {
	defInfo, ok := v1beta1.DefinitionTypeMap[definitionType]
	if !ok {
		klog.Errorf("Unknown definition type: %v", definitionType)
		return nil
	}
	// Set the app namespace so ResolveCrateType can search the right namespaces.
	ctx = oamutil.SetNamespaceInCtx(ctx, appNamespace)
	capType := capTypeFromDefinitionType(definitionType)
	toFieldErrs := func(msg string) field.ErrorList {
		ferrs := make(field.ErrorList, len(fieldPaths))
		for i, fp := range fieldPaths {
			ferrs[i] = field.Invalid(fp, defType, msg)
		}
		return ferrs
	}
	resolution, err := appfile.ResolveType(ctx, h.Client, defType, capType)
	if err != nil {
		return toFieldErrs(err.Error())
	}
	resolved := resolution.Name
	// Permission is checked before existence, deliberately. Resolution has to
	// come first so the check runs against the installed name rather than the
	// "s3/v1/bucket" spelling, but reporting existence to a caller who has no
	// permission on the definition would hand them an existence oracle they
	// did not have before type resolution was introduced. A refused redirect
	// names where the type is redirected, which the admission warnings say to
	// anyone anyway, and nothing about whether that definition is installed.
	allowed, permErr := h.checkDefinitionPermission(ctx, req, defInfo.GVR.Resource, resolved, appNamespace)
	if permErr == nil && !allowed && resolution.ReplacedBy != "" {
		klog.Infof("User %q does not have permission to access %s %q, which %q is redirected to",
			req.UserInfo.Username, defInfo.Kind, resolved, defType)
		refusal := appfile.TypeReplacement{Type: defType, ReplacedBy: resolution.ReplacedBy}.Refusal(req.UserInfo.Username)
		ferrs := make(field.ErrorList, len(fieldPaths))
		for i, fp := range fieldPaths {
			ferrs[i] = field.Forbidden(fp, refusal)
		}
		return ferrs
	}
	if permErrs := h.processDefinitionPermissionCheck(allowed, permErr, req, defInfo.Kind, resolved, appNamespace, fieldPaths); len(permErrs) > 0 {
		return permErrs
	}
	// Permitted: now confirm the definition is actually installed. This is what
	// catches a Form 3 reference, whose resolution is pure string math and never
	// touches the cluster.
	if err := appfile.DefinitionExists(ctx, h.Client, baseDefinitionName(resolved), capType); err != nil {
		return toFieldErrs(err.Error())
	}
	return nil
}

// capTypeFromDefinitionType maps a reflect.Type for a definition struct to the
// corresponding types.CapType used by ResolveCrateType.
func capTypeFromDefinitionType(definitionType reflect.Type) types.CapType {
	switch definitionType {
	case reflect.TypeOf(v1beta1.TraitDefinition{}):
		return types.TypeTrait
	case reflect.TypeOf(v1beta1.PolicyDefinition{}):
		return types.TypePolicy
	case reflect.TypeOf(v1beta1.WorkflowStepDefinition{}):
		return types.TypeWorkflowStep
	case reflect.TypeOf(v1beta1.SourceDefinition{}):
		return types.TypeSource
	default:
		return types.TypeComponentDefinition
	}
}

// ValidateDefinitionPermissions validates that the user has permissions to access all definition types
func (h *ValidatingHandler) ValidateDefinitionPermissions(ctx context.Context, app *v1beta1.Application, req admission.Request) field.ErrorList {
	// Check if definition validation is enabled
	if !utilfeature.DefaultMutableFeatureGate.Enabled(features.ValidateDefinitionPermissions) {
		return nil
	}

	var errs field.ErrorList
	// Only the types the Application names are checked, never what they extend.
	// Granting a team an abstraction and not the expressive definition under it
	// is the point: the abstraction is the capability.
	usage := collectDefinitionUsage(app)

	// Validate ComponentDefinitions
	errs = append(errs, h.validateDefinitions(ctx, req, app.Namespace,
		reflect.TypeOf(v1beta1.ComponentDefinition{}), usage.componentTypes,
		func(indices interface{}) []*field.Path {
			return componentTypePaths(indices.([]int))
		})...)

	// Validate TraitDefinitions
	errs = append(errs, h.validateDefinitions(ctx, req, app.Namespace,
		reflect.TypeOf(v1beta1.TraitDefinition{}), usage.traitTypes,
		func(locations interface{}) []*field.Path {
			return traitTypePaths(locations.([][2]int))
		})...)

	// Validate PolicyDefinitions
	errs = append(errs, h.validateDefinitions(ctx, req, app.Namespace,
		reflect.TypeOf(v1beta1.PolicyDefinition{}), usage.policyTypes,
		func(indices interface{}) []*field.Path {
			return policyTypePaths(indices.([]int))
		})...)

	// Validate WorkflowStepDefinitions
	errs = append(errs, h.validateDefinitions(ctx, req, app.Namespace,
		reflect.TypeOf(v1beta1.WorkflowStepDefinition{}), usage.workflowStepTypes,
		func(locations interface{}) []*field.Path {
			return workflowStepTypePaths(locations.([]workflowStepLocation))
		})...)

	// Validate SourceDefinitions
	errs = append(errs, h.validateDefinitions(ctx, req, app.Namespace,
		reflect.TypeOf(v1beta1.SourceDefinition{}), usage.sourceTypes,
		func(indices interface{}) []*field.Path {
			return sourceTypePaths(indices.([]int))
		})...)

	// What the Application reaches through references is checked as if it were named inline,
	// and the requester must be able to read each object it reaches it through: the controller
	// reads them with its own identity and runs what they name.
	r := indirectReach(ctx, h.Client, app)
	for _, u := range r.unreadable {
		errs = append(errs, field.InternalError(u.path, u.err))
	}
	for _, obj := range r.objects {
		allowed, err := auth.UserCan(ctx, h.Client, req.UserInfo, authv1.ResourceAttributes{
			Verb: "get", Group: "core.oam.dev", Version: "v1alpha1", Resource: obj.resource, Namespace: obj.namespace, Name: obj.name,
		})
		switch {
		case err != nil:
			errs = append(errs, field.InternalError(obj.path, fmt.Errorf("cannot check access to %s %s/%s: %w", obj.kind, obj.namespace, obj.name, err)))
		case !allowed:
			errs = append(errs, field.Forbidden(obj.path, fmt.Sprintf("user %q cannot read %s %q in namespace %q, which this field references",
				req.UserInfo.Username, obj.kind, obj.name, obj.namespace)))
		}
	}
	for _, use := range r.uses {
		errs = append(errs, h.permitDefinition(ctx, req, app.Namespace, reflect.TypeOf(use.newDef()).Elem(), use.defType, []*field.Path{use.path})...)
	}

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
func (h *ValidatingHandler) ValidateAnnotations(ctx context.Context, app, oldApp *v1beta1.Application, req admission.Request) field.ErrorList {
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

	// crates.oam.dev/install-namespace redirects where a type: crate
	// component's definitions install (vela-templates/.../crate.cue's
	// _fromAddon check). Only the addon renderer is meant to set it, on the
	// addon's own owned Application; a user's own Application setting it
	// directly would otherwise redirect a crate install into any namespace
	// the controller can reach, bypassing namespace restrictions and RBAC.
	//
	// Only a write that actually introduces, changes, or removes the value
	// is checked -- removal matters too: clearing an already-set annotation
	// flips _fromAddon back to false, silently falling through to
	// context.namespace (vela-system, for the addon's owned Application),
	// the same bypass as setting an arbitrary value, just landing on a
	// fixed one instead of an attacker-chosen one. A write that carries an
	// already-admitted value forward exactly as it was (present and equal,
	// or absent on both sides) is left alone no matter who makes it: that
	// state was already vetted, and requiring every subsequent write to
	// come from the controller would make the addon's own owned Application
	// unupdatable by anything else once the annotation lands on it.
	newVal, hasNew := app.Annotations[oam.AnnotationCrateInstallNamespace]
	var oldVal string
	var hadOld bool
	if oldApp != nil {
		oldVal, hadOld = oldApp.Annotations[oam.AnnotationCrateInstallNamespace]
	}
	unchanged := hasNew == hadOld && oldVal == newVal
	if !unchanged {
		// The controller writes for every tenant, so being the controller only proves the write
		// came through dispatch. The renderer records the installing Application's namespace, so a
		// write is the renderer's when the crates would install where the Application that
		// dispatched it lives: the annotation's value, or without it the Application's own namespace.
		// An addon's owned Application lives in vela-system and passes its admitted value on to the
		// crate Applications it dispatches, so a dispatcher carrying the same value also vouches.
		installsInto := app.Namespace
		if hasNew {
			installsInto = newVal
		}
		dispatcher := dispatchingNamespace(app)
		renderer := h.fromController(req) && dispatcher != "" &&
			(installsInto == dispatcher || newVal != "" && h.dispatcherInstallsInto(ctx, app) == newVal)
		if !renderer {
			annotationsErrs = append(annotationsErrs, field.Forbidden(
				field.NewPath("metadata", "annotations").Key(oam.AnnotationCrateInstallNamespace),
				"only the addon renderer may set or remove this annotation, for the namespace of the Application that installs the addon"))
		}
	}
	return annotationsErrs
}

// dispatcherInstallsInto is the install-namespace annotation of the Application that dispatched
// obj, or "" when it has none or cannot be read. It reads live where it can, as a dispatcher
// created moments before may not be in the cache yet.
func (h *ValidatingHandler) dispatcherInstallsInto(ctx context.Context, obj metav1.Object) string {
	labels := obj.GetLabels()
	name, namespace := labels[oam.LabelAppName], labels[oam.LabelAppNamespace]
	if name == "" || namespace == "" {
		return ""
	}
	var reader client.Reader = h.Client
	if h.APIReader != nil {
		reader = h.APIReader
	}
	if reader == nil {
		return ""
	}
	dispatcher := &v1beta1.Application{}
	if err := reader.Get(ctx, client.ObjectKey{Namespace: namespace, Name: name}, dispatcher); err != nil {
		return ""
	}
	return dispatcher.Annotations[oam.AnnotationCrateInstallNamespace]
}

// maxTraitsPerComponent bounds the traits on one component. Every check and render that walks
// traits does work per trait (conflict checks, permission checks, expression plans, and a render
// whose context grows with them), so a component with 30,000 plain traits ran the whole webhook
// timeout and failed as an InternalError. Components carry a handful of traits; at the default
// admission budgets about 800 property-less traits already exceed the render's 5s time budget
// (their render is quadratic: 2,000 took 34s in-process), so 1,000 refuses nothing admission
// could admit at its defaults, and fails fast with a clear message instead. The traits a policy
// patch adds count too (validatePatchedTraitCounts), and the controller's deploy step refuses a
// patch past it (envbinding.PatchComponents), so the cap holds for the rendered component.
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

	// Resolve each distinct type string and definition once: a component may repeat one trait
	// type many times, and every copy resolves to the same definition.
	type resolvedType struct {
		name string
		err  error
	}
	resolveCache := make(map[string]resolvedType)
	inheritedCache := make(map[string]*v1beta1.TraitDefinition)

	for compIdx, comp := range app.Spec.Components {
		if len(comp.Traits) < 2 {
			continue
		}

		// Group the component's traits by resolved definition, in order of first appearance.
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
			// Resolve Form 1/2/3 type strings to the installed Kubernetes name before
			// looking up the TraitDefinition. On resolution error (invalid syntax,
			// ambiguous) we skip this trait: type existence is validated elsewhere and
			// we must not block admission solely because conflict detection can't run.
			r, ok := resolveCache[trait.Type]
			if !ok {
				r.name, r.err = appfile.ResolveCrateType(defCtx, h.Client, trait.Type, types.TypeTrait)
				resolveCache[trait.Type] = r
			}
			if r.err != nil {
				continue
			}
			resolved := r.name
			if g, ok := groupOf[resolved]; ok {
				if g.second < 0 {
					g.second = i
				}
				continue
			}
			// Later copies of this definition join its group; one that fails to resolve
			// or is missing is reported (or skipped) once, by its first copy.
			g := &traitGroup{first: i, second: -1}
			groupOf[resolved] = g
			def, err := getTraitDefinition(resolved)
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
			inherited, ok := inheritedCache[resolved]
			if !ok {
				inherited, err = withInheritedConflicts(def, getTraitDefinition)
				if err != nil {
					errs = append(errs, field.InternalError(
						field.NewPath("spec", "components").Index(compIdx).Child("traits").Index(i).Child("type"), err))
					continue
				}
				inheritedCache[resolved] = inherited
			}
			g.def = inherited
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

// withInheritedConflicts returns def with the conflictsWith it inherits: a trait that declares
// none takes its nearest ancestor's, as rendering does.
func withInheritedConflicts(def *v1beta1.TraitDefinition, get func(string) (*v1beta1.TraitDefinition, error)) (*v1beta1.TraitDefinition, error) {
	if len(def.Spec.ConflictsWith) > 0 || def.Spec.Extends == "" {
		return def, nil
	}
	seen := map[string]bool{def.Name: true}
	for current := def; current.Spec.Extends != ""; {
		parentName := baseDefinitionName(current.Spec.Extends)
		if seen[parentName] {
			return def, nil // a cycle, refused where definitions are validated
		}
		seen[parentName] = true
		parent, err := get(parentName)
		if err != nil || parent == nil {
			return def, err
		}
		if len(parent.Spec.ConflictsWith) > 0 {
			inherited := def.DeepCopy()
			inherited.Spec.ConflictsWith = parent.Spec.ConflictsWith
			return inherited, nil
		}
		current = parent
	}
	return def, nil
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
//   - "<crate>/<apiVersion>/<name>" matches a crate-backed trait by its full name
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
			// TraitDefinition admission rejects malformed selectors. Fail closed
			// here in case a legacy invalid definition is already stored.
			return true
		}
		return selector.Matches(labels.Set(target.GetLabels()))
	case rule == target.Name:
		return true
	case target.Spec.Reference.Name != "" && rule == target.Spec.Reference.Name:
		return true
	case strings.Contains(rule, "/") && rule == crateSlashFullName(target):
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

// crateSlashFullName returns the crate full name ("crate/apiVersion/name")
// for a crate-backed TraitDefinition, or "" if target is not crate-backed.
// It prefers the identity labels and falls back to the full-name annotation,
// whose stored form joins the same parts with "-".
func crateSlashFullName(target *v1beta1.TraitDefinition) string {
	labels := target.GetLabels()
	crate := labels[types.LabelDefinitionCrate]
	apiVersion := labels[types.LabelDefinitionCrateAPIVersion]
	name := labels[types.LabelDefinitionName]
	if crate != "" && apiVersion != "" && name != "" {
		return crate + "/" + apiVersion + "/" + name
	}
	full := target.GetAnnotations()[types.AnnoDefinitionCrateFullName]
	if full == "" {
		return ""
	}
	if crate != "" && apiVersion != "" {
		prefix := crate + "-" + apiVersion + "-"
		if short, ok := strings.CutPrefix(full, prefix); ok && short != "" {
			return crate + "/" + apiVersion + "/" + short
		}
	}
	parts := strings.Split(full, "-")
	if len(parts) < 3 {
		return ""
	}
	// The definition name follows the crate-apiVersion prefix; re-joining the
	// remainder preserves names that themselves contain "-".
	return parts[0] + "/" + parts[1] + "/" + strings.Join(parts[2:], "-")
}

// ValidateCreate validates the Application on creation.
//
// Validation runs in two phases, and the second is not attempted when the first
// finds anything:
//
//	soundness   is the Application well-formed?  expressions compile, their types
//	            fit the parameters they feed, sources are declared and ordered,
//	            names are unique, permissions hold
//	rendering   does it actually render?  generate the appfile, evaluate every
//	            template and trait, resolve every source for real
//
// The gate earns its place twice. Rendering restates soundness failures in the
// evaluator's words and against a coarser field path, so the same mistake would
// be reported twice and the second telling is the worse one. And rendering is
// not free of consequence: resolving a source at admission issues whatever HTTP,
// git or Kubernetes reads its definition performs, so an Application already
// known to be invalid would still reach out to the world before being refused.
//
// The cost is that a soundness failure hides any rendering failure until it is
// fixed - the usual compiler trade, fewer and more precise errors per round, and
// the reason the phases are named in the errors they produce.
func (h *ValidatingHandler) ValidateCreate(ctx context.Context, app *v1beta1.Application, req admission.Request) (field.ErrorList, []string) {
	// First, before anything reads or compiles the Application's CUE.
	if errs := validateTraitCounts(app, nil); len(errs) > 0 {
		return errs, nil
	}
	if errs := ValidateCUEDepth(app); len(errs) > 0 {
		return errs, nil
	}
	// After the depth check, since it merges the policies' JSON.
	if errs := validatePatchedTraitCounts(app, nil); len(errs) > 0 {
		return errs, nil
	}
	h = h.withCarriedDefinitions(app)
	if errs := h.ValidateEarlierTrackers(ctx, app); len(errs) > 0 {
		return errs, nil
	}
	errs, warnings := h.validateSoundness(ctx, app, nil, req)
	if len(errs) > 0 {
		return errs, warnings
	}
	return h.validateRendering(ctx, app), warnings
}

// validateSoundness runs every check that can be made without rendering: whether
// the Application is well-formed, its expressions compile, their types fit the
// parameters they feed, its sources are declared and ordered, its names unique.
//
// Nothing here evaluates a template or resolves a source, so it is cheap and has
// no side effects.
//
// A requester refused the definitions the Application uses gets only the refusals. The content
// checks read definitions with the webhook's own identity and quote them, so run for someone who
// may not use those definitions they would say what the definitions are, and whether they exist.
func (h *ValidatingHandler) validateSoundness(ctx context.Context, app, oldApp *v1beta1.Application, req admission.Request) (field.ErrorList, []string) {
	errs, refusedDefinitions := h.validateRequester(ctx, app, oldApp, req)
	if refusedDefinitions {
		return errs, nil
	}
	contentErrs, warnings := h.validateContent(ctx, app, oldApp)
	return append(errs, contentErrs...), append(workflowRestartWarnings(app, oldApp), warnings...)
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

// validateRequester runs the soundness checks that turn on who is asking: whether they may set
// the annotations they set, use the definitions the Application names, and install the addons
// and crates its components name. refusedDefinitions reports that the definition-permission check
// refused the requester (a definition, or an object it reaches the definitions through); the
// installer check is then skipped, since whether a refused definition installs anything is
// itself something about it. Only a Forbidden error is a refusal; after any other, such as a
// type that does not resolve, the other checks still run.
func (h *ValidatingHandler) validateRequester(ctx context.Context, app, oldApp *v1beta1.Application, req admission.Request) (errs field.ErrorList, refusedDefinitions bool) {
	errs = h.ValidateAnnotations(ctx, app, oldApp, req)
	permissionErrs := h.ValidateDefinitionPermissions(ctx, app, req)
	errs = append(errs, permissionErrs...)
	for _, e := range permissionErrs {
		if e.Type == field.ErrorTypeForbidden {
			return errs, true
		}
	}
	return append(errs, h.ValidateInstallers(ctx, app, oldApp, req)...), false
}

// validateContent runs the soundness checks on what the Application says.
func (h *ValidatingHandler) validateContent(ctx context.Context, app, oldApp *v1beta1.Application) (field.ErrorList, []string) {
	errs, warnings := h.ValidateDefinitionRestrictions(ctx, app, oldApp)
	errs = append(errs, h.validateSources(ctx, app, oldApp)...)
	errs = append(errs, h.ValidatePolicyPatchTypes(ctx, app)...)
	errs = append(errs, h.ValidateAbstractTypes(ctx, app)...)
	errs = append(errs, h.ValidatePendingDefinitions(ctx, app)...)
	deprecatedErrs, deprecated := h.ValidateDeprecatedDefinitions(ctx, app, oldApp)
	errs = append(errs, deprecatedErrs...)
	warnings = append(warnings, deprecated...)
	warnings = append(warnings, h.ValidateReplacedTypes(ctx, app)...)
	errs = append(errs, h.ValidateWorkflow(ctx, app)...)
	errs = append(errs, h.ValidateComponentNames(ctx, app)...)
	errs = append(errs, h.ValidateTraitConflicts(ctx, app)...)
	appliesToErrs, appliesToWarnings := h.ValidateTraitAppliesTo(ctx, app, oldApp)
	errs = append(errs, appliesToErrs...)
	warnings = append(warnings, appliesToWarnings...)
	return errs, warnings
}

// validateRendering renders the Application's components.
func (h *ValidatingHandler) validateRendering(ctx context.Context, app *v1beta1.Application) field.ErrorList {
	errs := h.ValidateComponents(ctx, app)
	errs = append(errs, h.ValidateAddonComponents(ctx, app)...)
	return append(errs, h.ValidateCrateComponents(ctx, app)...)
}

// ValidateUpdate validates the Application on update
//
// The immutable-field check is soundness, not rendering, so it gates the render
// alongside the rest rather than being reported after it.
//
// An update that leaves the spec as it is cannot be refused for a problem the stored
// Application already has: a rule added since it was admitted would otherwise refuse every
// later label, annotation or publishVersion change, and only deletion would get past it. Such a
// problem is returned as a warning. The checks on who is asking, and any spec change, are
// enforced in full.
func (h *ValidatingHandler) ValidateUpdate(ctx context.Context, newApp, oldApp *v1beta1.Application, req admission.Request) (field.ErrorList, []string) {
	// First, with the allowance validateTraitCounts makes for a stored component.
	if errs := validateTraitCounts(newApp, oldApp); len(errs) > 0 {
		return errs, nil
	}
	// First, and with no allowance for an unchanged spec: the controller compiles this CUE on
	// every reconcile, so it is never let through.
	if errs := ValidateCUEDepth(newApp); len(errs) > 0 {
		return errs, nil
	}
	if errs := validatePatchedTraitCounts(newApp, oldApp); len(errs) > 0 {
		return errs, nil
	}
	h = h.withCarriedDefinitions(newApp)
	// A definition removed since is no rule that changed: the Application can no longer render,
	// so its update is validated in full.
	specUnchanged := apiequality.Semantic.DeepEqual(newApp.Spec, oldApp.Spec) && !h.usesMissingDefinition(ctx, newApp)
	errs, refusedDefinitions := h.validateRequester(ctx, newApp, oldApp, req)
	if refusedDefinitions {
		return errs, nil // only the refusals, as on create
	}
	errs = append(errs, h.ValidateImmutableFields(ctx, newApp, oldApp)...)
	contentErrs, warnings := h.validateContent(ctx, newApp, oldApp)
	warnings = append(workflowRestartWarnings(newApp, oldApp), warnings...)
	contentErrs, stored := withoutStoredProblems(contentErrs, specUnchanged, func() field.ErrorList {
		storedErrs, _ := h.validateContent(ctx, oldApp, oldApp)
		return storedErrs
	})
	errs = append(errs, contentErrs...)
	warnings = append(warnings, stored...)
	if len(errs) > 0 {
		return errs, warnings
	}
	if specUnchanged {
		// The stored Application below has the same spec, so the bounded
		// child's answer for the new one serves for it too when it renders
		// the same payload (its labels and annotations are the same).
		ctx = webhookutils.WithApplicationGuardMemo(ctx)
	}
	renderErrs, stored := withoutStoredProblems(h.validateRendering(ctx, newApp), specUnchanged, func() field.ErrorList {
		return h.validateRendering(ctx, oldApp)
	})
	return renderErrs, append(warnings, stored...)
}

// usesMissingDefinition reports a type in app whose definition does not exist: a component, trait,
// policy, workflow step or source type, resolved as admission resolves it (Form 3 crate references
// included). Built-in policy and workflow step types have no definition and are left out; a type
// that does not resolve at all is a different problem, reported by the rest of validation.
func (h *ValidatingHandler) usesMissingDefinition(ctx context.Context, app *v1beta1.Application) bool {
	defCtx := oamutil.SetNamespaceInCtx(ctx, app.Namespace)
	missing := func(typ string, capType types.CapType, def client.Object) bool {
		resolved, err := appfile.ResolveCrateType(defCtx, h.Client, typ, capType)
		if err != nil {
			return false
		}
		return errors.IsNotFound(oamutil.GetDefinition(defCtx, h.Client, def, baseDefinitionName(resolved)))
	}
	for _, comp := range app.Spec.Components {
		if missing(comp.Type, types.TypeComponentDefinition, &v1beta1.ComponentDefinition{}) {
			return true
		}
		for _, trait := range comp.Traits {
			if missing(trait.Type, types.TypeTrait, &v1beta1.TraitDefinition{}) {
				return true
			}
		}
	}
	for _, policy := range app.Spec.Policies {
		if !appfile.IsBuiltinPolicyType(policy.Type) && missing(policy.Type, types.TypePolicy, &v1beta1.PolicyDefinition{}) {
			return true
		}
	}
	for _, src := range app.Spec.Sources {
		if missing(src.Type, types.TypeSource, &v1beta1.SourceDefinition{}) {
			return true
		}
	}
	if app.Spec.Workflow != nil {
		stepMissing := func(typ string) bool {
			return !step.IsBuiltinWorkflowStepType(typ) && missing(typ, types.TypeWorkflowStep, &v1beta1.WorkflowStepDefinition{})
		}
		for _, s := range app.Spec.Workflow.Steps {
			if stepMissing(s.Type) {
				return true
			}
			for _, sub := range s.SubSteps {
				if stepMissing(sub.Type) {
					return true
				}
			}
		}
	}
	return false
}

// withoutStoredProblems returns errs less those the stored Application also has, and a warning
// for each of those, when the spec is unchanged; otherwise errs as they are. The stored
// Application is validated only when there is something to compare. Errors are compared by
// path, type and detail: some carry the whole Application as their value, metadata included.
func withoutStoredProblems(errs field.ErrorList, specUnchanged bool, validateStored func() field.ErrorList) (field.ErrorList, []string) {
	if len(errs) == 0 || !specUnchanged {
		return errs, nil
	}
	type problem struct{ path, kind, detail string }
	key := func(e *field.Error) problem { return problem{e.Field, string(e.Type), e.Detail} }
	had := map[problem]bool{}
	for _, e := range validateStored() {
		had[key(e)] = true
	}
	var refused field.ErrorList
	var warnings []string
	for _, e := range errs {
		if had[key(e)] {
			warnings = append(warnings, fmt.Sprintf("%s: %s (the stored Application already has this problem; fix it before changing the spec)", e.Field, e.Detail))
			continue
		}
		refused = append(refused, e)
	}
	return refused, warnings
}

// storedApplicationUID is the uid of the Application stored under app's name, empty for none. It
// reads live where it can: the cache may not yet hold an Application created moments before.
func (h *ValidatingHandler) storedApplicationUID(ctx context.Context, app *v1beta1.Application) (string, error) {
	var reader client.Reader = h.Client
	if h.APIReader != nil {
		reader = h.APIReader
	}
	stored := &v1beta1.Application{}
	if err := reader.Get(ctx, client.ObjectKeyFromObject(app), stored); err != nil {
		return "", client.IgnoreNotFound(err)
	}
	return string(stored.UID), nil
}

// ValidateEarlierTrackers refuses a new Application while ResourceTrackers of an earlier
// Application of its name and namespace remain, as a restore that included them leaves: the
// controller would refuse them on every reconcile. A tracker without the uid label is taken over
// by the next Application of the name, which is the remedy the refusal gives for a restore.
func (h *ValidatingHandler) ValidateEarlierTrackers(ctx context.Context, app *v1beta1.Application) field.ErrorList {
	rts := &v1beta1.ResourceTrackerList{}
	if err := h.Client.List(ctx, rts, client.MatchingLabels{oam.LabelAppName: app.Name, oam.LabelAppNamespace: app.Namespace}); err != nil {
		return field.ErrorList{field.InternalError(field.NewPath("metadata", "name"), fmt.Errorf("list ResourceTrackers: %w", err))}
	}
	var errs field.ErrorList
	stored, looked := "", false
	for _, rt := range rts.Items {
		uid := rt.Labels[oam.LabelAppUID]
		if uid == "" || uid == string(app.UID) {
			continue
		}
		// A create gets its uid before admission and is refused as AlreadyExists only after it,
		// so the trackers of an Application still stored under this name are not an earlier one's.
		if !looked {
			var err error
			if stored, err = h.storedApplicationUID(ctx, app); err != nil {
				return field.ErrorList{field.InternalError(field.NewPath("metadata", "name"), fmt.Errorf("get Application: %w", err))}
			}
			looked = true
		}
		if uid == stored {
			continue
		}
		deleting := ""
		if rt.DeletionTimestamp != nil {
			deleting = " It is being deleted, but only the Application that made it finishes that, and that Application is gone."
		}
		errs = append(errs, field.Forbidden(field.NewPath("metadata", "name"), fmt.Sprintf(
			"ResourceTracker %s of an earlier Application %s/%s (uid %s) still exists, as a restore that included ResourceTrackers leaves.%s %s. "+
				"Then apply the Application again.",
			rt.Name, app.Namespace, app.Name, uid, deleting, appkeeper.ForeignTrackerRemedy(rt.Name))))
	}
	return errs
}
