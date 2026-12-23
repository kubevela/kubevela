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

	"cuelang.org/go/cue"
	"github.com/jeremywohl/flatten/v2"
	"github.com/kubevela/workflow/pkg/cue/model/value"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	"k8s.io/klog/v2"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"

	cueutils "github.com/oam-dev/kubevela/pkg/cue"
	// Use WorkloadCompiler instead of the upstream cuex.DefaultCompiler.
	// The upstream DefaultCompiler does not include provider packages like
	// "vela/helm". Component templates (e.g., helmchart) import these packages,
	// so CUE compilation fails with "field not found: parameter" when validated
	// against a compiler that lacks them. WorkloadCompiler includes both upstream
	// packages (base64, http, kube, cueext) and local provider packages (helm,
	// config) and is initialized lazily (no init-time kubeconfig dependency).
	velacuex "github.com/oam-dev/kubevela/pkg/cue/cuex"
	"github.com/oam-dev/kubevela/pkg/cue/cuex/providers/helm"
	"github.com/oam-dev/kubevela/pkg/cue/definition"
	"github.com/oam-dev/kubevela/pkg/cue/nesting"
	"github.com/oam-dev/kubevela/pkg/cue/upgrade"
	"github.com/oam-dev/kubevela/pkg/features"

	"github.com/pkg/errors"

	"github.com/kubevela/workflow/pkg/cue/process"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1alpha1"
	"github.com/oam-dev/kubevela/apis/types"
	velaprocess "github.com/oam-dev/kubevela/pkg/cue/process"
)

// renderContext is the context a component renders under: the Appfile's own, which descends from
// the request's, or the request's itself when the Appfile has none.
func renderContext(ctx, appfileCtx context.Context) context.Context {
	if appfileCtx != nil {
		return appfileCtx
	}
	return ctx
}

// ValidateCUESchematicAppfile validates CUE schematic workloads in an Appfile
func (p *Parser) ValidateCUESchematicAppfile(ctx context.Context, a *Appfile) error {
	// The client the controller's render asks whether a kind is namespaced.
	scopeCli := p.client
	placements, checkOutputs := admissionPlacements(a)

	for _, wl := range a.ParsedComponents {
		// The admission request is cancelled once the API server stops waiting for it.
		if err := ctx.Err(); err != nil {
			return err
		}
		// because helm & kube schematic has no CUE template
		// it only validates CUE schematic workload
		if wl.CapabilityCategory != types.CUECategory || wl.Type == v1alpha1.RefObjectsComponentType {
			continue
		}

		ctxData := GenerateContextDataFromAppFile(a, wl.Name)
		// Set dry-run mode so provider functions (e.g., helm.#Render) perform
		// client-only rendering instead of real cluster installs during validation.
		ctxData.Ctx = helm.WithDryRun(renderContext(ctx, ctxData.Ctx))
		// Covers every render this validation performs: the component's and
		// each of its traits'. Admission runs before any policy fills
		// context.custom, so a component output reading it is not concrete,
		// and the trait it is handed to as JSON could not marshal it.
		ctxData.Ctx = definition.WithValidationRender(ctxData.Ctx)

		if utilfeature.DefaultMutableFeatureGate.Enabled(features.EnableCueValidation) {
			err := p.ValidateComponentParams(ctxData, wl, a)
			if err != nil {
				return err
			}
		}

		// Collect workflow-supplied params for this component upfront
		workflowParams := getWorkflowAndPolicySuppliedParams(a)

		// Only augment if component has traits AND workflow supplies params (issue 7022)
		originalParams := wl.Params
		if len(wl.Traits) > 0 && len(workflowParams) > 0 {
			shouldSkip, augmented := p.augmentComponentParamsForValidation(wl, workflowParams, ctxData)
			if shouldSkip {
				// Component has complex validation that can't be handled, skip trait validation
				fmt.Printf("INFO: Skipping trait validation for component %q due to workflow-supplied parameters with complex validation\n", wl.Name)
				continue
			}
			wl.Params = augmented
		}

		pCtx, err := newValidationProcessContext(wl, ctxData)
		wl.Params = originalParams // Restore immediately

		if err != nil {
			return errors.WithMessagef(err, "cannot create the validation process context of app=%s in namespace=%s", a.Name, a.Namespace)
		}

		for _, tr := range wl.Traits {
			if tr.CapabilityCategory != types.CUECategory {
				continue
			}
			if tr.FullTemplate != nil &&
				tr.FullTemplate.TraitDefinition.Spec.Stage == v1beta1.PostDispatch {
				// Not rendered here, as it may read fields populated only at runtime.
				// Its parameters depend on none of them, so they are checked.
				if err := tr.ValidateParams(pCtx); err != nil {
					return errors.WithMessagef(err, "cannot evaluate trait %q", tr.Name)
				}
				continue
			}
			if err := tr.EvalContext(pCtx); err != nil {
				return errors.WithMessagef(err, "cannot evaluate trait %q", tr.Name)
			}
		}

		if checkOutputs {
			if err := confineAdmissionOutputs(pCtx, scopeCli, wl, placements); err != nil {
				return err
			}
		}
	}
	return nil
}

// ValidateComponentParams performs CUE‑level validation for a Component’s
// parameters and emits helpful, context‑rich errors.
//
// Flow
//  1. Assemble a synthetic CUE document (template + params + app context).
//  2. Compile it; if compilation fails, return the compiler error.
//  3. When the EnableCueValidation gate is on, ensure *all* non‑optional,
//     non‑defaulted parameters are provided—either in the Component.Params
//     block or as workflow‑step inputs.
//  4. Run cue.Value.Validate to enforce user‑supplied values against
//     template constraints.
func (p *Parser) ValidateComponentParams(ctxData velaprocess.ContextData, wl *Component, app *Appfile) error {
	// ---------------------------------------------------------------------
	// 1. Build synthetic CUE source
	// ---------------------------------------------------------------------
	ctx := validationContext(ctxData, wl)
	baseCtx, err := ctx.BaseContextFile()
	if err != nil {
		return errors.WithStack(err)
	}

	paramSnippet, err := cueParamBlock(wl.Params)
	if err != nil {
		return errors.WithMessagef(err, "component %q: invalid params", wl.Name)
	}

	// Apply the cue compatibility upgrades so that the render path applies
	templateStr, _ := upgrade.EnsureCueVersionCompatibility(wl.FullTemplate.TemplateStr, wl.Name, upgrade.ComponentKind, upgrade.TemplateAreaMain)
	baseCtx += contextCustomPlaceholders(templateStr)

	cueSrc := strings.Join([]string{
		renderTemplate(templateStr),
		paramSnippet,
		baseCtx,
	}, "\n")

	val, err := velacuex.WorkloadCompiler.Get().CompileString(ctx.GetCtx(), cueSrc)
	if err != nil {
		return errors.WithMessagef(err, "component %q: CUE compile error", wl.Name)
	}

	// ---------------------------------------------------------------------
	// 2. Strict required‑field enforcement (feature‑gated)
	// ---------------------------------------------------------------------
	if err := withoutContextDefaulted(enforceRequiredParams(val, wl.Params, app), contextDefaultedParams(templateStr)); err != nil {
		return errors.WithMessagef(err, "component %q", wl.Name)
	}

	// ---------------------------------------------------------------------
	// 3. Validate concrete values
	// ---------------------------------------------------------------------
	paramVal := val.LookupPath(value.FieldPath(velaprocess.ParameterFieldName))
	if err := paramVal.Validate(cue.Concrete(false)); err != nil {
		return errors.WithMessagef(err, "component %q: parameter constraint violation", wl.Name)
	}

	// ---------------------------------------------------------------------
	// 4. Reject undeclared parameters (feature-gated)
	// ---------------------------------------------------------------------
	if utilfeature.DefaultMutableFeatureGate.Enabled(features.ValidateUndeclaredParameters) {
		// Compile the template WITHOUT user params to get the pure schema.
		schemaSrc := strings.Join([]string{
			renderTemplate(templateStr),
			baseCtx,
		}, "\n")
		schemaRoot, schemaErr := velacuex.WorkloadCompiler.Get().CompileString(ctx.GetCtx(), schemaSrc)
		if schemaErr != nil {
			klog.V(4).Infof("component %q: skipping undeclared parameter check: schema compilation failed: %v", wl.Name, schemaErr)
		} else {
			paramSchema := schemaRoot.LookupPath(value.FieldPath(velaprocess.ParameterFieldName))
			undeclared := findUndeclaredFields(paramSchema, wl.Params, "")

			// Second pass: resolve conditional parameter declarations by
			// re-compiling with only the base-declared params so CUE
			// conditionals (e.g. if mode == "x" { field?: T }) evaluate.
			if len(undeclared) > 0 {
				baseDeclared := getDeclaredFieldNames(paramSchema)
				if len(baseDeclared) > 0 {
					filteredParams := make(map[string]any)
					for k, v := range wl.Params {
						if baseDeclared[k] {
							filteredParams[k] = v
						}
					}
					condSnippet, fErr := cueParamBlock(filteredParams)
					if fErr == nil {
						condSrc := strings.Join([]string{
							renderTemplate(templateStr),
							condSnippet,
							baseCtx,
						}, "\n")
						condRoot, condErr := velacuex.WorkloadCompiler.Get().CompileString(ctx.GetCtx(), condSrc)
						if condErr == nil {
							condSchema := condRoot.LookupPath(value.FieldPath(velaprocess.ParameterFieldName))
							undeclared = findUndeclaredFields(condSchema, wl.Params, "")
						}
					}
				}
			}

			if len(undeclared) > 0 {
				sort.Strings(undeclared)
				return errors.WithMessagef(
					fmt.Errorf("undeclared parameters: %s", strings.Join(undeclared, ",")),
					"component %q", wl.Name)
			}
		}
	}

	return nil
}

// checkUndeclaredParams verifies that every key in params is declared in the
// CUE parameter schema. Returns an error listing any undeclared field paths.
func checkUndeclaredParams(schema cue.Value, params map[string]any) error {
	if len(params) == 0 {
		return nil
	}
	undeclared := findUndeclaredFields(schema, params, "")
	if len(undeclared) > 0 {
		sort.Strings(undeclared)
		return fmt.Errorf("undeclared parameters: %s", strings.Join(undeclared, ","))
	}
	return nil
}

// findUndeclaredFields recursively walks the user-provided params and collects
// field paths that are not declared in the CUE schema (including optional fields).
func findUndeclaredFields(schema cue.Value, params map[string]any, prefix string) []string {
	// If the schema has a pattern constraint ([string]: T), all string-keyed
	// fields are valid at this level (e.g., labels?: [string]: string).
	if schema.LookupPath(cue.MakePath(cue.AnyString)).Exists() {
		return nil
	}

	// Collect declared field names from the schema (required + optional).
	declared := make(map[string]cue.Value)
	it, err := schema.Fields(cue.Optional(true), cue.Definitions(false), cue.Hidden(false))
	if err != nil {
		// Cannot enumerate schema fields; skip undeclared check at this level
		// to avoid false positives when field iteration fails.
		return nil
	}
	for it.Next() {
		declared[cueutils.GetSelectorLabel(it.Selector())] = it.Value()
	}

	var undeclared []string
	for key, val := range params {
		path := key
		if prefix != "" {
			path = prefix + "." + key
		}
		fieldSchema, ok := declared[key]
		if !ok {
			undeclared = append(undeclared, path)
			continue
		}
		// Recurse into nested structs.
		if nested, isMap := val.(map[string]any); isMap && fieldSchema.IncompleteKind() == cue.StructKind {
			undeclared = append(undeclared, findUndeclaredFields(fieldSchema, nested, path)...)
		}
		// Recurse into list elements that contain structs.
		if items, isList := val.([]any); isList && fieldSchema.IncompleteKind() == cue.ListKind {
			elemSchema := fieldSchema.LookupPath(cue.MakePath(cue.AnyIndex))
			if elemSchema.Exists() && elemSchema.IncompleteKind() == cue.StructKind {
				for i, item := range items {
					if nested, isMap := item.(map[string]any); isMap {
						elemPath := fmt.Sprintf("%s[%d]", path, i)
						undeclared = append(undeclared, findUndeclaredFields(elemSchema, nested, elemPath)...)
					}
				}
			}
		}
	}
	return undeclared
}

// getDeclaredFieldNames returns the set of top-level field names declared in
// the CUE schema (including optional fields).
func getDeclaredFieldNames(schema cue.Value) map[string]bool {
	declared := make(map[string]bool)
	it, err := schema.Fields(cue.Optional(true), cue.Definitions(false), cue.Hidden(false))
	if err != nil {
		return declared
	}
	for it.Next() {
		declared[cueutils.GetSelectorLabel(it.Selector())] = true
	}
	return declared
}

// cueParamBlock marshals the Params map into a `parameter:` block suitable
// for inclusion in a CUE document.
func cueParamBlock(params map[string]any) (string, error) {
	if len(params) == 0 {
		return velaprocess.ParameterFieldName + ": {}", nil
	}
	b, err := json.Marshal(params)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%s: %s", velaprocess.ParameterFieldName, string(b)), nil
}

// enforceRequiredParams checks that every required field declared in the
// template’s `parameter:` stanza is satisfied either directly (Params) or
// indirectly (workflow‑step inputs). It returns an error describing any
// missing keys.
func enforceRequiredParams(root cue.Value, params map[string]any, app *Appfile) error {
	requiredParams, err := requiredFields(root.LookupPath(value.FieldPath(velaprocess.ParameterFieldName)))
	if err != nil {
		return err
	}

	// filter out params that are initialized directly
	requiredParams, err = filterMissing(requiredParams, params)
	if err != nil {
		return err
	}

	// if there are still required params not initialized
	if len(requiredParams) > 0 {
		// collect params that are initialized in workflow steps
		wfInitParams := make(map[string]bool)
		for _, step := range app.WorkflowSteps {
			for _, in := range step.Inputs {
				wfInitParams[in.ParameterKey] = true
			}
		}

		// The keys an override policy supplies come from the same bounded walk admission uses;
		// flattening its properties would build every prefix of every key.
		for _, p := range app.Policies {
			for _, k := range OverridePolicyParamKeys(p) {
				wfInitParams[k] = true
			}
		}

		// collect required params that were not initialized even in workflow steps
		var missingParams []string
		for _, key := range requiredParams {
			if !wfInitParams[key] {
				missingParams = append(missingParams, key)
			}
		}

		if len(missingParams) > 0 {
			return &missingParamsError{names: missingParams}
		}
	}
	return nil
}

// missingParamsError names the required parameters an Application did not
// provide, so a caller can still tell which they were.
type missingParamsError struct{ names []string }

func (e *missingParamsError) Error() string {
	return fmt.Sprintf("missing parameters: %v", strings.Join(e.names, ","))
}

type overrideSpec struct {
	Components []struct {
		Properties map[string]any `json:"properties"`
	} `json:"components"`
}

// requiredFields returns the list of "parameter" fields that must be supplied
// by the caller.  Nested struct leaves are returned as dot-separated paths.
//
// Rules:
//   - A field with a trailing '?' is optional -> ignore
//   - A field that has a default (*value | …) is optional -> ignore
//   - Everything else is required.
//   - Traverses arbitrarily deep into structs.
func requiredFields(v cue.Value) ([]string, error) {
	var out []string
	err := collect("", v, &out)
	return out, err
}

func collect(prefix string, v cue.Value, out *[]string) error {
	// Only structs can contain nested required fields.
	if v.Kind() != cue.StructKind {
		return nil
	}
	it, err := v.Fields(
		cue.Optional(false),
		cue.Definitions(false),
		cue.Hidden(false),
	)
	if err != nil {
		return err
	}

	for it.Next() {
		// Skip fields that provide a default (*").
		if _, hasDef := it.Value().Default(); hasDef {
			continue
		}

		label := it.Selector().Unquoted()
		path := label
		if prefix != "" {
			path = prefix + "." + label
		}

		// Recurse if the value itself is a struct; otherwise record the leaf.
		if it.Value().Kind() == cue.StructKind {
			if err := collect(path, it.Value(), out); err != nil {
				return err
			}
		} else {
			*out = append(*out, path)
		}
	}
	return nil
}

// filterMissing removes every key that is already present in the provided map.
//
// It re‑uses the original slice’s backing array to avoid allocations.
func filterMissing(keys []string, provided map[string]any) ([]string, error) {
	flattenProvided, err := flatten.Flatten(provided, "", flatten.DotStyle)
	if err != nil {
		return nil, err
	}
	out := keys[:0]
	for _, k := range keys {
		if _, ok := flattenProvided[k]; !ok {
			out = append(out, k)
		}
	}
	return out, nil
}

// renderTemplate appends the placeholders expected by KubeVela’s template
// compiler so that the generated snippet is always syntactically complete.
func renderTemplate(tmpl string) string {
	return tmpl + `
context: _
parameter: _
`
}

// validationContext is the process context parameter validation compiles a
// component's template with. The template is compiled here rather than through
// EvalContext, so the definition it comes from is recorded here
// (pkg/oam/renderscope); without it providers would see no tier and confine a
// platform definition as a tenant one. The context is local to the
// validation, so nothing is restored.
func validationContext(ctxData velaprocess.ContextData, wl *Component) process.Context {
	ctx := velaprocess.NewContext(ctxData)
	withDefinitionScope(ctx, wl.FullTemplate, wl.Type)
	return ctx
}

func newValidationProcessContext(c *Component, ctxData velaprocess.ContextData) (process.Context, error) {
	baseHooks := []process.BaseHook{
		// add more hook funcs here to validate CUE base
	}
	auxiliaryHooks := []process.AuxiliaryHook{
		// add more hook funcs here to validate CUE auxiliaries
		validateAuxiliaryNameUnique(),
	}

	ctxData.BaseHooks = baseHooks
	ctxData.AuxiliaryHooks = auxiliaryHooks

	// Dry-run mode is already set on ctxData.Ctx by the caller
	// (ValidateCUESchematicAppfile) so provider functions use client-only rendering.
	pCtx := velaprocess.NewContext(ctxData)
	if err := c.EvalContext(pCtx); err != nil {
		return nil, errors.Wrapf(err, "evaluate base template app=%s in namespace=%s", ctxData.AppName, ctxData.Namespace)
	}
	return pCtx, nil
}

// validateAuxiliaryNameUnique validates the name of each outputs item which is
// called auxiliary in vela CUE-based DSL.
// Each capability definition can have arbitrary number of outputs and each
// outputs can have more than one auxiliaries.
// Auxiliaries can be referenced by other cap's template to pass data
// within a workload, so their names must be unique.
func validateAuxiliaryNameUnique() process.AuxiliaryHook {
	return process.AuxiliaryHookFn(func(c process.Context, a []process.Auxiliary) error {
		_, existingAuxs := c.Output()
		for _, newAux := range a {
			for _, existingAux := range existingAuxs {
				if existingAux.Name == newAux.Name {
					return errors.Wrap(fmt.Errorf("auxiliary %q already exits", newAux.Name),
						"outputs item name must be unique")
				}
			}
		}
		return nil
	})
}

// getWorkflowAndPolicySuppliedParams returns a set of parameter keys that will be
// supplied by workflow steps or override policies at runtime.
func getWorkflowAndPolicySuppliedParams(app *Appfile) map[string]bool {
	result := make(map[string]bool)

	// Collect from workflow step inputs
	for _, step := range app.WorkflowSteps {
		for _, in := range step.Inputs {
			result[in.ParameterKey] = true
		}
	}

	// Collect from override policies
	for _, p := range app.Policies {
		for _, k := range OverridePolicyParamKeys(p) {
			result[k] = true
		}
	}

	return result
}

// OverridePolicyParamKeys returns the component parameter keys an override policy supplies: its
// components' properties, flattened with dots. Anything else, and a policy whose properties do
// not decode, supplies none. A key that could nest deeper than nesting.MaxDepth is left out, and
// collection stops once the keys reach maxCollectedKeyBytes: building every key of a deeply
// nested policy costs the square of its size. A level's scalar keys are collected before the
// keys below it, each in sorted order, so a policy past the budget loses its deepest keys first,
// and always the same ones.
func OverridePolicyParamKeys(p v1beta1.AppPolicy) []string {
	w := &paramKeyWalker{collect: true}
	w.walkPolicy(p)
	return w.keys
}

// CheckOverridePolicyParamKeys refuses an override policy that supplies a parameter key nested
// deeper than nesting.MaxDepth. Only a key whose bound could exceed the limit is joined and
// checked, so a deeply nested policy costs its size, not the square of it.
func CheckOverridePolicyParamKeys(p v1beta1.AppPolicy) error {
	w := &paramKeyWalker{}
	w.walkPolicy(p)
	return w.err
}

// maxCheckedKeyBytes caps the bytes of the keys whose bound passes the limit that one policy
// may have checked; past it such a key is refused unread, as no real policy comes near it.
const maxCheckedKeyBytes = 1 << 20

// maxCollectedKeyBytes caps the bytes of the keys OverridePolicyParamKeys returns for one policy.
const maxCollectedKeyBytes = 1 << 20

// paramKeyWalker flattens an override policy's properties as flatten.DotStyle does, keeping the
// key being built in one buffer and its nesting bound beside it.
type paramKeyWalker struct {
	collect bool
	keys    []string
	key     []byte
	checked int
	// collected counts the bytes of keys; full is set once the next key would pass
	// maxCollectedKeyBytes, and stops the walk.
	collected int
	full      bool
	err       error
}

func (w *paramKeyWalker) walkPolicy(p v1beta1.AppPolicy) {
	if p.Type != "override" || p.Properties == nil {
		return
	}
	var spec overrideSpec
	if err := json.Unmarshal(p.Properties.Raw, &spec); err != nil {
		return // Skip if we can't parse
	}
	for _, c := range spec.Components {
		// As at every level below: the scalar keys first, so a policy past the budget loses its
		// deepest keys rather than a top-level one, each group in sorted order, so which keys a
		// policy past the budget keeps does not depend on map order.
		keys := sortedKeys(c.Properties)
		for _, nested := range []bool{false, true} {
			for _, k := range keys {
				if v := c.Properties[k]; composite(v) == nested {
					w.child(k, v, nesting.PathBound{}, true)
				}
			}
		}
	}
}

// sortedKeys returns m's keys in sorted order.
func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// child walks the value at segment below the key built so far.
func (w *paramKeyWalker) child(segment string, v any, bound nesting.PathBound, top bool) {
	if w.err != nil || w.full {
		return
	}
	mark := len(w.key)
	if !top {
		w.key = append(w.key, '.')
	}
	w.key = append(w.key, segment...)
	bound = bound.Join(segment)
	switch val := v.(type) {
	case map[string]any:
		keys := sortedKeys(val)
		for _, nested := range []bool{false, true} {
			for _, k := range keys {
				if child := val[k]; composite(child) == nested {
					w.child(k, child, bound, false)
				}
			}
		}
	case []any:
		for _, nested := range []bool{false, true} {
			for i, child := range val {
				if composite(child) == nested {
					w.child(strconv.Itoa(i), child, bound, false)
				}
			}
		}
	default:
		w.leaf(bound)
	}
	w.key = w.key[:mark]
}

// composite reports whether v is walked further: a map or a list.
func composite(v any) bool {
	switch v.(type) {
	case map[string]any, []any:
		return true
	}
	return false
}

func (w *paramKeyWalker) leaf(bound nesting.PathBound) {
	within := bound.Within(nesting.MaxDepth)
	if w.collect {
		if !within {
			return
		}
		if w.collected += len(w.key); w.collected > maxCollectedKeyBytes {
			w.full = true
			return
		}
		w.keys = append(w.keys, string(w.key))
		return
	}
	if within {
		return
	}
	if w.checked += len(w.key); w.checked > maxCheckedKeyBytes {
		w.err = fmt.Errorf("component parameter key: CUE could be nested deeper than %d levels", nesting.MaxDepth)
		return
	}
	w.err = nesting.CheckField("component parameter key", string(w.key))
}

// getDefaultForMissingParameter checks if a parameter can be defaulted for validation
// and returns an appropriate placeholder value.
func getDefaultForMissingParameter(v cue.Value) (bool, any) {
	if v.IsConcrete() {
		return true, nil
	}

	if defaultVal, hasDefault := v.Default(); hasDefault {
		return true, defaultVal
	}

	// Use Expr() to inspect the operation tree for complex validation
	op, args := v.Expr()

	switch op {
	case cue.NoOp, cue.SelectorOp:
		// No operation or field selector - simple type
		// Use IncompleteKind for non-concrete values to get the correct type
		return true, getTypeDefault(v.IncompleteKind())

	case cue.AndOp:
		// Conjunction (e.g., int & >0 & <100)
		if len(args) > 1 {
			// Check if any arg is NOT just a basic kind (indicates complex validation)
			for _, arg := range args {
				if arg.Kind() == cue.BottomKind {
					return false, nil
				}
			}
		}
		return true, getTypeDefault(v.IncompleteKind())

	case cue.OrOp:
		// Disjunction (e.g., "value1" | "value2" | "value3") - likely an enum
		if len(args) > 0 {
			firstVal := args[0]
			if firstVal.IsConcrete() {
				var result any
				if err := firstVal.Decode(&result); err == nil {
					return true, result
				}
			}
		}
		return false, nil

	default:
		return false, nil
	}
}

// getTypeDefault returns a simple default value based on the CUE Kind.
func getTypeDefault(kind cue.Kind) any {
	switch kind {
	case cue.StringKind:
		return "__workflow_supplied__"
	case cue.FloatKind:
		return 0.0
	case cue.IntKind, cue.NumberKind:
		return 0
	case cue.BoolKind:
		return false
	case cue.ListKind:
		return []any{}
	case cue.StructKind:
		return map[string]any{}
	default:
		return "__workflow_supplied__"
	}
}

// augmentComponentParamsForValidation checks if workflow-supplied parameters
// need to be augmented for trait validation. Returns (shouldSkip, augmentedParams).
// If shouldSkip=true, the component has complex validation and should skip trait validation.
// If shouldSkip=false, augmentedParams contains the original params plus simple defaults.
func (p *Parser) augmentComponentParamsForValidation(wl *Component, workflowParams map[string]bool, ctxData velaprocess.ContextData) (bool, map[string]any) {
	// Build CUE value to inspect the component's parameter schema
	ctx := validationContext(ctxData, wl)
	baseCtx, err := ctx.BaseContextFile()
	if err != nil {
		return false, wl.Params // Can't inspect, proceed normally
	}

	paramSnippet, err := cueParamBlock(wl.Params)
	if err != nil {
		return false, wl.Params
	}

	templateStr, _ := upgrade.EnsureCueVersionCompatibility(wl.FullTemplate.TemplateStr, wl.Name, upgrade.ComponentKind, upgrade.TemplateAreaMain)
	cueSrc := strings.Join([]string{
		renderTemplate(templateStr),
		paramSnippet,
		baseCtx,
	}, "\n")

	// Without provider functions under the bounded admission child's marker
	// (definition.WithoutProviderFunctions), which must make no requests.
	val, err := definition.CompileWorkload(ctx.GetCtx(), cueSrc)
	if err != nil {
		return false, wl.Params // Can't compile, proceed normally
	}

	// Get the parameter schema
	paramVal := val.LookupPath(value.FieldPath(velaprocess.ParameterFieldName))

	// Collect default values for workflow-supplied params that are missing
	workflowParamDefaults := make(map[string]any)

	for paramKey := range workflowParams {
		// Skip if already provided
		if _, exists := wl.Params[paramKey]; exists {
			continue
		}

		// Check the field in the schema
		fieldVal, err := suppliedParam(paramVal, paramKey)
		if err != nil {
			continue // Not a path CUE can parse safely, so not a parameter field
		}
		if !fieldVal.Exists() {
			continue // Not a parameter field
		}

		canDefault, defaultVal := getDefaultForMissingParameter(fieldVal)
		if !canDefault {
			// complex validation - skip
			return true, nil
		}

		if defaultVal != nil {
			workflowParamDefaults[paramKey] = defaultVal
		}
	}

	if len(workflowParamDefaults) == 0 {
		return false, wl.Params
	}

	// Create augmented params map
	augmented := make(map[string]any)
	for k, v := range wl.Params {
		augmented[k] = v
	}
	for k, v := range workflowParamDefaults {
		augmented[k] = v
	}

	fmt.Printf("INFO: Augmented component %q with workflow-supplied defaults for trait validation: %v\n",
		wl.Name, getMapKeys(workflowParamDefaults))

	return false, augmented
}

// suppliedParam looks up a parameter a workflow step or an override policy supplies by its key.
// The key is the Application's data, not CUE: it is refused, not parsed, when it nests deeper
// than CUE's parser can recurse through safely.
func suppliedParam(params cue.Value, key string) (cue.Value, error) {
	if err := nesting.CheckField("parameter key", key); err != nil {
		return cue.Value{}, err
	}
	return params.LookupPath(cue.ParsePath(key)), nil
}

// getMapKeys returns the keys from a map as a slice
func getMapKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	return keys
}
