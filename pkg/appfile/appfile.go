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
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"strings"

	authorizationv1 "k8s.io/api/authorization/v1"

	pkgmulticluster "github.com/kubevela/pkg/multicluster"

	"github.com/oam-dev/kubevela/pkg/cue/definition/health"
	"github.com/oam-dev/kubevela/pkg/features"

	"cuelang.org/go/cue"
	"github.com/crossplane/crossplane-runtime/v2/pkg/fieldpath"
	"github.com/kubevela/pkg/util/slices"
	terraformapi "github.com/oam-dev/terraform-controller/api/v1beta2"
	"github.com/pkg/errors"
	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	"sigs.k8s.io/controller-runtime/pkg/client"

	wfTypesv1alpha1 "github.com/kubevela/pkg/apis/oam/v1alpha1"
	velaclient "github.com/kubevela/pkg/controller/client"
	"github.com/kubevela/workflow/pkg/cue/model/value"
	"github.com/kubevela/workflow/pkg/cue/process"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1alpha1"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/auth"
	"github.com/oam-dev/kubevela/pkg/component"
	velacuex "github.com/oam-dev/kubevela/pkg/cue/cuex"
	"github.com/oam-dev/kubevela/pkg/cue/definition"
	velaprocess "github.com/oam-dev/kubevela/pkg/cue/process"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/oam/renderscope"
	"github.com/oam-dev/kubevela/pkg/oam/util"
	"github.com/oam-dev/kubevela/pkg/policy/ctxschema"
	"github.com/oam-dev/kubevela/pkg/sources"
)

// constant error information
const (
	errInvalidValueType                          = "require %q type parameter value"
	errTerraformConfigurationIsNotSet            = "terraform configuration is not set"
	errTerraformComponentDefinition              = "terraform component definition is not valid"
	errFailToConvertTerraformComponentProperties = "failed to convert Terraform component properties"
)

const (
	// WriteConnectionSecretToRefKey is used to create a secret for cloud resource connection
	WriteConnectionSecretToRefKey = "writeConnectionSecretToRef"
	// RegionKey is the region of a Cloud Provider
	// It's used to override the region of a Cloud Provider
	// Refer to https://github.com/oam-dev/terraform-controller/blob/master/api/v1beta2/configuration_types.go#L66 for details
	RegionKey = "customRegion"
	// ProviderRefKey is the reference of a Provider
	ProviderRefKey = "providerRef"
	// ForceDeleteKey is used to force delete Configuration
	ForceDeleteKey = "forceDelete"
	// GitCredentialsSecretReferenceKey is the reference to a secret with git ssh private key & known hosts
	GitCredentialsSecretReferenceKey = "gitCredentialsSecretReference"
)

// Component is an internal struct for component in application
// User-defined policies are parsed as a Component without any Traits because their purpose is dispatching some resources
// Internal policies are NOT parsed as a Component
type Component struct {
	Name string
	Type string
	// Reference is the type as the Application wrote it, such as `webservice@v2`.
	Reference          string
	CapabilityCategory types.CapabilityCategory
	Params             map[string]interface{}
	Traits             []*Trait
	FullTemplate       *Template
	Ctx                process.Context
	Patch              *cue.Value
	engine             definition.AbstractEngine
	SkipApplyWorkload  bool
}

// EvalContext eval workload template and set the result to context
func (comp *Component) EvalContext(ctx process.Context) error {
	defer withDefinitionScope(ctx, comp.FullTemplate, comp.Type)()
	return replacedTypeError(comp.Reference, comp.FullTemplate, comp.engine.Complete(ctx, comp.FullTemplate.TemplateStr, comp.Params))
}

// withDefinitionScope records, for the template evaluation that follows, the
// definition it comes from (pkg/oam/renderscope), so providers can tell a
// definition installed outside the system definition namespace. It returns
// the function that restores the context.
func withDefinitionScope(ctx process.Context, t *Template, typ string) func() {
	prev := ctx.GetCtx()
	if prev == nil {
		return func() {}
	}
	ref := definitionRef(t)
	if ref.Name == "" {
		ref.Name = typ
	}
	ctx.SetCtx(renderscope.WithDefinition(prev, ref))
	return func() { ctx.SetCtx(prev) }
}

// traitOfType is the component's trait whose objects carry this trait type,
// nil when none does.
func (comp *Component) traitOfType(traitType string) *Trait {
	for _, tr := range comp.Traits {
		if tr.Name == traitType || (tr.TypeLabel != "" && tr.TypeLabel == traitType) {
			return tr
		}
	}
	return nil
}

// GetTemplateContext get workload template context, it will be used to eval status and health
func (comp *Component) GetTemplateContext(ctx process.Context, client client.Client, accessor util.NamespaceAccessor) (map[string]interface{}, error) {
	// if the standard workload is managed by trait, just return empty context
	if comp.SkipApplyWorkload {
		return nil, nil
	}
	templateContext, err := comp.engine.GetTemplateContext(ctx, client, accessor)
	if templateContext != nil {
		templateContext[velaprocess.ParameterFieldName] = comp.Params
	}
	return templateContext, err
}

// EvalStatus eval workload status
func (comp *Component) EvalStatus(templateContext map[string]interface{}) (*health.StatusResult, error) {
	// if the standard workload is managed by trait always return empty message
	if comp.SkipApplyWorkload {
		return nil, nil
	}
	return comp.engine.Status(templateContext, comp.FullTemplate.AsStatusRequest(comp.Params))
}

// Trait is ComponentTrait
type Trait struct {
	// The Name is name of TraitDefinition, actually it's a type of the trait instance
	Name string
	// TypeLabel is the trait.oam.dev/type value on the objects the trait emits.
	// It equals Name except for a crate trait, where it is the installed name.
	TypeLabel string
	// Reference is the type as the Application wrote it, such as `scaler@v2`.
	Reference          string
	CapabilityCategory types.CapabilityCategory
	Params             map[string]interface{}

	Template           string
	CustomStatusFormat string

	// RequiredSecrets stores secret names which the trait needs from cloud resource component and its context
	RequiredSecrets []process.RequiredSecrets

	FullTemplate *Template
	engine       definition.AbstractEngine
}

// GetTypeLabel returns TypeLabel, falling back to Name for a Trait built
// without one.
func (trait *Trait) GetTypeLabel() string {
	if trait.TypeLabel != "" {
		return trait.TypeLabel
	}
	return trait.Name
}

// EvalContext eval trait template and set result to context
func (trait *Trait) EvalContext(ctx process.Context) error {
	defer withDefinitionScope(ctx, trait.FullTemplate, trait.Name)()
	return replacedTypeError(trait.Reference, trait.FullTemplate, trait.engine.Complete(ctx, trait.Template, trait.Params))
}

// ValidateParams checks the trait's properties against its parameter block
// without rendering it, for traits admission does not render.
func (trait *Trait) ValidateParams(ctx process.Context) error {
	v, ok := trait.engine.(definition.ParameterValidator)
	if !ok {
		return nil
	}
	defer withDefinitionScope(ctx, trait.FullTemplate, trait.Name)()
	return replacedTypeError(trait.Reference, trait.FullTemplate, v.ValidateParameters(ctx, trait.Template, trait.Params))
}

// GetTemplateContext get trait template context, it will be used to eval status and health
func (trait *Trait) GetTemplateContext(ctx process.Context, client client.Client, accessor util.NamespaceAccessor) (map[string]interface{}, error) {
	templateContext, err := trait.engine.GetTemplateContext(ctx, client, accessor)
	if templateContext != nil {
		templateContext[velaprocess.ParameterFieldName] = trait.Params
	}
	return templateContext, err
}

// EvalStatus eval trait status (including health)
func (trait *Trait) EvalStatus(templateContext map[string]interface{}) (*health.StatusResult, error) {
	return trait.engine.Status(templateContext, trait.FullTemplate.AsStatusRequest(trait.Params))
}

// Appfile describes application
type Appfile struct {
	Name             string
	Namespace        string
	ParsedComponents []*Component
	ParsedPolicies   []*Component

	AppRevision     *v1beta1.ApplicationRevision
	AppRevisionName string
	AppRevisionHash string

	AppLabels      map[string]string
	AppAnnotations map[string]string

	RelatedTraitDefinitions        map[string]*v1beta1.TraitDefinition
	RelatedComponentDefinitions    map[string]*v1beta1.ComponentDefinition
	RelatedWorkflowStepDefinitions map[string]*v1beta1.WorkflowStepDefinition
	RelatedSourceDefinitions       map[string]*v1beta1.SourceDefinition

	Policies   []v1beta1.AppPolicy
	Sources    []v1beta1.ApplicationSource
	Components []common.ApplicationComponent
	// Dependencies is what each component depends on, taken once from the
	// components as parsed: status reports it, and the workflow orders by the
	// entries of it that order (sources.Orders).
	Dependencies  []common.ComponentDependency
	Artifacts     []*types.ComponentManifest
	WorkflowSteps []wfTypesv1alpha1.WorkflowStep
	WorkflowMode  *wfTypesv1alpha1.WorkflowExecuteMode

	ExternalPolicies map[string]*v1alpha1.Policy
	ExternalWorkflow *wfTypesv1alpha1.Workflow
	ReferredObjects  []*unstructured.Unstructured

	app *v1beta1.Application

	// Context is the reconciliation context for the current Application, populated during
	// controller reconcile and carried into rendering
	Context context.Context
	// KubeClient is used by runtime resolvers that need API access during rendering.
	KubeClient client.Client
	// SourceCacheStore provides source cache persistence backing for rendering.
	SourceCacheStore velaprocess.SourceCacheStore

	// PolicyContext is context.custom as the policies that apply will supply
	// it, set by admission to validate components against. Nil validates as
	// though nothing were known of it.
	PolicyContext *ctxschema.View

	Debug bool
}

// GeneratePolicyManifests generates policy manifests from an appFile
// internal policies like apply-once, topology, will not render manifests
func (af *Appfile) GeneratePolicyManifests(ctx context.Context, cli client.Client) ([]*unstructured.Unstructured, error) {
	var manifests []*unstructured.Unstructured
	for _, policy := range af.ParsedPolicies {
		// Skip Application-scoped policies - they were already processed in ApplyApplicationScopeTransforms
		if af.isApplicationScopedPolicy(ctx, cli, policy) {
			continue
		}

		un, err := af.generatePolicyUnstructured(policy, cli)
		if err != nil {
			return nil, err
		}
		manifests = append(manifests, un...)
	}
	return manifests, nil
}

func (af *Appfile) generatePolicyUnstructured(workload *Component, cli client.Client) ([]*unstructured.Unstructured, error) {
	if cli == nil {
		cli = af.KubeClient
	}
	r, err := af.renderPolicy(workload, cli)
	if err != nil {
		return nil, err
	}
	uns := []*unstructured.Unstructured{r.Output}
	for _, name := range r.outputNames {
		uns = append(uns, r.Outputs[name])
	}
	return uns, nil
}

// RenderedPolicy is a workload-bearing policy rendered as it is dispatched.
type RenderedPolicy struct {
	// Output and Outputs, by name, are defaulted to the policy's name and the
	// Application's namespace, and labelled as the Application's.
	Output  *unstructured.Unstructured
	Outputs map[string]*unstructured.Unstructured
	// Context is what the template rendered against.
	Context process.Context

	outputNames []string
}

// RenderPolicy renders a policy's template as it is dispatched.
func (af *Appfile) RenderPolicy(workload *Component) (*RenderedPolicy, error) {
	return af.renderPolicy(workload, af.KubeClient)
}

// renderPolicy is RenderPolicy with cli, the caller's client, telling the
// tenant write check namespaced types from cluster-scoped ones.
func (af *Appfile) renderPolicy(workload *Component, cli client.Client) (*RenderedPolicy, error) {
	ctxData := GenerateContextDataFromAppFile(af, workload.Name)
	// A policy's manifests are rendered once and dispatched to the hub - Dispatch
	// is called with an empty cluster, which means local. GenerateContextDataFromAppFile
	// leaves Cluster unset because it serves paths that decide placement later, so
	// without this a policy read context.cluster as "" while the component beside
	// it read "local" in the same reconcile.
	//
	// It is not cosmetic: most sources do a cluster-scoped lookup, so they read
	// context.cluster and key on it. An unset cluster makes every such source
	// unusable from a policy, and makes the two cache entries for one ConfigMap
	// collide on "".
	ctxData.Cluster = pkgmulticluster.Local
	r, err := generatePolicyUnstructuredFromCUEModule(workload, af.Artifacts, ctxData)
	if err != nil {
		return nil, err
	}
	all := []*unstructured.Unstructured{r.Output}
	for _, name := range r.outputNames {
		all = append(all, r.Outputs[name])
	}
	ref := definitionRef(workload.FullTemplate)
	if ref.Name == "" {
		ref.Name = workload.Type
	}
	cli = scopeClient(cli)
	for _, un := range all {
		if len(un.GetName()) == 0 {
			un.SetName(workload.Name)
		}
		// A policy's outputs are dispatched for the Application like a component's, so a
		// policy installed outside the system namespace follows the tenant write rule.
		// The target is taken before the Application's namespace is stamped on the
		// object: when the client cannot tell the type's scope, a namespace stamped
		// here would make a cluster-scoped object look namespaced.
		prov := provenanceOf(ref, nil, un)
		var target renderscope.Target
		if prov.Tenant() {
			target = renderscope.TargetOf(cli, "", un)
			if target.Namespace == "" {
				target.Namespace = af.Namespace
			}
		}
		if len(un.GetNamespace()) == 0 {
			un.SetNamespace(af.Namespace)
		}
		if prov.Tenant() {
			if err := renderscope.CheckWriteFor(policyContext(ctxData), af.Namespace, prov, target); err != nil {
				return nil, err
			}
		}
	}
	return r, nil
}

// policyContext is the Go context a policy is rendered with.
func policyContext(ctxData velaprocess.ContextData) context.Context {
	if ctxData.Ctx != nil {
		return ctxData.Ctx
	}
	return context.Background()
}

func generatePolicyUnstructuredFromCUEModule(comp *Component, artifacts []*types.ComponentManifest, ctxData velaprocess.ContextData) (*RenderedPolicy, error) {
	pCtx := velaprocess.NewContext(ctxData)
	pCtx.PushData(velaprocess.ContextDataArtifacts, prepareArtifactsData(artifacts))
	// The policy's own identity, and the surface it renders on - its context is
	// component-shaped but it is not a component, and context.name is the policy.
	pCtx.PushData(velaprocess.ContextPolicyName, comp.Name)
	pCtx.PushData(velaprocess.ContextPolicyType, comp.Type)
	if err := comp.EvalContext(pCtx); err != nil {
		return nil, errors.Wrapf(err, "evaluate base template app=%s in namespace=%s", ctxData.AppName, ctxData.Namespace)
	}
	base, auxs := pCtx.Output()
	workload, err := base.Unstructured()
	if err != nil {
		return nil, errors.Wrapf(err, "evaluate base template policy=%s app=%s", comp.Name, ctxData.AppName)
	}
	commonLabels := definition.GetCommonLabels(definition.GetBaseContextLabels(pCtx))
	util.AddLabels(workload, commonLabels)

	r := &RenderedPolicy{Output: workload, Outputs: map[string]*unstructured.Unstructured{}, Context: pCtx}
	for _, assist := range auxs {
		tr, err := assist.Ins.Unstructured()
		if err != nil {
			return nil, errors.Wrapf(err, "evaluate auxiliary=%s template for policy=%s app=%s", assist.Name, comp.Name, ctxData.AppName)
		}
		util.AddLabels(tr, commonLabels)
		r.outputNames = append(r.outputNames, assist.Name)
		r.Outputs[assist.Name] = tr
	}
	return r, nil
}

// isApplicationScopedPolicy checks if a policy has a non-default Scope
// Non-default scopes (e.g. ApplicationScope) are handled in specialized pipelines
// Note: Backward compatible - unset Scope field defaults to empty string (DefaultScope)
func (af *Appfile) isApplicationScopedPolicy(ctx context.Context, cli client.Client, policy *Component) bool {
	var policyDef *v1beta1.PolicyDefinition

	// Try to get from AppRevision first
	if af.AppRevision != nil && af.AppRevision.Spec.PolicyDefinitions != nil {
		if def, ok := revisionPolicyDefinition(af.AppRevision, policy.Type); ok {
			policyDef = &def
		}
	}

	// If not in AppRevision, look it up from cluster
	if policyDef == nil && cli != nil {
		def := &v1beta1.PolicyDefinition{}
		err := GetTypeDefinition(ctx, cli, def, policy.Type, types.TypePolicy, af.app.Annotations)
		if err != nil {
			return false
		}
		policyDef = def
	}

	if policyDef == nil {
		return false
	}

	return policyDef.Spec.Scope != v1beta1.DefaultScope
}

// artifacts contains resources in unstructured shape of all components
// it allows to access values of workloads and traits in CUE template, i.g.,
// `if context.artifacts.<compName>.ready` to determine whether it's ready to access
// `context.artifacts.<compName>.workload` to access a workload
// `context.artifacts.<compName>.traits.<traitType>.<traitResource>` to access a trait
func prepareArtifactsData(comps []*types.ComponentManifest) map[string]interface{} {
	artifacts := unstructured.Unstructured{Object: make(map[string]interface{})}
	for _, pComp := range comps {
		if pComp.ComponentOutput != nil {
			_ = unstructured.SetNestedField(artifacts.Object, pComp.ComponentOutput.Object, pComp.Name, "workload")
		}
		for _, t := range pComp.ComponentOutputsAndTraits {
			if t == nil {
				continue
			}
			_ = unstructured.SetNestedField(artifacts.Object, t.Object, pComp.Name,
				"traits",
				t.GetLabels()[oam.TraitTypeLabel],
				t.GetLabels()[oam.TraitResource])
		}
	}
	return artifacts.Object
}

// GenerateComponentManifests converts an appFile to a slice of ComponentManifest
func (af *Appfile) GenerateComponentManifests() ([]*types.ComponentManifest, error) {
	compManifests := make([]*types.ComponentManifest, len(af.ParsedComponents))
	af.Artifacts = make([]*types.ComponentManifest, len(af.ParsedComponents))
	for i, comp := range af.ParsedComponents {
		cm, err := af.GenerateComponentManifest(comp, nil)
		if err != nil {
			return nil, err
		}
		err = af.SetOAMContract(cm)
		if err != nil {
			return nil, err
		}
		compManifests[i] = cm
		af.Artifacts[i] = cm
	}
	return compManifests, nil
}

// GenerateComponentManifest generate only one ComponentManifest
func (af *Appfile) GenerateComponentManifest(comp *Component, mutate func(*velaprocess.ContextData)) (*types.ComponentManifest, error) {
	if af.Namespace == "" {
		af.Namespace = corev1.NamespaceDefault
	}
	ctxData := GenerateContextDataFromAppFile(af, comp.Name)
	if mutate != nil {
		mutate(&ctxData)
	}
	// generate context here to avoid nil pointer panic
	comp.Ctx = NewBasicContext(ctxData, comp.Params)
	switch comp.CapabilityCategory {
	case types.TerraformCategory:
		return generateComponentFromTerraformModule(comp, af.KubeClient, af.Name, af.Namespace)
	default:
		return generateComponentFromCUEModule(comp, af.KubeClient, ctxData)
	}
}

// SetOAMContract will set OAM labels and annotations for resources as contract
func (af *Appfile) SetOAMContract(comp *types.ComponentManifest) error {

	compName := comp.Name
	commonLabels := af.generateAndFilterCommonLabels(compName)
	af.assembleWorkload(comp.ComponentOutput, compName, commonLabels)

	workloadRef := corev1.ObjectReference{
		APIVersion: comp.ComponentOutput.GetAPIVersion(),
		Kind:       comp.ComponentOutput.GetKind(),
		Name:       comp.ComponentOutput.GetName(),
	}
	for _, trait := range comp.ComponentOutputsAndTraits {
		af.assembleTrait(trait, comp.Name, commonLabels)
		if err := af.setWorkloadRefToTrait(workloadRef, trait); err != nil && !IsNotFoundInAppFile(err) {
			return errors.WithMessagef(err, "cannot set workload reference to trait %q", trait.GetName())
		}
		if err := af.propagatePodDisruptiveHash(comp.ComponentOutput, trait); err != nil && !IsNotFoundInAppFile(err) {
			return errors.WithMessagef(err, "cannot propagate podDisruptive hash for trait %q", trait.GetName())
		}
	}
	return nil
}

const podRestartHashAnnotationPrefix = "app.oam.dev/trait-restart-hash-"

const maxAnnotationKeyNameLength = 63

func podRestartHashAnnotationKey(lookupType string) string {
	key := podRestartHashAnnotationPrefix + lookupType
	if len(key) <= maxAnnotationKeyNameLength {
		return key
	}
	sum := sha256.Sum256([]byte(lookupType))
	return podRestartHashAnnotationPrefix + hex.EncodeToString(sum[:])[:16]
}

func (af *Appfile) propagatePodDisruptiveHash(workload *unstructured.Unstructured, trait *unstructured.Unstructured) error {
	traitType := trait.GetLabels()[oam.TraitTypeLabel]
	if traitType == "" || traitType == definition.AuxiliaryWorkload {
		return nil
	}
	lookupType := traitType
	if strings.Contains(lookupType, "-") {
		splitName := lookupType[0:strings.LastIndex(lookupType, "-")]
		if _, ok := af.RelatedTraitDefinitions[splitName]; ok {
			lookupType = splitName
		}
	}
	traitDef, ok := af.RelatedTraitDefinitions[lookupType]
	if !ok {
		return errors.Errorf("TraitDefinition %s not found in appfile", lookupType)
	}
	if !traitDef.Spec.PodDisruptive {
		return nil
	}

	if _, found, err := unstructured.NestedMap(workload.UnstructuredContent(), "spec", "template"); err != nil || !found {
		return nil //nolint:nilerr
	}

	hash, err := computeTraitContentHash(trait)
	if err != nil {
		return errors.Wrapf(err, "failed to hash content of trait %q", trait.GetName())
	}

	templateAnnotations, _, err := unstructured.NestedStringMap(workload.UnstructuredContent(), "spec", "template", "metadata", "annotations")
	if err != nil {
		return err
	}
	if templateAnnotations == nil {
		templateAnnotations = map[string]string{}
	}

	templateAnnotations[podRestartHashAnnotationKey(lookupType)] = hash
	return unstructured.SetNestedStringMap(workload.UnstructuredContent(), templateAnnotations, "spec", "template", "metadata", "annotations")
}

var oamInjectedMetadataFields = [][]string{
	{"resourceVersion"},
	{"uid"},
	{"creationTimestamp"},
	{"generation"},
	{"managedFields"},
	{"ownerReferences"},
	{"labels", oam.LabelAppRevision},
	{"labels", oam.LabelAppRevisionHash},
}

func computeTraitContentHash(trait *unstructured.Unstructured) (string, error) {
	cp := trait.DeepCopy()
	for _, field := range oamInjectedMetadataFields {
		unstructured.RemoveNestedField(cp.Object, append([]string{"metadata"}, field...)...)
	}
	unstructured.RemoveNestedField(cp.Object, "status")
	data, err := json.Marshal(cp.Object)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])[:16], nil
}

// workload and trait in the same component both have these labels, except componentRevision which should be evaluated with input/output
func (af *Appfile) generateAndFilterCommonLabels(compName string) map[string]string {
	Labels := map[string]string{
		oam.LabelAppName:      af.Name,
		oam.LabelAppNamespace: af.Namespace,
		oam.LabelAppRevision:  af.AppRevisionName,
		oam.LabelAppComponent: compName,
	}
	// merge application's all labels
	finalLabels := util.MergeMapOverrideWithDst(af.AppLabels, Labels)
	// app.oam.dev/cluster says where this Application was dispatched, by an
	// Application that deployed it. It is not about the objects this one renders:
	// dispatch only sets the cluster on an object that has none, so an inherited
	// value would override this Application's own topology.
	delete(finalLabels, oam.LabelAppCluster)
	for _, k := range FilteredLabelKeys(af.AppAnnotations) {
		delete(finalLabels, k)
	}
	return finalLabels
}

// FilteredLabelKeys returns the label keys an Application with appAnnotations does not pass
// down to the resources it renders (filter.oam.dev/label-keys).
func FilteredLabelKeys(appAnnotations map[string]string) []string {
	passed, ok := appAnnotations[oam.AnnotationFilterLabelKeys]
	if !ok {
		return nil
	}
	return splitKeys(passed)
}

// FilteredAnnotationKeys returns the annotation keys an Application with appAnnotations does
// not pass down to the resources it renders: the defaults in types.DefaultFilterAnnots and
// those listed in filter.oam.dev/annotation-keys.
func FilteredAnnotationKeys(appAnnotations map[string]string) []string {
	keys := append([]string{}, types.DefaultFilterAnnots...)
	if passed, ok := appAnnotations[oam.AnnotationFilterAnnotationKeys]; ok {
		keys = append(keys, splitKeys(passed)...)
	}
	return keys
}

// splitKeys splits a comma-separated list of keys, trimming each.
func splitKeys(list string) []string {
	keys := strings.Split(list, ",")
	for i := range keys {
		keys[i] = strings.TrimSpace(keys[i])
	}
	return keys
}

// workload and trait both have these annotations
//
// The annotation map is read once and written once. util.AddAnnotations and
// util.RemoveAnnotations would each fetch and set it again, and GetAnnotations
// deep-copies on every call, so doing the merge and the filtering in one pass here
// halves the allocations per rendered object.
func (af *Appfile) filterAndSetAnnotations(obj *unstructured.Unstructured) {
	ann := obj.GetAnnotations()
	if ann == nil && af.AppAnnotations == nil {
		// Nothing to merge and nothing to filter. Matches util.AddAnnotations, whose
		// MergeMapOverrideWithDst returns nil when both sides are nil, so the
		// metadata.annotations field stays absent rather than becoming an empty map.
		return
	}
	if ann == nil {
		ann = map[string]string{}
	}

	// The "-"/"skip" value of app.oam.dev/last-applied-configuration is a statement
	// an object makes about itself (see pkg/utils/apply), so it must not be
	// inherited. The addon-as-component flow sets it on the Application it renders
	// because that single object can exceed Kubernetes' annotation size limit;
	// letting it pass down would disable three-way merge for every resource inside
	// the addon and break `vela status --tree --format raw`, which feeds this value
	// to a JSON parser (pkg/resourcetracker/tree.go).
	//
	// Read before the merge below, because the Application's value would otherwise
	// overwrite the component's own.
	own := ann[oam.AnnotationLastAppliedConfig]
	// A rendered Application, such as an addon's crate Application, runs its
	// own workflow: the installing Application's publishVersion would pin it
	// to its own spec, so it keeps the one it set.
	ownPublishVersion, keepPublishVersion := "", false
	if gvk := obj.GroupVersionKind(); gvk.Group == "core.oam.dev" && gvk.Kind == "Application" {
		ownPublishVersion, keepPublishVersion = ann[oam.AnnotationPublishVersion]
	}

	// pass application's all annotations
	maps.Copy(ann, af.AppAnnotations)
	for _, k := range FilteredAnnotationKeys(af.AppAnnotations) {
		delete(ann, k)
	}
	if keepPublishVersion {
		ann[oam.AnnotationPublishVersion] = ownPublishVersion
	}

	switch {
	case own != "":
		// The component set this key on its own output. Whatever it says, it is a
		// statement about the component's own resource, so it wins over the copy
		// inherited from the Application above -- including a recorded
		// configuration, not just the "-"/"skip" opt-out.
		ann[oam.AnnotationLastAppliedConfig] = own
	case oam.IsSkipLastAppliedConfig(ann[oam.AnnotationLastAppliedConfig]):
		// inherited from the parent Application; drop it
		delete(ann, oam.AnnotationLastAppliedConfig)
	}

	obj.SetAnnotations(ann)
}

func (af *Appfile) setNamespace(obj *unstructured.Unstructured) {

	// we should not set namespace for namespace resources
	gvk := obj.GetObjectKind().GroupVersionKind()
	if gvk == corev1.SchemeGroupVersion.WithKind(reflect.TypeOf(corev1.Namespace{}).Name()) {
		return
	}

	// only set app's namespace when namespace is unspecified
	// it's by design to set arbitrary namespace in render phase
	if len(obj.GetNamespace()) == 0 {
		obj.SetNamespace(af.Namespace)
	}
}

func (af *Appfile) assembleWorkload(comp *unstructured.Unstructured, compName string, labels map[string]string) {
	// use component name as workload name if workload name is not specified
	// don't override the name set in render phase if exist
	if len(comp.GetName()) == 0 {
		comp.SetName(compName)
	}
	af.setNamespace(comp)
	af.setWorkloadLabels(comp, labels)
	af.filterAndSetAnnotations(comp)
}

/*
	NOTE a workload has these possible labels
	  app.oam.dev/app-revision-hash: ce053923e2fb403f
	  app.oam.dev/appRevision: myapp-v2
	  app.oam.dev/component: mycomp
	  app.oam.dev/name: myapp
	  app.oam.dev/resourceType: WORKLOAD
	  app.oam.dev/revision: mycomp-v2
	  workload.oam.dev/type: kube-worker

// Component Revision name was not added here (app.oam.dev/revision: mycomp-v2)
*/
func (af *Appfile) setWorkloadLabels(comp *unstructured.Unstructured, commonLabels map[string]string) {
	// add more workload-specific labels here
	util.AddLabels(comp, map[string]string{oam.LabelOAMResourceType: oam.ResourceTypeWorkload})
	util.AddLabels(comp, commonLabels)
}

func (af *Appfile) assembleTrait(trait *unstructured.Unstructured, compName string, labels map[string]string) {
	if len(trait.GetName()) == 0 {
		traitType := trait.GetLabels()[oam.TraitTypeLabel]
		cpTrait := trait.DeepCopy()
		// remove labels that should not be calculated into hash
		util.RemoveLabels(cpTrait, []string{oam.LabelAppRevision})
		traitName := util.GenTraitName(compName, cpTrait, traitType)
		trait.SetName(traitName)
	}
	af.setTraitLabels(trait, labels)
	af.filterAndSetAnnotations(trait)
	af.setNamespace(trait)
}

/*
	NOTE a trait has these possible labels
	  app.oam.dev/app-revision-hash: ce053923e2fb403f
	  app.oam.dev/appRevision: myapp-v2
	  app.oam.dev/component: mycomp
	  app.oam.dev/name: myapp
	  app.oam.dev/resourceType: TRAIT
	  trait.oam.dev/resource: service
	  trait.oam.dev/type: ingress // already added in render phase

// Component Revision name was not added here (app.oam.dev/revision: mycomp-v2)
*/
func (af *Appfile) setTraitLabels(trait *unstructured.Unstructured, commonLabels map[string]string) {
	// add more trait-specific labels here
	util.AddLabels(trait, map[string]string{oam.LabelOAMResourceType: oam.ResourceTypeTrait})
	util.AddLabels(trait, commonLabels)
}

func (af *Appfile) setWorkloadRefToTrait(wlRef corev1.ObjectReference, trait *unstructured.Unstructured) error {
	traitType := trait.GetLabels()[oam.TraitTypeLabel]
	if traitType == definition.AuxiliaryWorkload {
		return nil
	}
	if strings.Contains(traitType, "-") {
		splitName := traitType[0:strings.LastIndex(traitType, "-")]
		_, ok := af.RelatedTraitDefinitions[splitName]
		if ok {
			traitType = splitName
		}
	}
	traitDef, ok := af.RelatedTraitDefinitions[traitType]
	if !ok {
		return errors.Errorf("TraitDefinition %s not found in appfile", traitType)
	}
	workloadRefPath := traitDef.Spec.WorkloadRefPath
	// only add workload reference to the trait if it asks for it
	if len(workloadRefPath) != 0 {
		tmpWLRef := corev1.ObjectReference{
			APIVersion: wlRef.APIVersion,
			Kind:       wlRef.Kind,
			Name:       wlRef.Name,
		}
		if err := fieldpath.Pave(trait.UnstructuredContent()).SetValue(workloadRefPath, tmpWLRef); err != nil {
			return err
		}
	}
	return nil
}

// IsNotFoundInAppFile check if the target error is `not found in appfile`
func IsNotFoundInAppFile(err error) bool {
	return err != nil && strings.Contains(err.Error(), "not found in appfile")
}

// PrepareProcessContext prepares a DSL process Context
func PrepareProcessContext(comp *Component, ctxData velaprocess.ContextData) (process.Context, error) {
	if comp.Ctx == nil {
		comp.Ctx = NewBasicContext(ctxData, comp.Params)
	}
	// Before EvalContext, not after: that call runs the component's template, and
	// a source consumed there resolves during it.
	comp.Ctx.PushData(velaprocess.ContextComponentName, comp.Name)
	comp.Ctx.PushData(velaprocess.ContextComponentType, comp.Type)
	if err := comp.EvalContext(comp.Ctx); err != nil {
		return nil, errors.Wrapf(err, "evaluate base template app=%s in namespace=%s", ctxData.AppName, ctxData.Namespace)
	}
	return comp.Ctx, nil
}

// NewBasicContext prepares a basic DSL process Context
func NewBasicContext(contextData velaprocess.ContextData, params map[string]interface{}) process.Context {
	pCtx := velaprocess.NewContext(contextData)
	if params != nil {
		pCtx.SetParameters(params)
	}
	return pCtx
}

func generateComponentFromCUEModule(comp *Component, cli client.Client, ctxData velaprocess.ContextData) (*types.ComponentManifest, error) {
	pCtx, err := PrepareProcessContext(comp, ctxData)
	if err != nil {
		return nil, err
	}
	return baseGenerateComponent(pCtx, cli, comp, ctxData.AppName, ctxData.Namespace)
}

func generateComponentFromTerraformModule(comp *Component, cli client.Client, appName, ns string) (*types.ComponentManifest, error) {
	return baseGenerateComponent(comp.Ctx, cli, comp, appName, ns)
}

// baseGenerateComponent renders comp. cli is the caller's client, which tells
// the tenant write check namespaced types from cluster-scoped ones.
func baseGenerateComponent(pCtx process.Context, cli client.Client, comp *Component, appName, ns string) (*types.ComponentManifest, error) {
	var err error
	// The component identity is already in place from PrepareProcessContext; a
	// trait inherits it and adds its own type.
	pCtx.PushData(velaprocess.ContextComponentName, comp.Name)
	pCtx.PushData(velaprocess.ContextComponentType, comp.Type)
	for _, tr := range comp.Traits {
		// Trait.Name is the TraitDefinition's name - the trait's *type*. There is
		// no instance name in the API to expose alongside it.
		pCtx.PushData(velaprocess.ContextTraitType, tr.Name)
		if err := tr.EvalContext(pCtx); err != nil {
			return nil, errors.Wrapf(err, "evaluate template trait=%s app=%s", tr.Name, comp.Name)
		}
	}
	if patcher := comp.Patch; patcher != nil {
		workload, auxiliaries := pCtx.Output()
		if p := patcher.LookupPath(cue.ParsePath("workload")); p.Exists() {
			if err := workload.Unify(p); err != nil {
				return nil, errors.WithMessage(err, "patch workload")
			}
		}
		for _, aux := range auxiliaries {
			if p, err := value.LookupValueByScript(*patcher, fmt.Sprintf("traits[\"%s\"]", aux.Name)); err == nil && p.Err() == nil {
				if err := aux.Ins.Unify(p); err != nil {
					return nil, errors.WithMessagef(err, "patch outputs.%s", aux.Name)
				}
			}
		}
	}
	compManifest, err := evalWorkloadWithContext(pCtx, cli, comp, ns, appName)
	if err != nil {
		return nil, err
	}
	compManifest.Name = comp.Name
	compManifest.Namespace = ns
	return compManifest, nil
}

// makeWorkloadWithContext evaluate the workload's template to unstructured resource.
func makeWorkloadWithContext(pCtx process.Context, comp *Component, ns, appName string) (*unstructured.Unstructured, error) {
	var (
		workload *unstructured.Unstructured
		err      error
	)
	base, _ := pCtx.Output()
	switch comp.CapabilityCategory {
	case types.TerraformCategory:
		workload, err = generateTerraformConfigurationWorkload(comp, ns)
		if err != nil {
			return nil, errors.Wrapf(err, "failed to generate Terraform Configuration workload for workload %s", comp.Name)
		}
	default:
		workload, err = base.Unstructured()
		if err != nil {
			// Try to get the full workload template for comprehensive error analysis
			if fullTemplateData := pCtx.GetData(definition.GetWorkloadTemplateKey(comp.Name)); fullTemplateData != nil {
				if fullTemplate, ok := fullTemplateData.(cue.Value); ok {
					if formattedErr := definition.FormatCUEError(err, "cannot generate manifests from", "component", comp.Name, &fullTemplate); formattedErr != nil {
						return nil, formattedErr
					}
				}
			}
			// Fallback to using the base's value
			val := base.Value()
			if formattedErr := definition.FormatCUEError(err, "cannot generate manifests from", "component", comp.Name, &val); formattedErr != nil {
				return nil, formattedErr
			}
			return nil, errors.Wrapf(err, "evaluate base template component=%s app=%s", comp.Name, appName)
		}
	}
	commonLabels := definition.GetCommonLabels(definition.GetBaseContextLabels(pCtx))
	util.AddLabels(workload, util.MergeMapOverrideWithDst(commonLabels, map[string]string{oam.WorkloadTypeLabel: comp.WorkloadTypeLabel()}))
	return workload, nil
}

// WorkloadTypeLabel is the value of the workload type label on the component's
// workload. Revisioned definition names such as "configmap-component-v1" are
// kept. Only a crate reference containing slashes (e.g. "s3/v1/bucket"), which
// is not a valid label value, resolves to the installed definition's name. That
// name has to be non-empty to be preferred: a template loaded from a file or an
// application revision (dry-run, live-diff) carries a ComponentDefinition with
// no metadata.name, and taking it blindly would blank the label.
func (comp *Component) WorkloadTypeLabel() string {
	if strings.Contains(comp.Type, "/") && comp.FullTemplate != nil {
		if comp.FullTemplate.ComponentDefinition != nil && comp.FullTemplate.ComponentDefinition.Name != "" {
			return comp.FullTemplate.ComponentDefinition.Name
		}
		if comp.FullTemplate.WorkloadDefinition != nil && comp.FullTemplate.WorkloadDefinition.Name != "" {
			return comp.FullTemplate.WorkloadDefinition.Name
		}
	}
	return comp.Type
}

// evalWorkloadWithContext evaluate the workload's template to generate component manifest
func evalWorkloadWithContext(pCtx process.Context, cli client.Client, comp *Component, ns, appName string) (*types.ComponentManifest, error) {
	compManifest := &types.ComponentManifest{}
	workload, err := makeWorkloadWithContext(pCtx, comp, ns, appName)
	if err != nil {
		return nil, replacedTypeError(comp.Reference, comp.FullTemplate, err)
	}
	compManifest.ComponentOutput = workload

	_, assists := pCtx.Output()
	compManifest.ComponentOutputsAndTraits = make([]*unstructured.Unstructured, len(assists))
	commonLabels := definition.GetCommonLabels(definition.GetBaseContextLabels(pCtx))
	for i, assist := range assists {
		tr, err := assist.Ins.Unstructured()
		if err != nil {
			err = errors.Wrapf(err, "evaluate trait=%s template for component=%s app=%s", assist.Name, comp.Name, appName)
			if trait := comp.traitOfType(assist.Type); trait != nil {
				err = replacedTypeError(trait.Reference, trait.FullTemplate, err)
			}
			return nil, err
		}
		labels := util.MergeMapOverrideWithDst(commonLabels, map[string]string{oam.TraitTypeLabel: assist.Type})
		if assist.Name != "" {
			labels[oam.TraitResource] = assist.Name
		}
		util.AddLabels(tr, labels)
		compManifest.ComponentOutputsAndTraits[i] = tr
	}
	if err := confineTenantOutputs(pCtx, cli, comp, []string{ns}, compManifest, assists); err != nil {
		return nil, err
	}
	if err := confineSystemOutputs(pCtx, comp, compManifest, assists); err != nil {
		return nil, err
	}
	return compManifest, nil
}

func generateTerraformConfigurationWorkload(comp *Component, ns string) (*unstructured.Unstructured, error) {
	if comp.FullTemplate == nil || comp.FullTemplate.Terraform == nil || comp.FullTemplate.Terraform.Configuration == "" {
		return nil, errors.New(errTerraformConfigurationIsNotSet)
	}
	params, err := json.Marshal(comp.Params)
	if err != nil {
		return nil, errors.Wrap(err, errFailToConvertTerraformComponentProperties)
	}

	if comp.FullTemplate.ComponentDefinition == nil || comp.FullTemplate.ComponentDefinition.Spec.Schematic == nil ||
		comp.FullTemplate.ComponentDefinition.Spec.Schematic.Terraform == nil {
		return nil, errors.New(errTerraformComponentDefinition)
	}

	configuration := terraformapi.Configuration{
		TypeMeta: metav1.TypeMeta{APIVersion: "terraform.core.oam.dev/v1beta2", Kind: "Configuration"},
		ObjectMeta: metav1.ObjectMeta{
			Name:        comp.Name,
			Namespace:   ns,
			Annotations: comp.FullTemplate.ComponentDefinition.Annotations,
		},
	}
	// 1. parse the spec of configuration
	var spec terraformapi.ConfigurationSpec
	if err := json.Unmarshal(params, &spec); err != nil {
		return nil, errors.Wrap(err, errFailToConvertTerraformComponentProperties)
	}
	configuration.Spec = spec

	if configuration.Spec.WriteConnectionSecretToReference == nil {
		configuration.Spec.WriteConnectionSecretToReference = comp.FullTemplate.ComponentDefinition.Spec.Schematic.Terraform.WriteConnectionSecretToReference
	}
	if configuration.Spec.WriteConnectionSecretToReference != nil && configuration.Spec.WriteConnectionSecretToReference.Namespace == "" {
		configuration.Spec.WriteConnectionSecretToReference.Namespace = ns
	}

	if configuration.Spec.ProviderReference == nil {
		configuration.Spec.ProviderReference = comp.FullTemplate.ComponentDefinition.Spec.Schematic.Terraform.ProviderReference
	}

	if configuration.Spec.GitCredentialsSecretReference == nil {
		configuration.Spec.GitCredentialsSecretReference = comp.FullTemplate.ComponentDefinition.Spec.Schematic.Terraform.GitCredentialsSecretReference
	}

	switch comp.FullTemplate.Terraform.Type {
	case "hcl":
		configuration.Spec.HCL = comp.FullTemplate.Terraform.Configuration
	case "remote":
		configuration.Spec.Remote = comp.FullTemplate.Terraform.Configuration
		configuration.Spec.Path = comp.FullTemplate.Terraform.Path
	}

	// 2. parse variable
	variableRaw := &runtime.RawExtension{}
	if err := json.Unmarshal(params, &variableRaw); err != nil {
		return nil, errors.Wrap(err, errFailToConvertTerraformComponentProperties)
	}

	variableMap, err := util.RawExtension2Map(variableRaw)
	if err != nil {
		return nil, errors.Wrap(err, errFailToConvertTerraformComponentProperties)
	}
	delete(variableMap, WriteConnectionSecretToRefKey)
	delete(variableMap, RegionKey)
	delete(variableMap, ProviderRefKey)
	delete(variableMap, ForceDeleteKey)
	delete(variableMap, GitCredentialsSecretReferenceKey)

	data, err := json.Marshal(variableMap)
	if err != nil {
		return nil, errors.Wrap(err, errFailToConvertTerraformComponentProperties)
	}

	configuration.Spec.Variable = &runtime.RawExtension{Raw: data}
	raw := util.Object2RawExtension(&configuration)
	return util.RawExtension2Unstructured(raw)
}

// a helper map whose key is parameter name
type paramValueSettings map[string]paramValueSetting
type paramValueSetting struct {
	Value      interface{}
	ValueType  common.ParameterValueType
	FieldPaths []string
}

func setParameterValuesToKubeObj(obj *unstructured.Unstructured, values paramValueSettings) error {
	paved := fieldpath.Pave(obj.Object)
	for paramName, v := range values {
		for _, f := range v.FieldPaths {
			switch v.ValueType {
			case common.StringType:
				vString, ok := v.Value.(string)
				if !ok {
					return errors.Errorf(errInvalidValueType, v.ValueType)
				}
				if err := paved.SetString(f, vString); err != nil {
					return errors.Wrapf(err, "cannot set parameter %q to field %q", paramName, f)
				}
			case common.NumberType:
				switch v.Value.(type) {
				case int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, float32, float64:
					if err := paved.SetValue(f, v.Value); err != nil {
						return errors.Wrapf(err, "cannot set parameter %q to field %q", paramName, f)
					}
				default:
					return errors.Errorf(errInvalidValueType, v.ValueType)
				}
			case common.BooleanType:
				vBoolean, ok := v.Value.(bool)
				if !ok {
					return errors.Errorf(errInvalidValueType, v.ValueType)
				}
				if err := paved.SetValue(f, vBoolean); err != nil {
					return errors.Wrapf(err, "cannot set parameter %q to field %q", paramName, f)
				}
			}
		}
	}
	return nil
}

// WorkflowContextData builds the process context for workflow (non-component)
// execution: what a workflow step's template sees as its context, before the
// engine adds the step it is running. The goCtx parameter should contain any
// policy additionalContext stored by ApplyApplicationScopeTransforms.
func WorkflowContextData(goCtx context.Context, app *v1beta1.Application, appRev string) velaprocess.ContextData {
	data := velaprocess.ContextData{
		Namespace:       app.Namespace,
		AppName:         app.Name,
		CompName:        app.Name,
		AppRevisionName: appRev,
		Ctx:             goCtx,
	}
	if app.Annotations != nil {
		data.WorkflowName = app.Annotations[oam.AnnotationWorkflowName]
		data.PublishVersion = app.Annotations[oam.AnnotationPublishVersion]
	}
	// pass labels and annotations to workflow context
	if len(app.Labels) > 0 {
		data.AppLabels = app.Labels
	}
	if len(app.Annotations) > 0 {
		data.AppAnnotations = app.Annotations
	}
	return data
}

// GenerateContextDataFromAppFile generates process context data from app file
func GenerateContextDataFromAppFile(appfile *Appfile, wlName string) velaprocess.ContextData {
	data := velaprocess.ContextData{
		// An unset cluster means the local one - multicluster.IsLocal treats "" and
		// "local" alike, and routing relies on it. Nothing that compares or hashes
		// the name does: ClusterObjectReference.Equal compares the string, and the
		// source cache hashes it, so a caller that left this empty would key its
		// sources on "" and take a second cache entry for a cluster that already
		// has one. Callers rendering for a specific cluster overwrite this.
		Cluster:              pkgmulticluster.Local,
		Namespace:            appfile.Namespace,
		AppNamespace:         appfile.Namespace,
		AppName:              appfile.Name,
		CompName:             wlName,
		AppRevisionName:      appfile.AppRevisionName,
		Components:           appfile.Components,
		Ctx:                  appfile.Context,
		Sources:              map[string]map[string]interface{}{},
		SourceTypes:          map[string]string{},
		SourceTemplates:      map[string]string{},
		SourceSensitivePaths: map[string][]string{},
		SourceNamespaces:     map[string]string{},
		SourceCacheStore:     appfile.SourceCacheStore,
	}
	if velacuex.Sandboxed(appfile.Context) {
		// A sandboxed render resolves untrusted input. It neither reads nor
		// writes the cache the cluster shares, the process-level LRU included:
		// see sources.NewNoSourceCacheStore.
		data.SourceCacheStore = sources.NewNoSourceCacheStore()
	} else {
		if data.SourceCacheStore == nil {
			data.SourceCacheStore = sources.NewSecretSourceCacheStore(appfile.KubeClient)
		}
		// Front the persistent store (Layer 2) with the shared process-level LRU
		// (Layer 1) so cache entries are shared across Applications and survive
		// across reconciles. Keyed by the resolved storage.key.
		data.SourceCacheStore = sources.NewLRUSourceCacheStore(data.SourceCacheStore)
	}
	for _, source := range appfile.Sources {
		props := map[string]interface{}{}
		if source.Properties != nil && len(source.Properties.Raw) > 0 {
			_ = json.Unmarshal(source.Properties.Raw, &props)
		}
		data.Sources[source.Name] = props
		data.SourceTypes[source.Name] = source.Type
	}
	for sourceType, def := range appfile.RelatedSourceDefinitions {
		if def != nil && def.Spec.Schematic != nil && def.Spec.Schematic.CUE != nil {
			data.SourceTemplates[sourceType] = def.Spec.Schematic.CUE.Template
			data.SourceNamespaces[sourceType] = def.Namespace
			data.SourceSensitivePaths[sourceType] = sources.ExtractSensitiveOutputPaths(def.Spec.Schematic.CUE.Template)
		}
	}
	if appfile.AppAnnotations != nil {
		data.WorkflowName = appfile.AppAnnotations[oam.AnnotationWorkflowName]
		data.PublishVersion = appfile.AppAnnotations[oam.AnnotationPublishVersion]
		data.AppAnnotations = appfile.AppAnnotations
	}
	if appfile.AppLabels != nil {
		data.AppLabels = appfile.AppLabels
	}
	return data
}

func (af *Appfile) WorkflowClient(cli client.Client) client.Client {
	return velaclient.DelegatingHandlerClient{
		Client: cli,
		Getter: func(ctx context.Context, key client.ObjectKey, obj client.Object, _ ...client.GetOption) error {
			if wf, ok := obj.(*wfTypesv1alpha1.Workflow); ok {
				if af.AppRevision != nil {
					if af.ExternalWorkflow != nil && af.ExternalWorkflow.Name == key.Name && af.ExternalWorkflow.Namespace == key.Namespace {
						af.ExternalWorkflow.DeepCopyInto(wf)
						return nil
					}
					return kerrors.NewNotFound(v1alpha1.SchemeGroupVersion.WithResource("workflow").GroupResource(), key.Name)
				}
				if err := cli.Get(ctx, key, obj); err != nil {
					return err
				}
				if err := af.authorCanRead(ctx, cli, key); err != nil {
					return err
				}
				af.ExternalWorkflow = obj.(*wfTypesv1alpha1.Workflow)
				return nil
			}
			return cli.Get(ctx, key, obj)
		},
	}
}

// authorCanRead refuses a Workflow the Application's author may not get. The controller reads it
// with its own identity, from its cache, where impersonation does not reach, so with
// AuthenticateApplication on the author's access is asked for explicitly. Once per parse.
func (af *Appfile) authorCanRead(ctx context.Context, cli client.Client, key client.ObjectKey) error {
	if !utilfeature.DefaultMutableFeatureGate.Enabled(features.AuthenticateApplication) || af.app == nil ||
		(af.ExternalWorkflow != nil && af.ExternalWorkflow.Namespace == key.Namespace && af.ExternalWorkflow.Name == key.Name) {
		return nil
	}
	author := auth.UserInfoOf(auth.GetUserInfoInAnnotation(&af.app.ObjectMeta))
	allowed, err := auth.UserCan(ctx, cli, author, authorizationv1.ResourceAttributes{
		Verb: "get", Group: wfTypesv1alpha1.SchemeGroupVersion.Group, Version: wfTypesv1alpha1.SchemeGroupVersion.Version,
		Resource: "workflows", Namespace: key.Namespace, Name: key.Name,
	})
	if err != nil {
		return fmt.Errorf("cannot check whether %q may read Workflow %q: %w", author.Username, key.String(), err)
	}
	if !allowed {
		return fmt.Errorf("cannot read Workflow %q: user %q may not get it", key.String(), author.Username)
	}
	return nil
}

// PolicyClient cache retrieved policy if ApplicationRevision not exists in appfile
// else use the policy in ApplicationRevision
func (af *Appfile) PolicyClient(cli client.Client) client.Client {
	return velaclient.DelegatingHandlerClient{
		Client: cli,
		Getter: func(ctx context.Context, key client.ObjectKey, obj client.Object, _ ...client.GetOption) error {
			if po, ok := obj.(*v1alpha1.Policy); ok {
				if af.AppRevision != nil {
					if p, found := af.ExternalPolicies[key.String()]; found {
						p.DeepCopyInto(po)
						return nil
					}
					return kerrors.NewNotFound(v1alpha1.SchemeGroupVersion.WithResource("policy").GroupResource(), key.Name)
				}
				if err := cli.Get(ctx, key, obj); err != nil {
					return err
				}
				af.ExternalPolicies[key.String()] = obj.(*v1alpha1.Policy)
				return nil
			}
			return cli.Get(ctx, key, obj)
		},
	}
}

// LoadDynamicComponent for ref-objects typed components, this function will load referred objects from stored revisions
func (af *Appfile) LoadDynamicComponent(ctx context.Context, cli client.Client, comp *common.ApplicationComponent) (*common.ApplicationComponent, error) {
	if comp.Type != v1alpha1.RefObjectsComponentType {
		return comp, nil
	}
	_comp := comp.DeepCopy()
	spec := &v1alpha1.RefObjectsComponentSpec{}
	if err := json.Unmarshal(comp.Properties.Raw, spec); err != nil {
		return nil, errors.Wrapf(err, "invalid ref-objects component properties")
	}
	var uns []*unstructured.Unstructured
	ctx = auth.ContextWithUserInfo(ctx, af.app)
	for _, selector := range spec.Objects {
		objs, err := component.SelectRefObjectsForDispatch(ctx, component.ReferredObjectsDelegatingClient(cli, af.ReferredObjects), af.Namespace, comp.Name, selector)
		if err != nil {
			return nil, errors.Wrapf(err, "failed to select objects from referred objects in revision storage")
		}
		uns = component.AppendUnstructuredObjects(uns, objs...)
	}
	// nolint
	for _, url := range spec.URLs {
		objs := slices.Filter(af.ReferredObjects, func(obj *unstructured.Unstructured) bool {
			return obj.GetAnnotations() != nil && obj.GetAnnotations()[oam.AnnotationResourceURL] == url
		})
		uns = component.AppendUnstructuredObjects(uns, objs...)
	}
	refObjs, err := component.ConvertUnstructuredsToReferredObjects(uns)
	if err != nil {
		return nil, errors.Wrapf(err, "failed to marshal referred object")
	}
	bs, err := json.Marshal(&common.ReferredObjectList{Objects: refObjs})
	if err != nil {
		return nil, errors.Wrapf(err, "failed to marshal loaded ref-objects")
	}
	_comp.Properties = &runtime.RawExtension{Raw: bs}
	return _comp, nil
}
