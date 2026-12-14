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
	"fmt"
	"strings"
	"unicode/utf8"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/cuecontext"
	"github.com/google/cel-go/cel"
	celengine "github.com/kubevela/pkg/cel"
	wfexpressions "github.com/kubevela/workflow/pkg/expressions"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/validation/field"

	wfv1alpha1 "github.com/kubevela/pkg/apis/oam/v1alpha1"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/appfile"
	"github.com/oam-dev/kubevela/pkg/definition/cachekey"
	"github.com/oam-dev/kubevela/pkg/definition/celexpr"
	"github.com/oam-dev/kubevela/pkg/definition/propexpr"
	"github.com/oam-dev/kubevela/pkg/schema"
	"github.com/oam-dev/kubevela/pkg/sources"
)

// everyRoot permits every root, for a Check that applies one root's rules and
// leaves which roots a surface offers to the roots pass.
var everyRoot = func() []string {
	out := make([]string, len(celexpr.Roots))
	for i, r := range celexpr.Roots {
		out[i] = r.Name
	}
	return out
}()

// blobPlan is one properties blob of an Application, planned once: where it
// sits, the surface that evaluates it, what it feeds, and its expressions.
type blobPlan struct {
	leafPlan
	base *field.Path
	raw  []byte
	// surface evaluates the blob; ctxSchema is what its context offers.
	surface   string
	ctxSchema propexpr.ContextSchema
	// sourceIndex is i for spec.sources[i], whose binding is binding; -1
	// for every other blob.
	sourceIndex int
	binding     string
	// targetKind and targetType name the definition the blob feeds, and
	// targetDesc is how a refusal names it.
	targetKind, targetType, targetDesc string
	// loopItems is forEach.items of the loop whose iteration evaluates the blob,
	// as written; nil outside a loop.
	loopItems []byte
}

// planApplication plans every properties blob of an Application, in the order
// admission reports them.
func planApplication(app *v1beta1.Application, appScoped func(string) bool) []blobPlan {
	var out []blobPlan
	add := func(raw *runtime.RawExtension, bp blobPlan) {
		if raw == nil || len(raw.Raw) == 0 {
			return
		}
		bp.leafPlan = planLeaves(raw.Raw, bp.base, bp.sourceIndex >= 0)
		bp.raw = raw.Raw
		out = append(out, bp)
	}
	for i, comp := range app.Spec.Components {
		p := field.NewPath("spec", "components").Index(i)
		add(comp.Properties, blobPlan{base: p.Child("properties"), surface: sources.SurfaceComponent,
			ctxSchema: propexpr.ComponentContext, sourceIndex: -1, targetKind: "component", targetType: comp.Type,
			targetDesc: fmt.Sprintf("component %q parameter", comp.Type)})
		for j, tr := range comp.Traits {
			add(tr.Properties, blobPlan{base: p.Child("traits").Index(j).Child("properties"), surface: sources.SurfaceTrait,
				ctxSchema: propexpr.TraitContext, sourceIndex: -1, targetKind: "trait", targetType: tr.Type,
				targetDesc: fmt.Sprintf("trait %q parameter", tr.Type)})
		}
	}
	for i, policy := range app.Spec.Policies {
		// A policy is typed against the context its own path supplies: a
		// built-in one is consumed off the appfile, a rendered one sees a
		// render's context.
		scoped := appScoped(policy.Type)
		add(policy.Properties, blobPlan{base: field.NewPath("spec", "policies").Index(i).Child("properties"),
			surface: appfile.PolicySurface(policy.Type, scoped), ctxSchema: appfile.PolicyContextSchema(policy.Type, scoped),
			sourceIndex: -1, targetKind: "policy", targetType: policy.Type,
			targetDesc: fmt.Sprintf("policy %q parameter", policy.Type)})
	}
	if app.Spec.Workflow != nil {
		for i, step := range app.Spec.Workflow.Steps {
			p := field.NewPath("spec", "workflow", "steps").Index(i)
			// A step with forEach is run once per item; a step group's sub-steps are.
			var items []byte
			if raw := forEachItems(step); raw != nil {
				items = raw.Raw
			}
			add(step.Properties, blobPlan{base: p.Child("properties"), surface: sources.SurfaceWorkflowStep,
				ctxSchema: propexpr.WorkflowStepContext, sourceIndex: -1, targetKind: "workflowstep", targetType: step.Type,
				targetDesc: fmt.Sprintf("workflow step %q parameter", step.Type), loopItems: items})
			// A step's $( ) if is decided once, before any pass of its loop, and feeds
			// no definition: it is typed as a bool instead.
			add(conditionValue(step.If), blobPlan{base: p.Child("if"), surface: sources.SurfaceWorkflowStep,
				ctxSchema: propexpr.WorkflowStepContext, sourceIndex: -1, targetKind: conditionTarget, targetDesc: "if"})
			// forEach.items resolves on the step's surface, and feeds no definition: it
			// is typed as a list instead.
			add(forEachItems(step), blobPlan{base: p.Child("forEach", "items"), surface: sources.SurfaceWorkflowStep,
				ctxSchema: propexpr.WorkflowStepContext, sourceIndex: -1, targetKind: forEachItemsTarget,
				targetDesc: "forEach.items"})
			for j, sub := range step.SubSteps {
				add(sub.Properties, blobPlan{base: p.Child("subSteps").Index(j).Child("properties"),
					surface: sources.SurfaceWorkflowStep, ctxSchema: propexpr.WorkflowStepContext, sourceIndex: -1,
					targetKind: "workflowstep", targetType: sub.Type,
					targetDesc: fmt.Sprintf("workflow step %q parameter", sub.Type), loopItems: items})
				add(conditionValue(sub.If), blobPlan{base: p.Child("subSteps").Index(j).Child("if"),
					surface: sources.SurfaceWorkflowStep, ctxSchema: propexpr.WorkflowStepContext, sourceIndex: -1,
					targetKind: conditionTarget, targetDesc: "if", loopItems: items})
			}
		}
	}
	for i, src := range app.Spec.Sources {
		add(src.Properties, blobPlan{base: field.NewPath("spec", "sources").Index(i).Child("properties"),
			surface: sources.SurfaceSource, ctxSchema: propexpr.ComponentContext, sourceIndex: i, binding: src.Name,
			targetKind: "source", targetType: src.Type})
	}
	return out
}

// forEachItemsTarget marks the blob planned for a step's forEach.items.
const forEachItemsTarget = "forEach.items"

// forEachItems is a step's forEach.items as raw JSON, the shape the property passes
// walk, or nil when the step does not loop over items.
func forEachItems(step wfv1alpha1.WorkflowStep) *runtime.RawExtension {
	if step.ForEach == nil || step.ForEach.Items == nil {
		return nil
	}
	return &runtime.RawExtension{Raw: step.ForEach.Items.Raw}
}

// conditionTarget marks the blob planned for a step's $( ) if.
const conditionTarget = "if"

// conditionValue is a step's if as raw JSON, the shape the property passes walk,
// when it is a $( ) condition; nil for a CUE if, which these passes do not read.
func conditionValue(cond string) *runtime.RawExtension {
	if !wfexpressions.IsCondition(cond) {
		return nil
	}
	raw, err := json.Marshal(strings.TrimSpace(cond))
	if err != nil {
		return nil
	}
	return &runtime.RawExtension{Raw: raw}
}

// refusal is an admission refusal carried through a CheckError, with the value
// field.Invalid shows beside it. A settled refusal is not restated by the type
// pass.
type refusal struct {
	value   interface{}
	msg     string
	settled bool
}

func (r *refusal) Error() string { return r.msg }

// maxFaultsPerBlob and maxFaultsPerApplication cap the expression faults
// admission reports: past them the rest are counted in one closing error. Each
// fault costs its author a few bytes, so without a cap a blob of S bytes yields
// S/8 errors. 20 per blob and 100 per Application are more than anyone fixes
// in one pass and keep the admission response a few tens of KiB.
const (
	maxFaultsPerBlob        = 20
	maxFaultsPerApplication = 100
)

// maxBadValueBytes caps the value shown beside an admission error: a fault names
// the expression or leaf at fault, never the whole blob, and a long one is cut
// to this many bytes, enough to recognise any expression a person writes.
const maxBadValueBytes = 256

// truncatedSuffix marks a value cut to maxBadValueBytes.
const truncatedSuffix = "...(truncated)"

// boundedValue is v for an error beside it, a string cut to maxBadValueBytes.
func boundedValue(v interface{}) interface{} {
	s, ok := v.(string)
	if !ok || len(s) <= maxBadValueBytes {
		return v
	}
	cut := maxBadValueBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + truncatedSuffix
}

// badValue is the blob as the value beside an error about all of it, bounded
// without copying more of it than is shown.
func (bp blobPlan) badValue() interface{} {
	return boundedValue(string(bp.raw[:min(len(bp.raw), maxBadValueBytes+1)]))
}

// moreFaults is the closing error counting the faults past a cap.
func moreFaults(at *field.Path, n, shown int) *field.Error {
	return &field.Error{Type: field.ErrorTypeInvalid, Field: at.String(), BadValue: field.OmitValueType{},
		Detail: fmt.Sprintf("and %d more expression faults; only the first %d are reported", n, shown)}
}

// faultCap counts the faults one pass over an Application reports: at most
// maxFaultsPerBlob of each blob's and maxFaultsPerApplication in all, the rest
// counted in one closing error.
type faultCap struct{ shown, hidden int }

// take is how many of a blob's n faults are reported, counting the rest.
func (c *faultCap) take(n int) int {
	shown := min(n, maxFaultsPerBlob, maxFaultsPerApplication-c.shown)
	c.shown += shown
	c.hidden += n - shown
	return shown
}

// keep is the part of a blob's errors that is reported.
func (c *faultCap) keep(errs field.ErrorList) field.ErrorList {
	return errs[:c.take(len(errs))]
}

// closing is the error counting the faults past the caps, if there are any.
func (c *faultCap) closing() field.ErrorList {
	if c.hidden == 0 {
		return nil
	}
	return field.ErrorList{moreFaults(field.NewPath("spec"), c.hidden, c.shown)}
}

// fieldErrors turns a plan's faults into admission errors at their leaves,
// recording settled refusals in reported when it is given, past the cap too, so
// a later pass does not restate them. capped is the pass's Application-wide
// cap; without one, at most maxFaultsPerBlob are reported and the rest counted
// in a closing error of the blob's. Each is reported beside the expression at
// fault.
func (bp blobPlan) fieldErrors(faults []celengine.CheckError, reported map[string]bool, capped *faultCap) field.ErrorList {
	shown := min(len(faults), maxFaultsPerBlob)
	if capped != nil {
		shown = capped.take(len(faults))
	}
	var errs field.ErrorList
	for i, f := range faults {
		var r *refusal
		isRefusal := errors.As(f.Err, &r)
		if i >= shown && (!isRefusal || !r.settled || reported == nil) {
			continue
		}
		fp := bp.fieldPath(f.Property, bp.base)
		if isRefusal && r.settled && reported != nil {
			reported[fp.String()] = true
		}
		if i >= shown {
			continue
		}
		if isRefusal {
			errs = append(errs, field.Invalid(fp, boundedValue(r.value), r.msg))
			continue
		}
		errs = append(errs, field.Invalid(fp, boundedValue(bp.leafText(f.Property)), f.Err.Error()))
	}
	if capped == nil && shown < len(faults) {
		errs = append(errs, moreFaults(bp.base, len(faults)-shown, maxFaultsPerBlob))
	}
	return errs
}

// syntaxAndRoots reports every expression that does not compile, and every read
// of a root the blob's surface does not offer. It needs no definition lookups,
// so a typo is reported even when the rest of admission cannot run.
func (bp blobPlan) syntaxAndRoots() field.ErrorList {
	if bp.malformed != nil {
		return field.ErrorList{field.Invalid(bp.base, bp.badValue(), fmt.Sprintf("invalid properties: %v", bp.malformed))}
	}
	return bp.fieldErrors(bp.syntaxAndRootFaults(), nil, nil)
}

// syntaxAndRootFaults is the faults syntaxAndRoots reports, before they are
// worded: the expressions that do not compile, then the reads of a root the
// surface does not offer.
func (bp blobPlan) syntaxAndRootFaults() []celengine.CheckError {
	if bp.plan == nil {
		return bp.faults
	}
	return append(append([]celengine.CheckError(nil), bp.faults...), bp.plan.Check(sources.RootsFor(bp.surface), nil)...)
}

// refFor is a source read as the reference records effectiveSurfaces works on.
func (bp blobPlan) refFor(read celengine.Read) sourceReference {
	return sourceReference{
		SourceName: read.Path[0],
		Path:       strings.Join(read.Path[1:], "."),
		// Whether the dotted form round-trips has to be decided while the
		// segments are separate: labels["a.b/c"] joins to labels.a.b/c, and a
		// list index joins to a segment the schema has no field for.
		OpaquePath:  pathIsOpaque(read.Path[1:]),
		FieldPath:   bp.fieldPath(read.Property, bp.base),
		SourceIndex: bp.sourceIndex,
		Surface:     bp.surface,
	}
}

// sourceRefs is every source read in the Application. A whole-binding read,
// $(source.cfg), still has to be declared, come earlier in a chain, and allow
// the surface reading it.
func sourceRefs(blobs []blobPlan) []sourceReference {
	var refs []sourceReference
	for _, bp := range blobs {
		if bp.plan == nil {
			continue
		}
		for _, read := range bp.plan.Reads(propexpr.SourceIdent) {
			if len(read.Path) > 0 {
				refs = append(refs, bp.refFor(read))
			}
		}
	}
	return refs
}

// sourceRules is what judging a source read needs from the Application and its
// SourceDefinitions, memoised across every blob.
type sourceRules struct {
	h                *ValidatingHandler
	ctx              context.Context
	app              *v1beta1.Application
	nameToType       map[string]string
	nameToIndex      map[string]int
	effective        map[string][]string
	schemaValidators map[string]*sourceSchemaValidator
	consumableFrom   map[string][]string
	requiredContext  map[string][]string
}

// checker judges a blob's source reads: the binding is declared, a chained read
// names an earlier binding, the SourceDefinition allows the surfaces consuming
// it and can resolve in their context, and the path is in its schema.
func (s *sourceRules) checker(bp blobPlan) celengine.Checker {
	return celengine.CheckerFunc(func(reads []celengine.Read) []celengine.CheckError {
		var out []celengine.CheckError
		refuse := func(read celengine.Read, value interface{}, msg string, settled bool) {
			out = append(out, celengine.CheckError{Property: read.Property, Read: read,
				Err: &refusal{value: value, msg: msg, settled: settled}})
		}
		for _, read := range reads {
			if len(read.Path) == 0 {
				continue
			}
			ref := bp.refFor(read)
			sourceType, ok := s.nameToType[ref.SourceName]
			if !ok {
				refuse(read, ref.SourceName, "source is not declared in spec.sources", true)
				continue
			}
			if ref.SourceIndex >= 0 {
				if depIdx := s.nameToIndex[ref.SourceName]; depIdx >= ref.SourceIndex {
					refuse(read, ref.SourceName, fmt.Sprintf("source at index %d can only depend on prior sources, but %q is at index %d",
						ref.SourceIndex, ref.SourceName, depIdx), true)
					continue
				}
			}
			if sourceType == "" {
				continue
			}
			// A chained read is consumed wherever the outer binding is, so it is
			// judged against those surfaces rather than against "source".
			consumedAt := []string{ref.Surface}
			if ref.SourceIndex >= 0 {
				consumedAt = s.effective[ref.SourceName]
			}
			refused, surfaces, err := s.h.refusedSurface(s.ctx, s.app, sourceType, s.consumableFrom, consumedAt)
			if err != nil {
				refuse(read, ref.Path, fmt.Sprintf("failed to load SourceDefinition %q: %v", sourceType, err), false)
				continue
			}
			if refused != "" {
				refuse(read, ref.Path, fmt.Sprintf("SourceDefinition %q declares consumableFrom %v and cannot be consumed from a %s",
					sourceType, surfaces, refused), false)
				continue
			}
			// A direct read resolves at this call site; a chained one inside
			// whichever render triggered the outer binding, so it must satisfy
			// the outer binding's consumers.
			required, rerr := s.h.requiredContext(s.ctx, s.app.Namespace, sourceType, s.app.GetAnnotations(), s.requiredContext)
			if rerr == nil && len(required) > 0 {
				for _, surface := range consumedAt {
					if cerr := cachekey.CheckSurface(required, surface); cerr != nil {
						refuse(read, ref.Path, fmt.Sprintf("SourceDefinition %q %v", sourceType, cerr), true)
						break
					}
				}
			}
			validator, exists := s.schemaValidators[sourceType]
			if !exists {
				validator, err = s.h.loadSourceSchemaValidator(s.ctx, s.app.Namespace, sourceType, s.app.GetAnnotations())
				if err != nil {
					refuse(read, ref.Path, fmt.Sprintf("failed to load SourceDefinition %q schema: %v", sourceType, err), false)
					continue
				}
				s.schemaValidators[sourceType] = validator
			}
			// An empty path reads the binding entire, which is in contract by
			// definition.
			if validator != nil && ref.Path != "" && !ref.OpaquePath && !validator.HasPath(ref.Path) {
				refuse(read, ref.Path, fmt.Sprintf("path %q is not declared in schema of SourceDefinition %q", ref.Path, sourceType), true)
			}
		}
		return out
	})
}

// contextChecker judges the context read in a source's properties: those are
// evaluated in the consumer's context, so a field must exist on every surface
// that consumes the binding.
func contextChecker(bp blobPlan, effective map[string][]string) celengine.Checker {
	return celengine.CheckerFunc(func(reads []celengine.Read) []celengine.CheckError {
		var out []celengine.CheckError
		for _, read := range reads {
			if len(read.Path) == 0 {
				continue
			}
			for _, surface := range effective[bp.binding] {
				if propexpr.ContextFor(surface).Offers(read.Path[0]) {
					continue
				}
				out = append(out, celengine.CheckError{Property: read.Property, Read: read, Err: &refusal{
					value:   bp.leafText(read.Property),
					msg:     contextUnavailableMessage(read.Path[0], surface, bp.binding),
					settled: true,
				}})
			}
		}
		return out
	})
}

// target is a definition's parameter block as the engine's Target, found by the
// leaf the property names.
func (bp blobPlan) target(param *cueStruct) celengine.Target {
	return celengine.TargetFunc(func(property string) (cue.Value, bool, bool) {
		lf, ok := bp.leaf(property)
		if !ok {
			return cue.Value{}, false, false
		}
		v, ok := param.valueAt(lf.segments())
		if !ok {
			return cue.Value{}, false, false
		}
		return v, param.requiredAt(lf.segments()), true
	})
}

// typing is what typing expressions needs, built once per admission: the
// binding schemas, the judges over them, a typed environment per context, and
// what each component applies, loaded when a component read is first typed.
type typing struct {
	schemas      map[string]string
	compiled     propexpr.Schemas
	envs         map[string]*cel.Env
	loadProduced func() map[string]schema.Produced
	produced     map[string]schema.Produced
	// loops are the forEach items read so far, by their text; loopNodes totals the literal
	// nodes their schemas were inferred from, against schema.MaxLoopItemNodesPerRequest.
	loops     map[string]schema.LoopItems
	loopNodes int
	// ctx is the admission request's. The engine's type-check callbacks carry
	// no context, so the typing holds it to stop inferring loop items once the
	// request is done.
	ctx context.Context
}

func newTyping(ctx context.Context, schemas map[string]string, loadProduced func() map[string]schema.Produced) *typing {
	compiled := propexpr.CompileSchemas(schemas)
	return &typing{schemas: schemas, compiled: compiled, envs: map[string]*cel.Env{}, loadProduced: loadProduced, ctx: ctx}
}

func (t *typing) env(ctxSchema propexpr.ContextSchema) (*cel.Env, error) {
	if env, ok := t.envs[ctxSchema.Surface]; ok {
		return env, nil
	}
	env, err := celexpr.EnvForContext(t.schemas, ctxSchema)
	if err == nil && ctxSchema.Surface != "" {
		t.envs[ctxSchema.Surface] = env
	}
	return env, err
}

// faults types a blob's expressions, read in ctxSchema, against param, keyed by
// the leaf property each fault is at.
func (t *typing) faults(bp blobPlan, ctxSchema propexpr.ContextSchema, param *cueStruct) (map[string]celengine.CheckError, error) {
	var target celengine.Target
	if param != nil {
		target = bp.target(param)
	}
	return t.faultsAgainst(bp, ctxSchema, target)
}

// faultsAgainst is faults with the target given directly.
func (t *typing) faultsAgainst(bp blobPlan, ctxSchema propexpr.ContextSchema, target celengine.Target) (map[string]celengine.CheckError, error) {
	if bp.plan == nil {
		return nil, nil
	}
	env, err := t.env(ctxSchema)
	if err != nil {
		return nil, err
	}
	// A read is judged by the kind its schema declares where CEL cannot see
	// one: a component's live object and a loop's items are dyn to CEL, and a
	// schema's number may hold an integer, which CEL's double loses.
	opts := celengine.TypeOptions{DeclaredKind: t.readKinds(bp), Optional: t.mayBeAbsent(bp)}
	out := map[string]celengine.CheckError{}
	for _, f := range bp.plan.CheckTypes(env, target, opts) {
		out[f.Property] = f
	}
	return out, nil
}

// forEachItemsList is the whole of forEach.items as the engine's Target: given as
// one expression it must be a list, and a required one, since the loop has no
// default to fall back on. An expression inside a literal list feeds one item,
// which may be any type, so only the whole value is typed.
var forEachItemsList = func() celengine.Target {
	list := cuecontext.New().CompileString("[...]")
	return celengine.TargetFunc(func(property string) (cue.Value, bool, bool) {
		if property != "" {
			return cue.Value{}, false, false
		}
		return list, true, true
	})
}()

// conditionBool is a $( ) if as the engine's Target: a required bool, since a
// condition that may be absent decides nothing.
var conditionBool = func() celengine.Target {
	b := cuecontext.New().CompileString("bool")
	return celengine.TargetFunc(func(property string) (cue.Value, bool, bool) {
		if property != "" {
			return cue.Value{}, false, false
		}
		return b, true, true
	})
}()

// conditionWording names a step's if, which decides the step rather than feeding a
// parameter.
var conditionWording = wording{
	mismatch: func(lf inputLeaf, m *celengine.TypeMismatch) string {
		return fmt.Sprintf("type mismatch: expression %v is %s but if expects bool", lf.literal, m.Got)
	},
	absent: func(_ inputLeaf, read string) string {
		return fmt.Sprintf("%s may be absent and decides the step; %s", read, defaultHint(read))
	},
}

// forEachItemsWording names forEach.items, which feeds the loop rather than a
// parameter.
var forEachItemsWording = wording{
	mismatch: func(lf inputLeaf, m *celengine.TypeMismatch) string {
		return fmt.Sprintf("type mismatch: expression %v is %s but forEach.items expects list", lf.literal, m.Got)
	},
	absent: func(_ inputLeaf, read string) string {
		return fmt.Sprintf("%s may be absent and feeds forEach.items; %s", read, defaultHint(read))
	},
}

// wording is how a refusal names the parameter a value feeds.
type wording struct {
	mismatch func(lf inputLeaf, m *celengine.TypeMismatch) string
	absent   func(lf inputLeaf, read string) string
}

// fieldError words a type fault at its leaf.
func (w wording) fieldError(lf inputLeaf, f celengine.CheckError) *field.Error {
	var mismatch *celengine.TypeMismatch
	var absent *celengine.MayBeAbsent
	switch {
	case errors.As(f.Err, &mismatch):
		return field.Invalid(lf.fieldPath, lf.path(), w.mismatch(lf, mismatch))
	case errors.As(f.Err, &absent):
		return field.Invalid(lf.fieldPath, lf.path(), w.absent(lf, absent.Read.String()))
	default:
		return field.Invalid(lf.fieldPath, lf.literal, f.Err.Error())
	}
}

// parameterWording names a component, trait, policy or workflow step parameter.
func parameterWording(desc string) wording {
	return wording{
		mismatch: func(lf inputLeaf, m *celengine.TypeMismatch) string {
			return fmt.Sprintf("type mismatch: expression %v is %s but %s expects %s", lf.literal, m.Got, desc, m.Want)
		},
		absent: func(_ inputLeaf, read string) string {
			return fmt.Sprintf("%s may be absent and feeds required %s; %s", read, desc, defaultHint(read))
		},
	}
}

// sourceParameterWording names a SourceDefinition's parameter.
func sourceParameterWording(sourceType string) wording {
	return wording{
		mismatch: func(lf inputLeaf, m *celengine.TypeMismatch) string {
			return fmt.Sprintf("type mismatch for parameter %q of SourceDefinition %q: expected %s, got %s",
				lf.path(), sourceType, m.Want, m.Got)
		},
		absent: func(lf inputLeaf, read string) string {
			return fmt.Sprintf("%s may be absent and feeds required parameter %q of SourceDefinition %q; %s",
				read, lf.path(), sourceType, defaultHint(read))
		},
	}
}

// consumerContexts is the context of each surface consuming a binding: a
// source's properties are evaluated in its consumer's context. A binding nothing
// consumes resolves nowhere, and is typed as a component would read it.
func consumerContexts(surfaces []string) []propexpr.ContextSchema {
	if len(surfaces) == 0 {
		return []propexpr.ContextSchema{propexpr.ComponentContext}
	}
	out := make([]propexpr.ContextSchema, 0, len(surfaces))
	for _, s := range surfaces {
		out = append(out, propexpr.ContextFor(s))
	}
	return out
}
