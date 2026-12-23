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

package appfile

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/pkg/errors"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	ktypes "k8s.io/apimachinery/pkg/types"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	"sigs.k8s.io/controller-runtime/pkg/client"

	wfTypesv1alpha1 "github.com/kubevela/pkg/apis/oam/v1alpha1"
	celengine "github.com/kubevela/pkg/cel"
	"github.com/kubevela/pkg/cel/template"
	monitorContext "github.com/kubevela/pkg/monitor/context"
	workflowv1alpha1 "github.com/kubevela/workflow/api/v1alpha1"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1alpha1"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/auth"
	"github.com/oam-dev/kubevela/pkg/component"
	"github.com/oam-dev/kubevela/pkg/cue/definition"
	"github.com/oam-dev/kubevela/pkg/definition/celexpr"
	"github.com/oam-dev/kubevela/pkg/definition/inherit"
	"github.com/oam-dev/kubevela/pkg/definition/propexpr"
	"github.com/oam-dev/kubevela/pkg/features"
	"github.com/oam-dev/kubevela/pkg/legacy"
	"github.com/oam-dev/kubevela/pkg/monitor/metrics"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/oam/util"
	policypkg "github.com/oam-dev/kubevela/pkg/policy"
	"github.com/oam-dev/kubevela/pkg/sources"
	"github.com/oam-dev/kubevela/pkg/utils"
	utilscommon "github.com/oam-dev/kubevela/pkg/utils/common"
	"github.com/oam-dev/kubevela/pkg/workflow/step"
)

// TemplateLoaderFn load template of a capability definition
type TemplateLoaderFn func(context.Context, client.Client, string, types.CapType, map[string]string) (*Template, error)

// LoadTemplate load template of a capability definition
func (fn TemplateLoaderFn) LoadTemplate(ctx context.Context, c client.Client, capName string, capType types.CapType, annotations map[string]string) (*Template, error) {
	return fn(ctx, c, capName, capType, annotations)
}

// Parser is an application parser
type Parser struct {
	client     client.Client
	tmplLoader TemplateLoaderFn
	// allowAbstract lets a component or trait name an abstract definition directly. Only a
	// definition test, which may be testing the base itself, sets it; an Application never may,
	// and its dry run shows what the controller would do.
	allowAbstract bool
}

// NewApplicationParser create appfile parser
func NewApplicationParser(cli client.Client) *Parser {
	return &Parser{
		client:     cli,
		tmplLoader: LoadTemplate,
	}
}

// NewDryRunApplicationParser create an appfile parser for DryRun
func NewDryRunApplicationParser(cli client.Client, defs []*unstructured.Unstructured) *Parser {
	return &Parser{
		client:     cli,
		tmplLoader: DryRunTemplateLoader(defs),
	}
}

// AllowAbstract lets p render an abstract definition named directly as a component or trait
// type, for a definition test of the base itself.
func (p *Parser) AllowAbstract() *Parser {
	p.allowAbstract = true
	return p
}

// GenerateAppFile generate appfile for the application to run, if the application is controlled by PublishVersion,
// the application revision will be used to create the appfile
func (p *Parser) GenerateAppFile(ctx context.Context, app *v1beta1.Application) (*Appfile, error) {
	if ctx, ok := ctx.(monitorContext.Context); ok {
		subCtx := ctx.Fork("generate-app-file", monitorContext.DurationMetric(func(v float64) {
			metrics.AppReconcileStageDurationHistogram.WithLabelValues("generate-appfile").Observe(v)
		}))
		defer subCtx.Commit("finish generate appFile")
	}
	if isLatest, appRev, err := p.isLatestPublishVersion(ctx, app); err != nil {
		return nil, err
	} else if isLatest {
		app.Spec = appRev.Spec.Application.Spec
		return p.GenerateAppFileFromRevisionAs(ctx, appRev, app)
	}
	return p.GenerateAppFileFromApp(ctx, app)
}

// GenerateAppFileFromApp converts an application to an Appfile
func (p *Parser) GenerateAppFileFromApp(ctx context.Context, app *v1beta1.Application) (*Appfile, error) {
	// Read from the spec alone, so it is judged before any definition is looked
	// up, and whatever the Application thinks of expressions: dependsOn and an
	// input naming another component's output are not expressions. Admission
	// reports this with a field path; this is the backstop for a cluster running
	// with the webhook disabled.
	if err := ValidateDependencyCycles(app.Spec); err != nil {
		return nil, err
	}

	for idx := range app.Spec.Policies {
		if app.Spec.Policies[idx].Name == "" {
			app.Spec.Policies[idx].Name = fmt.Sprintf("%s-auto-gen-%d", app.Spec.Policies[idx].Type, idx)
		}
	}

	appFile := newAppFile(app)
	appFile.KubeClient = p.client
	if err := p.parseSources(ctx, appFile); err != nil {
		return nil, errors.Wrap(err, "failed to parseSources")
	}
	if app.Status.LatestRevision != nil {
		appFile.AppRevisionName = app.Status.LatestRevision.Name
	}

	appFile.Context = renderContextOf(ctx)

	var err error
	if err = p.parseComponents(ctx, appFile); err != nil {
		return nil, errors.Wrap(err, "failed to parseComponents")
	}
	if err = p.parseWorkflowSteps(ctx, appFile); err != nil {
		return nil, errors.Wrap(err, "failed to parseWorkflowSteps")
	}
	if err = p.parsePolicies(ctx, appFile); err != nil {
		return nil, errors.Wrap(err, "failed to parsePolicies")
	}
	if err = p.parseReferredObjects(ctx, appFile); err != nil {
		return nil, errors.Wrap(err, "failed to parseReferredObjects")
	}
	if err = p.validateExpressionSurfaces(ctx, appFile); err != nil {
		return nil, err
	}

	return appFile, nil
}

func newAppFile(app *v1beta1.Application) *Appfile {
	file := &Appfile{
		Name:      app.Name,
		Namespace: app.Namespace,

		AppLabels:                      make(map[string]string),
		AppAnnotations:                 make(map[string]string),
		RelatedTraitDefinitions:        make(map[string]*v1beta1.TraitDefinition),
		RelatedComponentDefinitions:    make(map[string]*v1beta1.ComponentDefinition),
		RelatedWorkflowStepDefinitions: make(map[string]*v1beta1.WorkflowStepDefinition),
		RelatedSourceDefinitions:       make(map[string]*v1beta1.SourceDefinition),

		ExternalPolicies: make(map[string]*v1alpha1.Policy),
		Sources:          app.Spec.Sources,

		app: app,
	}
	for k, v := range app.Annotations {
		file.AppAnnotations[k] = v
	}
	for k, v := range app.Labels {
		file.AppLabels[k] = v
	}
	return file
}

// FlagPinnedRevisionOwner is --legacy-pinned-revision-owner: whether a pinned
// Application may still render from a revision the controller did not make
// for it.
const FlagPinnedRevisionOwner = "pinned-revision-owner"

// LegacyPinnedRevisionOwner is --legacy-pinned-revision-owner.
var LegacyPinnedRevisionOwner = legacy.Off

// isLatestPublishVersion checks if the latest application revision has the same publishVersion with the application,
// return true and the latest ApplicationRevision if they share the same publishVersion
func (p *Parser) isLatestPublishVersion(ctx context.Context, app *v1beta1.Application) (bool, *v1beta1.ApplicationRevision, error) {
	if !metav1.HasAnnotation(app.ObjectMeta, oam.AnnotationPublishVersion) {
		return false, nil, nil
	}
	if app.Status.LatestRevision == nil {
		return false, nil, nil
	}
	appRev := &v1beta1.ApplicationRevision{}
	if err := p.client.Get(ctx, ktypes.NamespacedName{Name: app.Status.LatestRevision.Name, Namespace: app.GetNamespace()}, appRev); err != nil {
		if kerrors.IsNotFound(err) {
			return false, nil, nil
		}
		return false, nil, errors.Wrapf(err, "failed to load latest application revision")
	}
	if err := appRev.Spec.DecodeError(); err != nil {
		return false, nil, errors.Wrapf(err, "latest application revision %s", appRev.Name)
	}
	if !metav1.HasAnnotation(appRev.ObjectMeta, oam.AnnotationPublishVersion) {
		return false, nil, nil
	}
	if app.GetAnnotations()[oam.AnnotationPublishVersion] != appRev.GetAnnotations()[oam.AnnotationPublishVersion] {
		return false, nil, nil
	}
	// The revision is picked by status.latestRevision, which the Application's users can
	// write. Render from it only when the controller created it for this Application:
	// controlled by core.oam.dev's Application with its UID and labelled with its name, as
	// FinalizeAndApplyAppRevision writes it. Otherwise, under --legacy-pinned-revision-owner=off,
	// fail rather than fall back to the live spec, which would quietly move a pinned Application on.
	if !controlledByApplication(appRev, app) || appRev.GetLabels()[oam.LabelAppName] != app.GetName() {
		detail := fmt.Sprintf("application revision %s was not created by the controller for Application %s/%s, so the pinned publishVersion %q cannot be rendered from it",
			appRev.Name, app.GetNamespace(), app.GetName(), app.GetAnnotations()[oam.AnnotationPublishVersion])
		if err := LegacyPinnedRevisionOwner.Check(ctx, nil, nil, FlagPinnedRevisionOwner, detail); err != nil {
			return false, nil, err
		}
	}
	return true, appRev, nil
}

// controlledByApplication reports whether rev's controller reference names app: its UID, the
// core.oam.dev group and the Application kind.
func controlledByApplication(rev *v1beta1.ApplicationRevision, app *v1beta1.Application) bool {
	c := metav1.GetControllerOf(rev)
	if c == nil || c.UID != app.GetUID() || c.Kind != v1beta1.ApplicationKind {
		return false
	}
	gv, err := schema.ParseGroupVersion(c.APIVersion)
	return err == nil && gv.Group == v1beta1.Group
}

// inheritLabelAndAnnotationFromAppRev is a compatible function, that we can't record metadata for application object in AppRev
func inheritLabelAndAnnotationFromAppRev(appRev *v1beta1.ApplicationRevision) {
	if len(appRev.Spec.Application.Annotations) > 0 || len(appRev.Spec.Application.Labels) > 0 {
		return
	}
	appRev.Spec.Application.SetNamespace(appRev.Namespace)
	if appRev.Spec.Application.GetName() == "" {
		appRev.Spec.Application.SetName(appRev.Labels[oam.LabelAppName])
	}
	labels := make(map[string]string)
	for k, v := range appRev.GetLabels() {
		if k == oam.LabelAppRevisionHash || k == oam.LabelAppName {
			continue
		}
		labels[k] = v
	}
	appRev.Spec.Application.SetLabels(labels)

	annotations := make(map[string]string)
	for k, v := range appRev.GetAnnotations() {
		annotations[k] = v
	}
	appRev.Spec.Application.SetAnnotations(annotations)
}

// renderContextOf is the context an Appfile's components render on: the
// caller's, so what it carries (a dry-run's marker, its deadline) reaches the
// render.
func renderContextOf(ctx context.Context) context.Context {
	if monCtx, ok := ctx.(monitorContext.Context); ok {
		return monCtx.GetContext()
	}
	return ctx
}

// GenerateAppFileFromRevision converts an application revision to an Appfile
func (p *Parser) GenerateAppFileFromRevision(ctx context.Context, appRev *v1beta1.ApplicationRevision) (*Appfile, error) {
	return p.generateAppFileFromRevision(ctx, appRev, nil)
}

// GenerateAppFileFromRevisionAs is GenerateAppFileFromRevision for an Application pinned to or
// held at appRev: the revision decides what runs, and, with AuthenticateApplication on, app, the
// live Application, who it runs as. The Application a revision holds keeps the identity
// annotations of the day the revision was made, and the signature of a key that may be gone since.
func (p *Parser) GenerateAppFileFromRevisionAs(ctx context.Context, appRev *v1beta1.ApplicationRevision, app *v1beta1.Application) (*Appfile, error) {
	return p.generateAppFileFromRevision(ctx, appRev, &app.ObjectMeta)
}

func (p *Parser) generateAppFileFromRevision(ctx context.Context, appRev *v1beta1.ApplicationRevision, runsAs *metav1.ObjectMeta) (*Appfile, error) {
	// Read as is, a revision whose compressed spec could not be decoded has no components and
	// would render as an Application that runs nothing.
	if err := appRev.Spec.DecodeError(); err != nil {
		return nil, errors.Wrapf(err, "application revision %s", appRev.Name)
	}
	// The revision's spec is what this path parses, so it is judged here as
	// GenerateAppFileFromApp judges a live one: a pinned Application takes this
	// path on every reconcile and would otherwise reach the workflow and wait
	// for ever.
	if err := ValidateDependencyCycles(appRev.Spec.Application.Spec); err != nil {
		return nil, err
	}

	inheritLabelAndAnnotationFromAppRev(appRev)

	appfile := newAppFile(appRev.Spec.Application.DeepCopy())
	if runsAs != nil && utilfeature.DefaultMutableFeatureGate.Enabled(features.AuthenticateApplication) {
		auth.CarryIdentity(runsAs, &appfile.app.ObjectMeta)
	}
	appfile.KubeClient = p.client
	appfile.Context = renderContextOf(ctx)
	appfile.AppRevision = appRev
	appfile.AppRevisionName = appRev.Name
	appfile.AppRevisionHash = appRev.Labels[oam.LabelAppRevisionHash]
	appfile.ExternalPolicies = make(map[string]*v1alpha1.Policy)
	for key, po := range appRev.Spec.Policies {
		appfile.ExternalPolicies[key] = po.DeepCopy()
	}
	appfile.ExternalWorkflow = appRev.Spec.Workflow

	if err := p.parseComponentsFromRevision(appfile); err != nil {
		return nil, errors.Wrap(err, "failed to parseComponentsFromRevision")
	}
	if err := p.parseWorkflowStepsFromRevision(ctx, appfile); err != nil {
		return nil, errors.Wrap(err, "failed to parseWorkflowStepsFromRevision")
	}
	if err := p.parsePoliciesFromRevision(ctx, appfile); err != nil {
		return nil, errors.Wrap(err, "failed to parsePolicies")
	}
	if err := p.parseSourcesFromRevision(appfile); err != nil {
		return nil, errors.Wrap(err, "failed to parseSourcesFromRevision")
	}
	if err := p.parseReferredObjectsFromRevision(ctx, appfile); err != nil {
		return nil, errors.Wrap(err, "failed to parseReferredObjects")
	}

	// add compatible code for upgrading to v1.3 as the workflow steps were not recorded before v1.2
	if len(appfile.RelatedWorkflowStepDefinitions) == 0 && len(appfile.WorkflowSteps) > 0 {
		if err := p.parseWorkflowStepsForLegacyRevision(ctx, appfile); err != nil {
			return nil, errors.Wrap(err, "failed to parseWorkflowStepsForLegacyRevision")
		}
	}

	return appfile, nil
}

// parseWorkflowStepsForLegacyRevision compatible for upgrading to v1.3 as the workflow steps were not recorded before v1.2
func (p *Parser) parseWorkflowStepsForLegacyRevision(ctx context.Context, af *Appfile) error {
	for _, workflowStep := range af.WorkflowSteps {
		if step.IsBuiltinWorkflowStepType(workflowStep.Type) {
			continue
		}
		if _, found := af.RelatedWorkflowStepDefinitions[workflowStep.Type]; found {
			continue
		}
		def, err := p.getWorkflowStepDefinition(ctx, workflowStep.Type, af.app.Annotations)
		if err != nil {
			return err
		}
		af.RelatedWorkflowStepDefinitions[workflowStep.Type] = def
	}

	af.AppRevision.Spec.WorkflowStepDefinitions = make(map[string]*v1beta1.WorkflowStepDefinition)
	for name, def := range af.RelatedWorkflowStepDefinitions {
		af.AppRevision.Spec.WorkflowStepDefinitions[name] = def
	}
	return nil
}

func (p *Parser) parseReferredObjectsFromRevision(ctx context.Context, af *Appfile) error {
	if ReadsReferredObjectsLive(af.app) {
		af.ReferredObjects = nil
		return p.parseReferredObjects(ctx, af)
	}
	af.ReferredObjects = []*unstructured.Unstructured{}
	for _, obj := range af.AppRevision.Spec.ReferredObjects {
		un := &unstructured.Unstructured{}
		if err := json.Unmarshal(obj.Raw, un); err != nil {
			return errors.Errorf("failed to unmarshal referred objects %s", obj.Raw)
		}
		af.ReferredObjects = append(af.ReferredObjects, un)
	}
	return nil
}

func (p *Parser) parseReferredObjects(ctx context.Context, af *Appfile) error {
	ctx = auth.ContextWithUserInfo(ctx, af.app)
	// The Application's URLs share one budget, and each is fetched once however often it is named:
	// the number of components and URLs is not bounded, so neither would their cost be.
	budget := utilscommon.NewRefObjectsBudget()
	fetched := map[string][]*unstructured.Unstructured{}
	for _, comp := range af.Components {
		if comp.Type != v1alpha1.RefObjectsComponentType {
			continue
		}
		spec := &v1alpha1.RefObjectsComponentSpec{}
		if err := utils.StrictUnmarshal(comp.Properties.Raw, spec); err != nil {
			return errors.Wrapf(err, "invalid properties for ref-objects in component %s", comp.Name)
		}
		for _, selector := range spec.Objects {
			objs, err := component.SelectRefObjectsForDispatch(ctx, p.client, af.app.GetNamespace(), comp.Name, selector)
			if err != nil {
				return err
			}
			af.ReferredObjects = component.AppendUnstructuredObjects(af.ReferredObjects, objs...)
		}
		if utilfeature.DefaultMutableFeatureGate.Enabled(features.DisableReferObjectsFromURL) && len(spec.URLs) > 0 {
			return fmt.Errorf("referring objects from url is disabled")
		}
		for _, url := range spec.URLs {
			objs, ok := fetched[url]
			if !ok {
				var err error
				objs, err = utilscommon.HTTPGetKubernetesObjectsWithBudget(ctx, url, budget)
				if err != nil {
					return fmt.Errorf("failed to load Kubernetes objects from url %s: %w", url, err)
				}
				for _, obj := range objs {
					util.AddAnnotations(obj, map[string]string{oam.AnnotationResourceURL: url})
				}
				fetched[url] = objs
			}
			af.ReferredObjects = component.AppendUnstructuredObjects(af.ReferredObjects, objs...)
		}
	}
	sort.Slice(af.ReferredObjects, func(i, j int) bool {
		a, b := af.ReferredObjects[i], af.ReferredObjects[j]
		keyA := a.GroupVersionKind().String() + "|" + client.ObjectKeyFromObject(a).String()
		keyB := b.GroupVersionKind().String() + "|" + client.ObjectKeyFromObject(b).String()
		return keyA < keyB
	})
	return nil
}

func (p *Parser) parsePoliciesFromRevision(ctx context.Context, af *Appfile) (err error) {
	expressionsEnabled := sources.ExpressionsEnabledFor(af.app.GetAnnotations())
	af.Policies, err = step.LoadExternalPoliciesForWorkflow(
		ctx, af.PolicyClient(p.client), af.app.GetNamespace(), af.WorkflowSteps, af.app.Spec.Policies, expressionsEnabled)
	if err != nil {
		return err
	}
	if expressionsEnabled {
		if err := p.resolvePolicyExpressions(ctx, af); err != nil {
			return err
		}
	}
	for _, policy := range af.Policies {
		if af.AppRevision != nil && af.AppRevision.Spec.PolicyDefinitions != nil {
			if policyDef, ok := revisionPolicyDefinition(af.AppRevision, policy.Type); ok {
				// Skip non-default policies - processed elsewhere
				if policyDef.Spec.Scope != v1beta1.DefaultScope {
					continue
				}
			}
		}
		if policy.Properties == nil && policy.Type != v1alpha1.DebugPolicyType {
			return fmt.Errorf("policy %s named %s must not have empty properties", policy.Type, policy.Name)
		}
		switch policy.Type {
		case v1alpha1.GarbageCollectPolicyType:
		case v1alpha1.ApplyOncePolicyType:
		case v1alpha1.SharedResourcePolicyType:
		case v1alpha1.TakeOverPolicyType:
		case v1alpha1.ReadOnlyPolicyType:
		case v1alpha1.ResourceUpdatePolicyType:
		case v1alpha1.EnvBindingPolicyType:
		case v1alpha1.TopologyPolicyType:
		case v1alpha1.ReplicationPolicyType:
		case v1alpha1.OverridePolicyType:
		case v1alpha1.DebugPolicyType:
			af.Debug = true
		default:
			w, err := p.makeComponentFromRevision(policy.Name, policy.Type, types.TypePolicy, policy.Properties, af.AppRevision)
			if err != nil {
				return err
			}
			af.ParsedPolicies = append(af.ParsedPolicies, w)
		}
	}
	return nil
}

func (p *Parser) parsePolicies(ctx context.Context, af *Appfile) (err error) {
	expressionsEnabled := sources.ExpressionsEnabledFor(af.app.GetAnnotations())
	af.Policies, err = step.LoadExternalPoliciesForWorkflow(
		ctx, af.PolicyClient(p.client), af.app.GetNamespace(), af.WorkflowSteps, af.app.Spec.Policies, expressionsEnabled)
	if err != nil {
		return err
	}
	if expressionsEnabled {
		if err := p.resolvePolicyExpressions(ctx, af); err != nil {
			return err
		}
	}
	for _, policy := range af.Policies {
		// Application-scoped policies are already processed in ApplyApplicationScopeTransforms()
		if p.isApplicationScopedPolicy(ctx, policy.Type, af.app.Annotations) {
			continue
		}
		if policy.Properties == nil && policy.Type != v1alpha1.DebugPolicyType {
			return fmt.Errorf("policy %s named %s must not have empty properties", policy.Type, policy.Name)
		}
		switch policy.Type {
		case v1alpha1.GarbageCollectPolicyType:
		case v1alpha1.ApplyOncePolicyType:
		case v1alpha1.SharedResourcePolicyType:
		case v1alpha1.TakeOverPolicyType:
		case v1alpha1.ReadOnlyPolicyType:
		case v1alpha1.ResourceUpdatePolicyType:
		case v1alpha1.EnvBindingPolicyType:
		case v1alpha1.TopologyPolicyType:
		case v1alpha1.ReplicationPolicyType:
		case v1alpha1.DebugPolicyType:
			af.Debug = true
		case v1alpha1.OverridePolicyType:
			compDefs, traitDefs, err := policypkg.ParseOverridePolicyRelatedDefinitions(ctx, p.client, GetTypeDefinition, policy, af.app.Annotations)
			if err != nil {
				return err
			}
			for _, def := range compDefs {
				af.RelatedComponentDefinitions[def.Name] = def
			}
			for _, def := range traitDefs {
				af.RelatedTraitDefinitions[def.Name] = def
			}
		default:
			w, err := p.makeComponent(ctx, policy.Name, policy.Type, types.TypePolicy, policy.Properties, af.app.Annotations)
			if err != nil {
				return err
			}
			af.ParsedPolicies = append(af.ParsedPolicies, w)
		}
	}
	return nil
}

// isApplicationScopedPolicy checks if a policy has a non-default Scope.
// Policies with non-default scopes (e.g. "Application") are handled in specialized
// pipelines before parsing and should not be added to ParsedPolicies.
// Returns true if the policy has ANY non-default scope (Scope != DefaultScope).
func (p *Parser) isApplicationScopedPolicy(ctx context.Context, policyType string, annotations map[string]string) bool {
	policyDef := &v1beta1.PolicyDefinition{}

	err := GetTypeDefinition(ctx, p.client, policyDef, policyType, types.TypePolicy, annotations)
	if err != nil {
		// If not found or error, assume DefaultScope (safe default - include the policy)
		return false
	}

	return policyDef.Spec.Scope != v1beta1.DefaultScope
}

func (p *Parser) loadWorkflowToAppfile(ctx context.Context, af *Appfile) error {
	var err error
	// parse workflow steps
	af.WorkflowMode = &wfTypesv1alpha1.WorkflowExecuteMode{
		Steps:    workflowv1alpha1.WorkflowModeDAG,
		SubSteps: workflowv1alpha1.WorkflowModeDAG,
	}
	if wfSpec := af.app.Spec.Workflow; wfSpec != nil {
		app := af.app
		mode := wfSpec.Mode
		if wfSpec.Ref != "" && mode == nil {
			wf, err := step.GetRefWorkflow(ctx, af.WorkflowClient(p.client), af.app.Namespace, app.Spec.Workflow.Ref)
			if err != nil {
				return err
			}
			mode = wf.Mode
		}
		af.WorkflowSteps = wfSpec.Steps
		af.WorkflowMode.Steps = workflowv1alpha1.WorkflowModeStep
		if mode != nil {
			if mode.Steps != "" {
				af.WorkflowMode.Steps = mode.Steps
			}
			if mode.SubSteps != "" {
				af.WorkflowMode.SubSteps = mode.SubSteps
			}
		}
	}
	af.WorkflowSteps, err = step.NewChainWorkflowStepGenerator(
		&step.RefWorkflowStepGenerator{Client: af.WorkflowClient(p.client), Context: ctx},
		&step.DeployWorkflowStepGenerator{},
		&step.Deploy2EnvWorkflowStepGenerator{},
		&step.ApplyComponentWorkflowStepGenerator{},
	).Generate(af.app, af.WorkflowSteps)
	return err
}

func (p *Parser) parseWorkflowStepsFromRevision(ctx context.Context, af *Appfile) error {
	if err := p.loadWorkflowToAppfile(ctx, af); err != nil {
		return err
	}
	// Definitions are already in AppRevision
	for k, v := range af.AppRevision.Spec.WorkflowStepDefinitions {
		af.RelatedWorkflowStepDefinitions[k] = v.DeepCopy()
	}
	return nil
}

func (p *Parser) parseSources(ctx context.Context, af *Appfile) error {
	for _, source := range af.Sources {
		if source.Type == "" {
			continue
		}
		if _, found := af.RelatedSourceDefinitions[source.Type]; found {
			continue
		}
		def := &v1beta1.SourceDefinition{}
		if err := GetTypeDefinition(ctx, p.client, def, source.Type, types.TypeSource, af.app.Annotations); err != nil {
			return errors.Wrapf(err, "failed to get source definition %s", source.Type)
		}
		sd := def.DeepCopy()
		sd.Status = v1beta1.SourceDefinitionStatus{}
		af.RelatedSourceDefinitions[source.Type] = sd
	}
	return nil
}

//nolint:unparam // matches the other parse* stages, which the caller invokes uniformly
func (p *Parser) parseSourcesFromRevision(af *Appfile) error {
	if af.AppRevision == nil || af.AppRevision.Spec.SourceDefinitions == nil {
		return nil
	}
	for k, v := range af.AppRevision.Spec.SourceDefinitions {
		af.RelatedSourceDefinitions[k] = v.DeepCopy()
	}
	return nil
}

func (p *Parser) parseWorkflowSteps(ctx context.Context, af *Appfile) error {
	if err := p.loadWorkflowToAppfile(ctx, af); err != nil {
		return err
	}
	for _, workflowStep := range af.WorkflowSteps {
		err := p.fetchAndSetWorkflowStepDefinition(ctx, af, workflowStep.Type)
		if err != nil {
			return err
		}

		if workflowStep.SubSteps != nil {
			for _, workflowSubStep := range workflowStep.SubSteps {
				err := p.fetchAndSetWorkflowStepDefinition(ctx, af, workflowSubStep.Type)
				if err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func (p *Parser) fetchAndSetWorkflowStepDefinition(ctx context.Context, af *Appfile, workflowStepType string) error {
	if step.IsBuiltinWorkflowStepType(workflowStepType) {
		return nil
	}
	if _, found := af.RelatedWorkflowStepDefinitions[workflowStepType]; found {
		return nil
	}
	def, err := p.getWorkflowStepDefinition(ctx, workflowStepType, af.AppAnnotations)
	if err != nil {
		return err
	}
	af.RelatedWorkflowStepDefinitions[workflowStepType] = def
	return nil
}

// getWorkflowStepDefinition reads the step definition a step type names,
// resolving a crate reference as LoadTemplate does for other definitions.
func (p *Parser) getWorkflowStepDefinition(ctx context.Context, stepType string, annotations map[string]string) (*v1beta1.WorkflowStepDefinition, error) {
	def := &v1beta1.WorkflowStepDefinition{}
	if err := GetTypeDefinition(ctx, p.client, def, stepType, types.TypeWorkflowStep, annotations); err != nil {
		return nil, errors.Wrapf(err, "failed to get workflow step definition %s", stepType)
	}
	return def, nil
}

func (p *Parser) makeComponent(ctx context.Context, name, typ string, capType types.CapType, props *runtime.RawExtension, annotations map[string]string) (*Component, error) {
	templ, err := p.tmplLoader.LoadTemplate(ctx, p.client, typ, capType, annotations)
	if err != nil {
		return nil, errors.WithMessagef(err, "fetch component/policy type of %s", name)
	}
	return p.convertTemplate2Component(name, typ, capType, props, templ)
}

func (p *Parser) makeComponentFromRevision(name, typ string, capType types.CapType, props *runtime.RawExtension, appRev *v1beta1.ApplicationRevision) (*Component, error) {
	templ, err := LoadTemplateFromRevision(typ, capType, appRev, p.client.RESTMapper())
	if err != nil {
		return nil, errors.WithMessagef(err, "fetch component/policy type of %s from revision", name)
	}

	return p.convertTemplate2Component(name, typ, capType, props, templ)
}

func (p *Parser) convertTemplate2Component(name, typ string, capType types.CapType, props *runtime.RawExtension, templ *Template) (*Component, error) {
	if cd := templ.ComponentDefinition; cd != nil && cd.Spec.Abstract && !p.allowAbstract {
		return nil, abstractTypeError(typ, "component")
	}
	settings, err := util.RawExtension2Map(props)
	if err != nil {
		return nil, errors.WithMessagef(err, "fail to parse settings for %s", name)
	}
	var version string
	switch {
	case templ.ComponentDefinition != nil:
		version = templ.ComponentDefinition.Spec.Version
	case templ.PolicyDefinition != nil:
		version = templ.PolicyDefinition.Spec.Version
	}
	cpType, err := util.RenderedTypeName(typ, version)
	if err != nil {
		cpType = typ
	}
	return &Component{
		Traits:             []*Trait{},
		Name:               name,
		Type:               cpType,
		Reference:          typ,
		CapabilityCategory: templ.CapabilityCategory,
		FullTemplate:       templ,
		Params:             settings,
		engine:             newEngineFor(capType, name, cpType, templ.Ancestors...),
	}, nil
}

// parseComponents resolve an Application Components and Traits to generate Component
func (p *Parser) parseComponents(ctx context.Context, af *Appfile) error {
	var comps []*Component
	for _, c := range af.app.Spec.Components {
		// An admission request is cancelled once the API server stops waiting for it.
		if err := ctx.Err(); err != nil {
			return err
		}
		comp, err := p.parseComponent(ctx, c, af.app.Annotations)
		if err != nil {
			return err
		}
		comps = append(comps, comp)
	}

	af.ParsedComponents = comps
	af.Components = af.app.Spec.Components
	af.Dependencies = sources.Dependencies(af.Components, af.AppAnnotations)
	setComponentDefinitions(af, comps)

	return nil
}

func setComponentDefinitions(af *Appfile, comps []*Component) {
	for _, comp := range comps {
		if comp == nil {
			continue
		}
		if comp.FullTemplate.ComponentDefinition != nil {
			cd := comp.FullTemplate.ComponentDefinition.DeepCopy()
			cd.Status = v1beta1.ComponentDefinitionStatus{}
			af.RelatedComponentDefinitions[comp.FullTemplate.ComponentDefinition.Name] = cd
			// Every revision of a definition carries the definition's name, so
			// components pinning different revisions of it each need an entry of
			// their own, under the reference a replay looks up.
			if strings.Contains(comp.Reference, "@") {
				af.RelatedComponentDefinitions[comp.Reference] = cd.DeepCopy()
			}
		}
		// Whatever the component extended goes in beside it. A render that went
		// through a chain is only reproducible from the revision if every level it
		// went through was written down, and this is the map the revision is built
		// from. The key is the name the extending definition wrote, so a pinned
		// `webservice@v3` and a sibling on plain `webservice` each keep their own.
		for name, ancestor := range comp.FullTemplate.AncestorComponentDefinitions {
			af.RelatedComponentDefinitions[name] = ancestor.DeepCopy()
		}
		for _, t := range comp.Traits {
			if t == nil {
				continue
			}
			if t.FullTemplate.TraitDefinition != nil {
				td := t.FullTemplate.TraitDefinition.DeepCopy()
				td.Status = v1beta1.TraitDefinitionStatus{}
				af.RelatedTraitDefinitions[t.FullTemplate.TraitDefinition.Name] = td
				if strings.Contains(t.Reference, "@") {
					af.RelatedTraitDefinitions[t.Reference] = td.DeepCopy()
				}
			}
			for name, ancestor := range t.FullTemplate.AncestorTraitDefinitions {
				af.RelatedTraitDefinitions[name] = ancestor.DeepCopy()
			}
		}
	}
}

// setComponentDefinitionsFromRevision can set related definitions directly from app revision
func setComponentDefinitionsFromRevision(af *Appfile) {
	for k, v := range af.AppRevision.Spec.ComponentDefinitions {
		af.RelatedComponentDefinitions[k] = v.DeepCopy()
	}
	for k, v := range af.AppRevision.Spec.TraitDefinitions {
		af.RelatedTraitDefinitions[k] = v.DeepCopy()
	}
}

// parseComponent resolve an ApplicationComponent and generate a Component
// containing ALL information required by an Appfile.
func (p *Parser) parseComponent(ctx context.Context, comp common.ApplicationComponent, annotations map[string]string) (*Component, error) {
	workload, err := p.makeComponent(ctx, comp.Name, comp.Type, types.TypeComponentDefinition, comp.Properties, annotations)
	if err != nil {
		return nil, err
	}

	if err = p.parseTraits(ctx, workload, comp, annotations); err != nil {
		return nil, err
	}
	return workload, nil
}

func (p *Parser) parseTraits(ctx context.Context, workload *Component, comp common.ApplicationComponent, annotations map[string]string) error {
	for _, traitValue := range comp.Traits {
		properties, err := util.RawExtension2Map(traitValue.Properties)
		if err != nil {
			return errors.Errorf("fail to parse properties of %s for %s", traitValue.Type, comp.Name)
		}
		trait, err := p.parseTrait(ctx, traitValue.Type, properties, annotations)
		if err != nil {
			return errors.WithMessagef(err, "component(%s) parse trait(%s)", comp.Name, traitValue.Type)
		}

		workload.Traits = append(workload.Traits, trait)
	}
	return nil
}

func (p *Parser) parseComponentsFromRevision(af *Appfile) error {
	var comps []*Component
	for _, c := range af.app.Spec.Components {
		comp, err := p.ParseComponentFromRevision(c, af.AppRevision)
		if err != nil {
			return err
		}
		comps = append(comps, comp)
	}
	af.ParsedComponents = comps
	af.Components = af.app.Spec.Components
	af.Dependencies = sources.Dependencies(af.Components, af.AppAnnotations)
	// Definitions are already in AppRevision
	setComponentDefinitionsFromRevision(af)
	return nil
}

// ParseComponentFromRevision resolve an ApplicationComponent and generate a Component
// containing ALL information required by an Appfile from app revision.
func (p *Parser) ParseComponentFromRevision(comp common.ApplicationComponent, appRev *v1beta1.ApplicationRevision) (*Component, error) {
	workload, err := p.makeComponentFromRevision(comp.Name, comp.Type, types.TypeComponentDefinition, comp.Properties, appRev)
	if err != nil {
		return nil, err
	}

	if err = p.parseTraitsFromRevision(comp, appRev, workload); err != nil {
		return nil, err
	}

	return workload, nil
}

func (p *Parser) parseTraitsFromRevision(comp common.ApplicationComponent, appRev *v1beta1.ApplicationRevision, workload *Component) error {
	for _, traitValue := range comp.Traits {
		properties, err := util.RawExtension2Map(traitValue.Properties)
		if err != nil {
			return errors.Errorf("fail to parse properties of %s for %s", traitValue.Type, comp.Name)
		}
		trait, err := p.parseTraitFromRevision(traitValue.Type, properties, appRev)
		if err != nil {
			return errors.WithMessagef(err, "component(%s) parse trait(%s)", comp.Name, traitValue.Type)
		}

		workload.Traits = append(workload.Traits, trait)
	}
	return nil
}

// ParseComponentFromRevisionAndClient resolve an ApplicationComponent and generate a Component
// containing ALL information required by an Appfile from app revision, and will fall back to
// load external definitions if not found
func (p *Parser) ParseComponentFromRevisionAndClient(ctx context.Context, c common.ApplicationComponent, appRev *v1beta1.ApplicationRevision) (*Component, error) {
	comp, err := p.makeComponentFromRevision(c.Name, c.Type, types.TypeComponentDefinition, c.Properties, appRev)
	if IsNotFoundInAppRevision(err) {
		comp, err = p.makeComponent(ctx, c.Name, c.Type, types.TypeComponentDefinition, c.Properties, appRev.Annotations)
	}
	if err != nil {
		return nil, err
	}

	for _, traitValue := range c.Traits {
		properties, err := util.RawExtension2Map(traitValue.Properties)
		if err != nil {
			return nil, errors.Errorf("fail to parse properties of %s for %s", traitValue.Type, c.Name)
		}
		trait, err := p.parseTraitFromRevision(traitValue.Type, properties, appRev)
		if IsNotFoundInAppRevision(err) {
			trait, err = p.parseTrait(ctx, traitValue.Type, properties, appRev.Annotations)
		}
		if err != nil {
			return nil, errors.WithMessagef(err, "component(%s) parse trait(%s)", c.Name, traitValue.Type)
		}

		comp.Traits = append(comp.Traits, trait)
	}

	return comp, nil
}

func (p *Parser) parseTrait(ctx context.Context, name string, properties map[string]interface{}, annotations map[string]string) (*Trait, error) {
	templ, err := p.tmplLoader.LoadTemplate(ctx, p.client, name, types.TypeTrait, annotations)
	if kerrors.IsNotFound(err) {
		return nil, errors.Errorf("trait definition of %s not found", name)
	}
	if err != nil {
		return nil, err
	}
	return p.convertTemplate2Trait(name, properties, templ)
}

func (p *Parser) parseTraitFromRevision(name string, properties map[string]interface{}, appRev *v1beta1.ApplicationRevision) (*Trait, error) {
	templ, err := LoadTemplateFromRevision(name, types.TypeTrait, appRev, p.client.RESTMapper())
	if err != nil {
		return nil, err
	}
	return p.convertTemplate2Trait(name, properties, templ)
}

func (p *Parser) convertTemplate2Trait(name string, properties map[string]interface{}, templ *Template) (*Trait, error) {
	if td := templ.TraitDefinition; td != nil && td.Spec.Abstract && !p.allowAbstract {
		return nil, abstractTypeError(name, "trait")
	}
	var version string
	if td := templ.TraitDefinition; td != nil {
		version = td.Spec.Version
	}
	traitName, err := util.RenderedTypeName(name, version)
	if err != nil {
		traitName = name
	}
	typeLabel := traitTypeLabel(traitName, templ)
	return &Trait{
		Name:               traitName,
		TypeLabel:          typeLabel,
		Reference:          name,
		CapabilityCategory: templ.CapabilityCategory,
		Params:             properties,
		Template:           templ.TemplateStr,
		CustomStatusFormat: templ.CustomStatus,
		FullTemplate:       templ,
		engine:             definition.NewTraitAbstractEngineWithTypeLabel(traitName, typeLabel, templ.Ancestors...),
	}, nil
}

// abstractTypeError refuses an abstract definition named as a component or trait type. Admission
// refuses it too; this is for one that got past it, through a policy or from before the
// definition was marked. An abstract definition is still used as what a named type extends.
func abstractTypeError(typ, kind string) error {
	return errors.Errorf("%s %s is abstract and cannot be used directly; name a %s that extends it", kind, typ, kind)
}

// traitTypeLabel returns the trait.oam.dev/type value for a trait's outputs.
// A crate trait, and a trait resolved to the definition replacing its type,
// is labelled with its installed name whichever form it was referenced by, so
// that the label is valid and matches the key the revision stores the
// definition under. Every other trait keeps its name, so legacy and
// revisioned traits ("scaler", "scaler-v1") are labelled as before.
func traitTypeLabel(traitName string, templ *Template) string {
	if templ == nil || templ.TraitDefinition == nil || templ.TraitDefinition.Name == "" {
		return traitName
	}
	if templ.TraitDefinition.Labels[types.LabelDefinitionCrate] == "" && templ.ReplacedBy == "" {
		return traitName
	}
	return templ.TraitDefinition.Name
}

// ValidateComponentNames validate all component names whether repeat in app
func (p *Parser) ValidateComponentNames(app *v1beta1.Application) (int, error) {
	compNames := map[string]struct{}{}
	for idx, comp := range app.Spec.Components {
		if _, found := compNames[comp.Name]; found {
			return idx, fmt.Errorf("duplicated component name %s", comp.Name)
		}
		compNames[comp.Name] = struct{}{}
	}
	return 0, nil
}

// validateExpressionSurfaces rejects an expression that reads a `source` on a
// surface where no source can be resolved, or a `component` read the workflow
// cannot honour.
//
// The admission webhook performs the same check and reports richer field paths,
// but admission can be disabled (--use-webhook=false). Unlike the other source
// checks, skipping this one fails silently rather than loudly: the read never
// reaches a resolver, so the expression's own text survives into the consumer
// instead of erroring. This is the backstop for that.
//
// The rule itself lives in pkg/cue/definition, next to the resolver that
// implements it, so the two enforcement points cannot drift apart.
func (p *Parser) validateExpressionSurfaces(ctx context.Context, af *Appfile) error {
	// Without the opt-in, $( ) is ordinary text, a shell command say, and there
	// is no expression to check: the same decision admission and the render make.
	if af.app == nil || !sources.ExpressionsEnabledFor(af.app.GetAnnotations()) {
		return nil
	}
	check := func(raw *runtime.RawExtension, surface, name string) error {
		if raw == nil || len(raw.Raw) == 0 {
			return nil
		}
		var decoded interface{}
		if err := json.Unmarshal(raw.Raw, &decoded); err != nil {
			// Malformed properties are reported by the consumer's own parsing.
			//nolint:nilerr // reported elsewhere, deliberately not twice
			return nil
		}
		if !template.HasExpression(decoded) {
			return nil
		}
		plan, err := celexpr.Vela.Plan(decoded)
		if err != nil {
			return fmt.Errorf("%s %q: %w", surface, name, celexpr.ExplainFaults(err))
		}
		// Reading any root the surface does not offer is refused.
		if faults := plan.Check(sources.RootsFor(surface), nil); len(faults) > 0 {
			return fmt.Errorf("%s %q: %w", surface, name, celengine.CheckErrors(faults))
		}
		return nil
	}

	// A placeholder dry-run validates reads against the whole Application before
	// rendering it one step's slice at a time.
	if !sources.ComponentPlaceholders(af.Context) {
		if err := ValidateComponentReads(af.app.Spec); err != nil {
			return err
		}
	}

	for _, policy := range af.Policies {
		if err := check(policy.Properties, PolicySurface(policy.Type, p.policyAppScoped(ctx, af, policy.Type)), policy.Name); err != nil {
			return err
		}
	}
	for _, step := range af.WorkflowSteps {
		if err := check(step.Properties, sources.SurfaceWorkflowStep, step.Name); err != nil {
			return err
		}
		for _, sub := range step.SubSteps {
			if err := check(sub.Properties, sources.SurfaceWorkflowStep, sub.Name); err != nil {
				return err
			}
		}
	}
	return nil
}

// resolvePolicyExpressions substitutes $(context...) expressions in policy
// properties, once, where every consumer of af.Policies will see the result.
//
// Admission permits `context` expressions in any policy's properties, but only
// Application-scoped policies were substituting them. Everywhere else the
// literal survived into the consumer: a topology policy written
//
//	namespace: '$(context.namespace)'
//
// was accepted at apply and then failed at deploy with
// `namespaces "$(context.namespace)" not found` - the expression used verbatim
// as a name. Resolving here closes that gap, because af.Policies is what the
// deploy provider, the placement lookup and override configuration all read.
//
// `source` stays unavailable, matching what admission allows. Policy properties
// are consumed outside any component render, so there is no resolver to reach a
// source through; permitting context alone is what the surface can actually
// honour.
//
// The context is PolicyContext, not ScopedPolicyContext: this pass runs while the
// appfile is built, so it has no cluster and no policy revision metadata. The
// wider schema would declare fields it cannot supply, and a read of one would
// pass admission and fail here as an undefined field.
// evalWhatIsKnown substitutes the leaves this pass can answer and leaves the
// rest as the author wrote them.
//
// An Application-scoped policy's surface advertises fields only its own render
// produces - the policyRevision trio, and custom. Failing on those would turn an
// expression the surface promises into a reconciliation error, and substituting
// them is not possible from here. Leaving them alone hands them to
// substituteScopedPolicyExpressions, which has the render's context.
func evalWhatIsKnown(node interface{}, values map[string]interface{}) (interface{}, error) {
	return template.Map(node, "", func(_, raw string) (interface{}, error) {
		parsed, perr := template.Parse(raw)
		if perr != nil || !parsed.HasExpr() {
			//nolint:nilerr // an unparseable value is reported by the policy's own parsing
			return raw, nil
		}
		for _, fragment := range parsed.Fragments {
			if !fragment.IsExpr() {
				continue
			}
			refs, rerr := celexpr.Vela.PropertyReferences(fragment.Expr)
			if rerr != nil {
				//nolint:nilerr // reported by admission, with a better message
				return raw, nil
			}
			for _, ref := range refs {
				if propexpr.IsSource(ref) || len(ref.Path) == 0 {
					continue
				}
				if _, known := values[ref.Path[0]]; !known {
					return raw, nil
				}
			}
		}
		return celexpr.Vela.EvalProperty(celexpr.Vela.DynEnv(), raw, map[string]interface{}{
			"context": values,
			"source":  map[string]interface{}{},
		})
	})
}

// controlPlaneClusterVersion is what context.clusterVersion reads for a policy
// that targets no cluster of its own.
func controlPlaneClusterVersion() map[string]interface{} {
	cv := types.ControlPlaneClusterVersion
	minor, _ := strconv.ParseInt(strings.TrimRight(strings.TrimSpace(cv.Minor), ".+-/?!"), 10, 64)
	return map[string]interface{}{
		"major":      cv.Major,
		"gitVersion": cv.GitVersion,
		"platform":   cv.Platform,
		"minor":      minor,
	}
}

func (p *Parser) resolvePolicyExpressions(ctx context.Context, af *Appfile) error {
	// Exactly what PolicyContext declares. The registry is what admission types
	// these expressions against, so supplying less would accept a read here and
	// fail it at render.
	revisionNum, _ := util.ExtractRevisionNum(af.AppRevisionName, "-")
	base := map[string]interface{}{
		"appName":        af.Name,
		"namespace":      af.Namespace,
		"appRevision":    af.AppRevisionName,
		"appRevisionNum": revisionNum,
	}
	if af.app != nil {
		base["appLabels"] = nonNilStrings(af.app.GetLabels())
		base["appAnnotations"] = nonNilStrings(af.app.GetAnnotations())
	}

	for i := range af.Policies {
		// A policy that renders through the workload engine substitutes its own
		// expressions, with a resolver in hand. Doing it here as well would
		// substitute context twice and would refuse the source reads that render
		// can satisfy.
		//
		// Built-in and Application-scoped policies both need this pass: neither
		// reaches that engine, so this is the only place their context is
		// substituted. Their surfaces differ, though, so each is evaluated
		// against its own schema rather than a shared one.
		surface := PolicySurface(af.Policies[i].Type, p.policyAppScoped(ctx, af, af.Policies[i].Type))
		if surface == sources.SurfacePolicyRendered {
			continue
		}
		raw := af.Policies[i].Properties
		if raw == nil || len(raw.Raw) == 0 {
			continue
		}
		var decoded interface{}
		if err := json.Unmarshal(raw.Raw, &decoded); err != nil {
			// Malformed properties are reported by the policy's own parsing,
			// which gives a better message than anything available here.
			continue
		}
		if !template.HasExpression(decoded) {
			continue
		}

		values := make(map[string]interface{}, len(base)+3)
		for k, v := range base {
			values[k] = v
		}
		values["policyName"] = af.Policies[i].Name
		values["policyType"] = af.Policies[i].Type
		// An Application-scoped policy reads a wider context than a built-in
		// one. clusterVersion is knowable here - a scoped policy targets no
		// cluster, so it is the control plane's - while the policyRevision
		// fields and custom are produced by the scoped render itself.
		if surface == sources.SurfacePolicyApp {
			values["clusterVersion"] = controlPlaneClusterVersion()
		}

		resolved, err := evalWhatIsKnown(decoded, values)
		if err != nil {
			return fmt.Errorf("policy %q: %w", af.Policies[i].Name, err)
		}
		out, err := json.Marshal(resolved)
		if err != nil {
			return fmt.Errorf("policy %q: %w", af.Policies[i].Name, err)
		}
		// A fresh RawExtension rather than a write into the existing one:
		// af.Policies may share pointers with the Application spec, which has to
		// keep the author's text so a round-trip does not rewrite their source.
		af.Policies[i].Properties = &runtime.RawExtension{Raw: out}
	}
	return nil
}

func nonNilStrings(in map[string]string) map[string]string {
	if in == nil {
		return map[string]string{}
	}
	return in
}

// newEngineFor picks the render engine for a capability. A PolicyDefinition with
// a CUE template renders through the same machinery as a component but on its own
// surface, so its expressions see the context a policy render actually has.
// newEngineFor picks the engine for a capability. Ancestors are only meaningful
// to the workload engine: a policy cannot extend anything.
func newEngineFor(capType types.CapType, name, typ string, ancestors ...inherit.Level) definition.AbstractEngine {
	if capType == types.TypePolicy {
		return definition.NewPolicyAbstractEngine(name)
	}
	return definition.NewComponentAbstractEngine(name, typ, ancestors...)
}

// policyAppScoped reports whether a policy type is an Application-scoped
// PolicyDefinition.
//
// Guards the lookup rather than making each caller do it: a built-in type never
// has a definition to fetch, and both passes run against appfiles built without
// an Application or a client - unit fixtures, and the dry-run paths. Answering
// false there is the fail-open every other surface check uses.
func (p *Parser) policyAppScoped(ctx context.Context, af *Appfile, policyType string) bool {
	if IsBuiltinPolicyType(policyType) || p == nil || p.client == nil || af == nil || af.app == nil {
		return false
	}
	return p.isApplicationScopedPolicy(ctx, policyType, af.app.Annotations)
}
