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
	"fmt"
	"strings"

	wfv1alpha1 "github.com/kubevela/pkg/apis/oam/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	apitypes "k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation/field"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1alpha1"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/appfile"
	velacache "github.com/oam-dev/kubevela/pkg/cache"
	"github.com/oam-dev/kubevela/pkg/definition/nsrestrict"
	"github.com/oam-dev/kubevela/pkg/features"
	"github.com/oam-dev/kubevela/pkg/oam"
	oamutil "github.com/oam-dev/kubevela/pkg/oam/util"
	"github.com/oam-dev/kubevela/pkg/workflow/step"
)

// ValidateDefinitionRestrictions rejects an Application that uses a definition
// restricted to other namespaces, or that would put its namespace over a quota.
// The warnings it returns are quotas asking to be flagged before they refuse.
//
// Admission is the only place either is enforced, on update as well as create, so
// an Application admitted before a restriction keeps reconciling but is frozen.
//
// Costs a Get per definition type, and a namespace List per type a quota governs.
func (h *ValidatingHandler) ValidateDefinitionRestrictions(ctx context.Context, app, oldApp *v1beta1.Application) (field.ErrorList, []string) {
	return h.checkDefinitionRestrictions(ctx, app, oldApp, true)
}

// RestrictionViolations lists the definitions app uses, however it reaches them, that are
// restricted to other namespaces. The controller reports them on an Application admission let
// through; quotas, a budget for new uses, are left out.
func RestrictionViolations(ctx context.Context, cli client.Client, app *v1beta1.Application) field.ErrorList {
	errs, _ := (&ValidatingHandler{Client: cli}).checkDefinitionRestrictions(ctx, app, nil, false)
	return errs
}

func (h *ValidatingHandler) checkDefinitionRestrictions(ctx context.Context, app, oldApp *v1beta1.Application, quotas bool) (field.ErrorList, []string) {
	if !utilfeature.DefaultMutableFeatureGate.Enabled(features.RestrictDefinitionNamespaces) {
		return nil, nil
	}

	c := &restrictionCheck{
		h:      h,
		ctx:    ctx,
		defCtx: oamutil.SetNamespaceInCtx(ctx, app.Namespace),
		app:    app,
		oldApp: oldApp,
		quotas: quotas,
	}
	usage := collectDefinitionUsage(app)

	components := c.checkComponents(usage.componentTypes)
	traits := c.checkTraits(usage.traitTypes)
	for defType, indices := range usage.policyTypes {
		c.checkDefinition(defType, func() client.Object { return &v1beta1.PolicyDefinition{} },
			policyTypePaths(indices))
	}
	for defType, locations := range usage.workflowStepTypes {
		// A builtin step has no definition to restrict.
		if step.IsBuiltinWorkflowStepType(defType) {
			continue
		}
		c.checkDefinition(defType, func() client.Object { return &v1beta1.WorkflowStepDefinition{} },
			workflowStepTypePaths(locations))
	}
	for defType, indices := range usage.sourceTypes {
		c.checkDefinition(defType, func() client.Object { return &v1beta1.SourceDefinition{} },
			sourceTypePaths(indices))
	}
	r := indirectReach(ctx, h.Client, app)
	c.external = r.external
	for _, u := range r.unreadable {
		c.unevaluable([]*field.Path{u.path}, u.err)
	}
	for _, use := range r.uses {
		def := c.checkDefinition(use.defType, use.newDef, []*field.Path{use.path})
		switch use.usage {
		case velacache.UsageComponent:
			components.add(def, baseDefinitionName(use.defType), []*field.Path{use.path})
		case velacache.UsageTrait:
			traits.add(def, baseDefinitionName(use.defType), []*field.Path{use.path})
		}
	}
	if c.quotas {
		components.each(func(def client.Object, name string, paths []*field.Path) {
			c.checkQuota(def, velacache.UsageComponent, name, paths)
		})
		traits.each(func(def client.Object, name string, paths []*field.Path) {
			c.checkQuota(def, velacache.UsageTrait, name, paths)
		})
	}

	return c.errs, c.warnings
}

// ValidatePolicyPatchTypes refuses a component or trait type that an override or env-binding
// policy gives as an expression, inline or in a Policy object a deploy step loads. The render
// substitutes it before it uses the type, so every check here would judge the expression's text
// and not the definition it becomes.
func (h *ValidatingHandler) ValidatePolicyPatchTypes(ctx context.Context, app *v1beta1.Application) field.ErrorList {
	return indirectReach(ctx, h.Client, app).expressions
}

// indirectUse is a definition an Application reaches other than by naming it inline.
type indirectUse struct {
	defType string
	newDef  func() client.Object
	path    *field.Path
	// usage is the quota a use counts against: velacache.UsageComponent or UsageTrait, or
	// empty for a kind quotas do not cover.
	usage string
}

// referencedObject is a Workflow or Policy object an Application reads through a reference.
type referencedObject struct {
	kind, resource, namespace, name string
	path                            *field.Path
}

// unreadableReference is a reference whose object could not be read, so what it brings in is
// unknown.
type unreadableReference struct {
	path *field.Path
	err  error
}

// reach is what an Application uses beyond what it names inline.
type reach struct {
	uses       []indirectUse
	objects    []referencedObject
	unreadable []unreadableReference
	// expressions are the types a policy patch gives as an expression. They name no definition
	// until the render substitutes them, so no check could judge them; they are refused instead.
	expressions field.ErrorList
	// external are the component and trait uses set by Policy objects a deploy step loads, once
	// per Policy however many steps load it, as the render loads it once. The Application's spec
	// does not show them, so a quota count has to add them.
	external []indirectUse
	// loaded are the Policy objects whose uses are in external.
	loaded map[string]bool
}

// indirectReach lists the definitions the renderer will use that the spec does not name inline,
// each at the field that brings it in: component types and traits an override or env-binding
// policy sets, the steps of the Workflow spec.workflow.ref names, and the Policy objects a deploy
// step loads by name, with what those set. It reads the referenced objects as the controller
// does, and lists them, so a caller can check the requester may read them too.
func indirectReach(ctx context.Context, cli client.Reader, app *v1beta1.Application) reach {
	var r reach
	inline := map[string]bool{}
	for i, policy := range app.Spec.Policies {
		inline[policy.Name] = true
		r.addPolicy(policy.Type, policy.Properties, field.NewPath("spec", "policies").Index(i).Child("properties"))
	}
	if wf := app.Spec.Workflow; wf != nil {
		steps := field.NewPath("spec", "workflow", "steps")
		for i, s := range wf.Steps {
			r.addDeployPolicies(ctx, cli, app.Namespace, inline, s, stepPolicyPath(steps.Index(i)))
		}
		if wf.Ref != "" {
			ref := field.NewPath("spec", "workflow", "ref")
			refWorkflow, err := step.GetRefWorkflow(ctx, cli, app.Namespace, wf.Ref)
			switch {
			case errors.IsNotFound(err):
				// the render reports a Workflow that is not there
			case err != nil:
				r.unreadable = append(r.unreadable, unreadableReference{ref, fmt.Errorf("cannot read Workflow %q to check the definitions its steps use: %w", wf.Ref, err)})
			default:
				r.objects = append(r.objects, referencedObject{"Workflow", "workflows", refWorkflow.Namespace, refWorkflow.Name, ref})
				for _, s := range refWorkflow.Steps {
					for _, t := range append([]string{s.Type}, subStepTypes(s)...) {
						if !step.IsBuiltinWorkflowStepType(t) {
							r.uses = append(r.uses, indirectUse{t, newWorkflowStepDefinition, ref, ""})
						}
					}
					r.addDeployPolicies(ctx, cli, app.Namespace, inline, s, func(int, int) *field.Path { return ref })
				}
			}
		}
	}
	return r
}

// addPolicy adds the component types and traits a policy of type policyType sets, if it is one
// that patches components: an override, or an env-binding through each env's patch. path is the
// policy's properties.
func (r *reach) addPolicy(policyType string, properties *runtime.RawExtension, path *field.Path) {
	switch policyType {
	case v1alpha1.OverridePolicyType:
		r.addOverride(properties, path)
	case v1alpha1.EnvBindingPolicyType:
		r.addEnvBinding(properties, path)
	}
}

// addOverride adds the component types and traits an override policy's properties set.
//
// The properties are read as plain JSON rather than as the policy's type: with expressions on,
// any field may hold one, and a typed read would fail on it and leave every type in the policy
// unchecked.
func (r *reach) addOverride(properties *runtime.RawExtension, path *field.Path) {
	spec, ok := decodeProperties(properties)
	if !ok {
		return
	}
	for _, f := range velacache.FieldsNamed(spec, "components") {
		r.addPatches(f.Value, path.Child(f.Key))
	}
}

// addEnvBinding adds the component types and traits an env-binding policy's envs patch in. The
// deploy2env step swaps them in as an override does.
func (r *reach) addEnvBinding(properties *runtime.RawExtension, path *field.Path) {
	spec, ok := decodeProperties(properties)
	if !ok {
		return
	}
	for _, f := range velacache.FieldsNamed(spec, "envs") {
		envs := path.Child(f.Key)
		list, _ := r.patchList(f.Value, envs)
		for i, e := range list {
			env, _ := r.patchObject(e, envs.Index(i))
			for _, p := range velacache.FieldsNamed(env, "patch") {
				at := envs.Index(i).Child(p.Key)
				patch, _ := r.patchObject(p.Value, at)
				for _, c := range velacache.FieldsNamed(patch, "components") {
					r.addPatches(c.Value, at.Child(c.Key))
				}
			}
		}
	}
}

// addPatches adds the component types and traits a list of component patches sets.
func (r *reach) addPatches(v interface{}, components *field.Path) {
	list, _ := r.patchList(v, components)
	for j, c := range list {
		comp, _ := r.patchObject(c, components.Index(j))
		for _, t := range velacache.FieldsNamed(comp, "type") {
			if typ, ok := t.Value.(string); ok && typ != "" {
				r.addType(indirectUse{typ, newComponentDefinition, components.Index(j).Child(t.Key), velacache.UsageComponent})
			}
		}
		for _, tf := range velacache.FieldsNamed(comp, "traits") {
			traits := components.Index(j).Child(tf.Key)
			traitList, _ := r.patchList(tf.Value, traits)
			for k, tv := range traitList {
				tr, _ := r.patchObject(tv, traits.Index(k))
				if velacache.Disabled(tr) {
					continue // removes the trait, or adds nothing: the render never uses its type
				}
				for _, t := range velacache.FieldsNamed(tr, "type") {
					if typ, ok := t.Value.(string); ok && typ != "" {
						r.addType(indirectUse{typ, newTraitDefinition, traits.Index(k).Child(t.Key), velacache.UsageTrait})
					}
				}
			}
		}
	}
}

// decodeProperties reads a policy's properties as plain JSON. Properties that do not decode are
// left to the policy's own validation.
func decodeProperties(properties *runtime.RawExtension) (map[string]interface{}, bool) {
	if properties == nil {
		return nil, false
	}
	var spec map[string]interface{}
	if err := json.Unmarshal(properties.Raw, &spec); err != nil {
		return nil, false
	}
	return spec, true
}

// patchList reads v, a part of a patch that holds the types it sets, as a list. Given as an
// expression it is refused: the types in it are only known once the render substitutes it.
func (r *reach) patchList(v interface{}, path *field.Path) ([]interface{}, bool) {
	list, ok := v.([]interface{})
	if !ok {
		r.refuseExpression(v, path)
	}
	return list, ok
}

// patchObject is patchList for a part that is an object.
func (r *reach) patchObject(v interface{}, path *field.Path) (map[string]interface{}, bool) {
	obj, ok := v.(map[string]interface{})
	if !ok {
		r.refuseExpression(v, path)
	}
	return obj, ok
}

// refuseExpression refuses v at path if it is an expression. Anything else of the wrong shape is
// left to the policy's own validation.
func (r *reach) refuseExpression(v interface{}, path *field.Path) {
	if s, ok := v.(string); ok && strings.Contains(s, "$(") {
		r.expressions = append(r.expressions, field.Invalid(path, s,
			"cannot be an expression: the definition types it sets must be written out"))
	}
}

// addType adds a type a policy patch sets, or, if it is an expression, refuses it.
func (r *reach) addType(use indirectUse) {
	if strings.Contains(use.defType, "$(") {
		r.expressions = append(r.expressions, field.Invalid(use.path, use.defType,
			"a definition type cannot be an expression; name the definition"))
		return
	}
	r.uses = append(r.uses, use)
}

// addDeployPolicies adds the Policy objects a deploy step, or its sub-steps, loads by name: the
// names not declared inline, read from the Application's namespace as the controller reads them.
// pathOf gives the field the name at index j of sub-step sub (-1 for the step itself) is reported at.
func (r *reach) addDeployPolicies(ctx context.Context, cli client.Reader, namespace string, inline map[string]bool,
	s wfv1alpha1.WorkflowStep, pathOf func(sub, j int) *field.Path) {
	steps := append([]wfv1alpha1.WorkflowStepBase{s.WorkflowStepBase}, s.SubSteps...)
	for k, st := range steps {
		if st.Type != step.DeployWorkflowStep || st.Properties == nil {
			continue
		}
		props := struct {
			Policies []interface{} `json:"policies"`
		}{}
		if err := json.Unmarshal(st.Properties.Raw, &props); err != nil {
			continue // the step's own validation reports it
		}
		for j, entry := range props.Policies {
			name, ok := entry.(string)
			if !ok || inline[name] || strings.Contains(name, "$(") {
				continue // an expression is resolved at render
			}
			path := pathOf(k-1, j)
			po := &v1alpha1.Policy{}
			switch err := cli.Get(ctx, client.ObjectKey{Namespace: namespace, Name: name}, po); {
			case errors.IsNotFound(err):
				continue // the render reports a Policy that is not there
			case err != nil:
				r.unreadable = append(r.unreadable, unreadableReference{path, fmt.Errorf("cannot read Policy %q to check the definition it uses: %w", name, err)})
				continue
			}
			r.objects = append(r.objects, referencedObject{"Policy", "policies", namespace, name, path})
			r.uses = append(r.uses, indirectUse{po.Type, newPolicyDefinition, path, ""})
			before, beforeExpressions := len(r.uses), len(r.expressions)
			r.addPolicy(po.Type, po.Properties, path)
			// An external policy's fields are reported at the reference that loads it.
			for k := before; k < len(r.uses); k++ {
				r.uses[k].path = path
			}
			if !r.loaded[name] {
				if r.loaded == nil {
					r.loaded = map[string]bool{}
				}
				r.loaded[name] = true
				r.external = append(r.external, r.uses[before:]...)
			}
			for k := beforeExpressions; k < len(r.expressions); k++ {
				r.expressions[k].Field = path.String()
			}
		}
	}
}

// stepPolicyPath reports a deploy policy at the step, or sub-step, that names it.
func stepPolicyPath(step *field.Path) func(sub, j int) *field.Path {
	return func(sub, j int) *field.Path {
		at := step
		if sub >= 0 {
			at = at.Child("subSteps").Index(sub)
		}
		return at.Child("properties", "policies").Index(j)
	}
}

func newComponentDefinition() client.Object    { return &v1beta1.ComponentDefinition{} }
func newTraitDefinition() client.Object        { return &v1beta1.TraitDefinition{} }
func newPolicyDefinition() client.Object       { return &v1beta1.PolicyDefinition{} }
func newWorkflowStepDefinition() client.Object { return &v1beta1.WorkflowStepDefinition{} }

func subStepTypes(s wfv1alpha1.WorkflowStep) []string {
	var types []string
	for _, sub := range s.SubSteps {
		types = append(types, sub.Type)
	}
	return types
}

// restrictionCheck holds what one request's checks share: the namespace labels,
// read at most once, and the errors and warnings they accumulate.
type restrictionCheck struct {
	h      *ValidatingHandler
	ctx    context.Context
	defCtx context.Context
	app    *v1beta1.Application
	// oldApp is what this Application looked like before, or nil on create.
	oldApp *v1beta1.Application
	// quotas says whether quotas are checked as well as restrictions.
	quotas bool
	// external are app's uses through Policy objects, which a quota counts as well.
	external []indirectUse
	// policySet is what the namespace's Policy objects set, read at most once per request
	// however many quotas apply.
	policySet    map[string]bool
	policySetErr error
	policyRead   bool

	errs     field.ErrorList
	warnings []string

	nsLabels      map[string]string
	nsAnnotations map[string]string
	nsErr         error
	nsLoaded      bool
}

// checkComponents enforces the restriction on each component type, and groups the uses
// by definition for the quota.
func (c *restrictionCheck) checkComponents(componentTypes map[string][]int) *usageGroup {
	byName := newUsageGroup()
	for defType, indices := range componentTypes {
		used := componentTypePaths(indices)
		def := c.checkDefinition(defType, func() client.Object { return &v1beta1.ComponentDefinition{} }, used)
		byName.add(def, baseDefinitionName(defType), used)
	}
	return byName
}

// checkTraits does the same for traits, which carry their own budget: a component
// type and a trait type may share a name without sharing a quota.
func (c *restrictionCheck) checkTraits(traitTypes map[string][][2]int) *usageGroup {
	byName := newUsageGroup()
	for defType, locations := range traitTypes {
		used := traitTypePaths(locations)
		def := c.checkDefinition(defType, func() client.Object { return &v1beta1.TraitDefinition{} }, used)
		byName.add(def, baseDefinitionName(defType), used)
	}
	return byName
}

// usageGroup gathers the places one definition was used. webservice and
// webservice@v1 name one definition, so they share a budget: one count, one
// warning, and a refusal at every path that contributed.
type usageGroup struct {
	defs  map[string]client.Object
	paths map[string][]*field.Path
	order []string
}

func newUsageGroup() *usageGroup {
	return &usageGroup{defs: map[string]client.Object{}, paths: map[string][]*field.Path{}}
}

// add ignores a nil definition, which is one unreadable or already refused.
func (g *usageGroup) add(def client.Object, name string, paths []*field.Path) {
	if def == nil {
		return
	}
	if _, seen := g.defs[name]; !seen {
		g.order = append(g.order, name)
	}
	g.defs[name] = def
	g.paths[name] = append(g.paths[name], paths...)
}

func (g *usageGroup) each(fn func(def client.Object, name string, paths []*field.Path)) {
	for _, name := range g.order {
		fn(g.defs[name], name, g.paths[name])
	}
}

// checkDefinition enforces the namespace restriction and hands the definition back,
// so a caller that needs more from it does not fetch it twice. It returns nil when
// the definition is unreadable or already refused.
func (c *restrictionCheck) checkDefinition(defType string, newDef func() client.Object, paths []*field.Path) client.Object {
	// Read the definition itself, never a DefinitionRevision: webservice@v1 names
	// the definition "webservice" rendered from a frozen revision, so strip the pin
	// and the current restriction applies, whatever revision is pinned.
	//
	// The cached client, so a restriction written moments ago may not be visible.
	// Definitions are cached for the controller already, which makes this free; an
	// uncached read would cost an API call per type on every admission.
	name := baseDefinitionName(defType)
	def := newDef()
	err := oamutil.GetDefinition(c.defCtx, c.h.Client, def, name)
	if errors.IsNotFound(err) {
		// A crate's definition is installed under a name derived from crate, version and
		// name, which the type may give in full or by its bare name.
		if resolved, rerr := appfile.ResolveCrateType(c.defCtx, c.h.Client, name, capTypeOf(def)); rerr == nil && resolved != name {
			def = newDef()
			err = oamutil.GetDefinition(c.defCtx, c.h.Client, def, resolved)
		}
	}
	if err != nil {
		if errors.IsNotFound(err) {
			// ValidateComponents reports a missing definition, and better.
			return nil
		}
		// Anything else leaves the restrictions unread, and an unread restriction
		// is not an absent one. Refuse, as a retryable failure.
		klog.Errorf("Failed to load %s %q to check its restrictions: %v", nsrestrict.KindOf(def), name, err)
		c.unevaluable(paths, fmt.Errorf("cannot read %s %q to check its restrictions: %w",
			nsrestrict.KindOf(def), name, err))
		return nil
	}

	var labels map[string]string
	if nsrestrict.NeedsNamespaceLabels(def, c.app.Namespace) {
		var err error
		if labels, err = c.namespaceLabels(); err != nil {
			c.unevaluable(paths, fmt.Errorf(
				"cannot evaluate the namespace restriction on %s %q: reading namespace %q: %w",
				nsrestrict.KindOf(def), name, c.app.Namespace, err))
			return nil
		}
	}

	if err := nsrestrict.Check(def, c.app.Namespace, labels); err != nil {
		// The operator gets the patterns, through the log. The Application's author
		// gets only that the definition is restricted.
		klog.Infof("Denied %s %q to Application %q in namespace %q: allowed for %s",
			nsrestrict.KindOf(def), name, c.app.Name, c.app.Namespace, nsrestrict.Describe(def))
		c.forbid(paths, err.Error())
		return nil
	}
	return def
}

// checkQuota counts the namespace's uses of a definition against its quota. name is
// the definition's, pin already stripped, and kind says what is being counted.
func (c *restrictionCheck) checkQuota(def client.Object, kind, name string, paths []*field.Path) {
	var labels map[string]string
	if nsrestrict.QuotaNeedsNamespaceLabels(def, c.app.Namespace) {
		var err error
		if labels, err = c.namespaceLabels(); err != nil {
			c.unevaluable(paths, fmt.Errorf(
				"cannot evaluate the quota on %s %q: reading namespace %q: %w",
				nsrestrict.KindOf(def), name, c.app.Namespace, err))
			return
		}
	}
	quota := nsrestrict.QuotaFor(def, c.app.Namespace, labels)
	if quota == nil {
		return
	}

	// Checked once a quota is known to apply, so a definition without one still
	// costs no namespace read, and before the count, so an exempt namespace costs
	// no list either. Logged because the opt-out is meant to be temporary, and one
	// left in place should be findable.
	// An unreadable namespace leaves the quota in force rather than refusing the
	// Application: the opt-out only ever relaxes, so losing it errs towards the
	// limit holding, which is the safe direction and costs nobody an outage.
	annotations, _ := c.namespaceAnnotations()
	if nsrestrict.QuotaExempt(annotations) {
		klog.Infof("Namespace %q is annotated %s=true, so the quota on %s %q is not applied to Application %q",
			c.app.Namespace, oam.AnnotationQuotaExempt, nsrestrict.KindOf(def), name, c.app.Name)
		return
	}

	reader, indexed := c.h.quotaReader()
	if !c.policyRead {
		// From the cache, which holds every Policy object: they are not sharded.
		c.policySet, c.policySetErr = setByPolicies(c.ctx, c.h.Client, c.app.Namespace)
		c.policyRead = true
	}
	countErr := c.policySetErr
	var existing int
	if countErr == nil {
		existing, countErr = countUsageWith(c.ctx, reader, c.h.Client, indexed, c.policySet[velacache.UsageKey(kind, name)],
			c.app.Namespace, kind, name, c.app.Name) // excluding itself, or an edit fails its own quota
	}
	if countErr != nil {
		klog.Errorf("Failed to count uses of %q in namespace %q for its quota: %v", name, c.app.Namespace, countErr)
		c.unevaluable(paths, fmt.Errorf(
			"cannot evaluate the quota on %s %q: counting its use in namespace %q: %w",
			nsrestrict.KindOf(def), name, c.app.Namespace, countErr))
		return
	}
	incoming := usageInApp(c.app, kind, name) + externalUsage(c.external, kind, name)
	total := existing + incoming

	// No transaction, so concurrent creates can each pass a limit they jointly
	// breach. This blocks a request; it does not guarantee the ceiling.
	refuse, warn := nsrestrict.ExceedsQuota(quota, total)

	// A namespace already over its quota, because the quota was lowered under it,
	// still has to be drainable. An edit that does not add to this Application's
	// own use is admitted and flagged, or the only way back under a new limit
	// would be deleting whole Applications.
	if refuse && c.oldApp != nil && incoming <= c.usageInStoredApp(c.oldApp, kind, name) {
		// The operator hears about it either way: a namespace being drained is
		// worth seeing. The author only does if the quota asked for warnings at
		// all, since a limit on its own means silence until something is refused.
		klog.Infof("Namespace %q is over the quota on %s %q at %d of %d, and this change to Application %q does not add to it",
			c.app.Namespace, nsrestrict.KindOf(def), name, total, *quota.Limit, c.app.Name)
		if quota.Warn != nil {
			c.warnings = append(c.warnings, quotaDrainWarning(kind, name, c.app.Namespace, total, *quota.Limit))
		}
		return
	}

	switch {
	case refuse:
		// The author gets the namespace and the type, which is what they can act
		// on. The counts go to the operator, as the restriction patterns do.
		// ExceedsQuota refuses only against a ceiling, so Limit is set.
		klog.Infof("Denied %s %q to Application %q: namespace %q allows %d and this would make %d",
			nsrestrict.KindOf(def), name, c.app.Name, c.app.Namespace, *quota.Limit, total)
		c.forbid(paths, fmt.Sprintf("this would exceed the quota for %s type %q in namespace %q",
			kind, name, c.app.Namespace))
	case warn:
		c.warnings = append(c.warnings, quotaWarning(kind, name, c.app.Namespace, total, quota))
	}
}

// usageInStoredApp counts a definition's occurrences in app as it is stored, through the Policy
// objects it loads as well as its spec.
func (c *restrictionCheck) usageInStoredApp(app *v1beta1.Application, kind, name string) int {
	return usageInApp(app, kind, name) + externalUsage(indirectReach(c.ctx, c.h.Client, app).external, kind, name)
}

// namespaceLabels reads the Application's namespace, once per request. A
// restriction by name never asks for it, and so costs no extra API call.
func (c *restrictionCheck) namespaceLabels() (map[string]string, error) {
	if err := c.loadNamespace(); err != nil {
		return nil, err
	}
	return c.nsLabels, nil
}

// namespaceAnnotations reads the same Namespace, for the quota opt-out.
func (c *restrictionCheck) namespaceAnnotations() (map[string]string, error) {
	if err := c.loadNamespace(); err != nil {
		return nil, err
	}
	return c.nsAnnotations, nil
}

func (c *restrictionCheck) loadNamespace() error {
	if c.nsLoaded {
		return c.nsErr
	}
	c.nsLoaded = true
	ns := &corev1.Namespace{}
	if err := c.h.namespaceReader().Get(c.ctx, apitypes.NamespacedName{Name: c.app.Namespace}, ns); err != nil {
		klog.Errorf("Failed to read namespace %q to check a definition's restrictions: %v", c.app.Namespace, err)
		c.nsErr = err
		return err
	}
	// An empty map still matches a selector that requires nothing; nil, returned
	// above on error, matches none.
	c.nsLabels, c.nsAnnotations = ns.Labels, ns.Annotations
	if c.nsLabels == nil {
		c.nsLabels = map[string]string{}
	}
	return nil
}

// forbid records a policy violation at every path the definition was used at.
func (c *restrictionCheck) forbid(paths []*field.Path, detail string) {
	for _, p := range paths {
		c.errs = append(c.errs, field.Forbidden(p, detail))
	}
}

// unevaluable refuses the Application for a server-side failure, which is worth a
// retry rather than a policy violation to fix.
func (c *restrictionCheck) unevaluable(paths []*field.Path, err error) {
	for _, p := range paths {
		c.errs = append(c.errs, field.InternalError(p, err))
	}
}

// quotaWarning says where a namespace stands against a quota, naming the type as
// the refusal does and labelling each number, as the ResourceQuota admission error
// does. kind is "component" or "trait".
func quotaWarning(kind, name, namespace string, total int, quota *common.NamespaceQuota) string {
	subject := fmt.Sprintf("%s type %q in namespace %q", kind, name, namespace)
	if quota.Limit != nil {
		// Only reached at or below the limit: above it the request is refused.
		if limit := int(*quota.Limit); total == limit {
			return fmt.Sprintf("%s is at its quota: used %d, limit %d; more uses will be refused", subject, total, limit)
		}
		return fmt.Sprintf("%s is near its quota: used %d, warn %d, limit %d", subject, total, *quota.Warn, *quota.Limit)
	}
	state := "at"
	if total > int(*quota.Warn) {
		state = "over"
	}
	return fmt.Sprintf("%s is %s its warn level: used %d, warn %d, no limit", subject, state, total, *quota.Warn)
}

// quotaDrainWarning flags an edit admitted in a namespace that is already over its
// limit, because the edit does not add to it.
func quotaDrainWarning(kind, name, namespace string, total int, limit int32) string {
	return fmt.Sprintf("%s type %q in namespace %q is over its quota: used %d, limit %d; edit allowed, adds no uses",
		kind, name, namespace, total, limit)
}

func componentTypePaths(indices []int) []*field.Path {
	paths := make([]*field.Path, 0, len(indices))
	for _, idx := range indices {
		paths = append(paths, field.NewPath("spec", "components").Index(idx).Child("type"))
	}
	return paths
}

func traitTypePaths(locations [][2]int) []*field.Path {
	paths := make([]*field.Path, 0, len(locations))
	for _, loc := range locations {
		paths = append(paths,
			field.NewPath("spec", "components").Index(loc[0]).Child("traits").Index(loc[1]).Child("type"))
	}
	return paths
}

func policyTypePaths(indices []int) []*field.Path {
	paths := make([]*field.Path, 0, len(indices))
	for _, idx := range indices {
		paths = append(paths, field.NewPath("spec", "policies").Index(idx).Child("type"))
	}
	return paths
}

func workflowStepTypePaths(locations []workflowStepLocation) []*field.Path {
	paths := make([]*field.Path, 0, len(locations))
	for _, loc := range locations {
		paths = append(paths, getWorkflowStepFieldPath(loc))
	}
	return paths
}

func sourceTypePaths(indices []int) []*field.Path {
	paths := make([]*field.Path, 0, len(indices))
	for _, idx := range indices {
		paths = append(paths, field.NewPath("spec", "sources").Index(idx).Child("type"))
	}
	return paths
}

// namespaceReader prefers the uncached reader, so a single lookup does not pull
// every Namespace into the controller's cache.
func (h *ValidatingHandler) namespaceReader() client.Reader {
	if h.APIReader != nil {
		return h.APIReader
	}
	return h.Client
}

// capTypeOf is the capability type ResolveCrateType resolves a definition kind as.
func capTypeOf(def client.Object) types.CapType {
	switch def.(type) {
	case *v1beta1.TraitDefinition:
		return types.TypeTrait
	case *v1beta1.PolicyDefinition:
		return types.TypePolicy
	case *v1beta1.WorkflowStepDefinition:
		return types.TypeWorkflowStep
	case *v1beta1.SourceDefinition:
		return types.TypeSource
	default:
		return types.TypeComponentDefinition
	}
}
