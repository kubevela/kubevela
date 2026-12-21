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

package utils

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"

	wfv1alpha1 "github.com/kubevela/pkg/apis/oam/v1alpha1"
	"github.com/kubevela/pkg/multicluster"
	wfprocess "github.com/kubevela/workflow/pkg/cue/process"
	"k8s.io/apimachinery/pkg/runtime"
	utilfeature "k8s.io/apiserver/pkg/util/feature"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1alpha1"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/appfile"
	"github.com/oam-dev/kubevela/pkg/cue/cuex/providers/validation"
	"github.com/oam-dev/kubevela/pkg/cue/definition"
	velaprocess "github.com/oam-dev/kubevela/pkg/cue/process"
	"github.com/oam-dev/kubevela/pkg/definition/inherit"
	"github.com/oam-dev/kubevela/pkg/features"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/sources"
	"github.com/oam-dev/kubevela/pkg/utils/subproc"
)

// Application admission renders the Application's components and traits with
// its parameters (appfile.Parser.ValidateCUESchematicAppfile). Under the
// evaluator the chart selects (CUE_EXPERIMENT=evalv3=0), even the shipped
// templates whose duplicate removal is linear take time roughly quadratic in
// the length of a list: a webservice with 20000 volumes takes tens of seconds.
// GuardApplication bounds that render, as the Guard* functions
// bound a definition's, but only for an Application large enough to drive it.
//
// Rendering every Application in a child would cost each write a spawn (about
// 40ms) and, with one child at a time, serialize all Application writes. The
// cost of rendering a shipped template grows with the size of the lists and
// strings the Application passes it, and the cost of rendering the
// Application with the number of its components times the size of the render
// context each one carries, its labels and annotations included
// (ApplicationRenderCost); nothing else an Application controls makes it
// grow. So an Application whose cost is at most
// ApplicationEvalThreshold() renders in-process as before, and only a
// costlier one is rendered first in the child.
//
// A definition whose template is expensive by itself is refused at its own
// admission. One that turns a small parameter into a large
// amount of work, say a list comprehension over list.Range(0, parameter.n, 1),
// can still be driven by a small Application; none of the shipped definitions
// does that, and a definition is installed by whoever may write definitions,
// not by a tenant writing Applications.

// DefaultApplicationEvalThreshold is the default cost of an Application's
// render, in bytes of parameters (ApplicationRenderCost: for one component,
// the parameters it passes its templates), above which its admission render
// runs in the bounded child first.
//
// 64KiB is far above what a hand-written Application passes (a few KiB,
// typically under 1KiB per component) and far below what it takes to make a
// shipped template slow: at 64KiB, about 1700 volumes, a webservice renders
// in-process in about 0.3s and 60MiB under the evaluator the chart selects,
// while the 20000 volumes that take tens of seconds are over 600KiB.
const DefaultApplicationEvalThreshold = 64 << 10

// applicationEvalThreshold is the threshold in force, set from
// --admission-eval-application-threshold.
var applicationEvalThreshold atomic.Int64

func init() { applicationEvalThreshold.Store(DefaultApplicationEvalThreshold) }

// ApplicationEvalThreshold returns the render cost (ApplicationRenderCost), in
// bytes of parameters, above which an Application's admission render runs in
// the bounded child first.
func ApplicationEvalThreshold() int { return int(applicationEvalThreshold.Load()) }

// SetApplicationEvalThreshold sets ApplicationEvalThreshold. Zero sends every
// Application with parameters to the child; a negative value restores the
// default. Lowering it costs more Application writes a spawn and a turn at the
// single child; raising it lets larger renders run in-process, unbounded
// except by the render budget (ApplicationRenderBudget()).
func SetApplicationEvalThreshold(n int) {
	if n < 0 {
		n = DefaultApplicationEvalThreshold
	}
	applicationEvalThreshold.Store(int64(n))
}

// ApplicationEvalInputSize is the serialized size of what an Application
// passes the templates its admission renders: the properties of its
// components, traits, policies (an override policy patches component
// properties), workflow steps and sub-steps, and their inputs, and of its
// sources (their values reach templates through $(...) expressions).
func ApplicationEvalInputSize(app *v1beta1.Application) int {
	return evalInputSize(app, app.Spec.Components)
}

// evalInputSize is ApplicationEvalInputSize counting, of app's components,
// only comps.
func evalInputSize(app *v1beta1.Application, comps []common.ApplicationComponent) int {
	n := 0
	raw := func(r *runtime.RawExtension) {
		if r != nil {
			n += len(r.Raw)
		}
	}
	step := func(s wfv1alpha1.WorkflowStepBase) {
		raw(s.Properties)
		if len(s.Inputs) > 0 {
			b, _ := json.Marshal(s.Inputs)
			n += len(b)
		}
	}
	for _, c := range comps {
		raw(c.Properties)
		for _, t := range c.Traits {
			raw(t.Properties)
		}
		if len(c.Inputs) > 0 {
			b, _ := json.Marshal(c.Inputs)
			n += len(b)
		}
	}
	for _, p := range app.Spec.Policies {
		raw(p.Properties)
	}
	for _, s := range app.Spec.Sources {
		raw(s.Properties)
	}
	if app.Spec.Workflow != nil {
		for _, s := range app.Spec.Workflow.Steps {
			step(s.WorkflowStepBase)
			for _, sub := range s.SubSteps {
				step(sub)
			}
		}
	}
	return n
}

// contextBytesPerParameterByte is how many bytes of render context cost
// about what one byte of parameters does. Measured under evalv3=0 with
// webservices: 64KiB of parameters render in about 0.3s, while each further
// component adds its whole render context (the Application's components and
// metadata), at about 0.45s per MiB.
const contextBytesPerParameterByte = 10

// ApplicationRenderCost estimates what rendering app at admission costs, in
// bytes of parameters, which is what ApplicationEvalThreshold and the render
// budget are measured in. It is ApplicationEvalInputSize plus, for every
// render past the first (each component and each of its traits is one), a
// share of the render context (appfile.GenerateContextDataFromAppFile), which
// carries the whole Application's components, labels, annotations and sources
// and goes into every component's and trait's render. Of the first render's
// context only the labels and annotations count: the threshold was measured
// on single-component Applications, context included, but with little
// metadata.
//
// Without that share an Application of a thousand components without
// properties weighed nothing, rendered in-process unmeasured, and took 18s;
// one component with 2000 traits without properties took 34s.
func ApplicationRenderCost(app *v1beta1.Application) int {
	return renderCost(app, app.Spec.Components, metadataSize(app))
}

// ApplicationRenderCostFor is ApplicationRenderCost for the render af's
// admission runs: only the components it renders count (CUE ones, not
// ref-objects), each with the whole Application's context. Zero means it
// renders nothing.
func ApplicationRenderCostFor(app *v1beta1.Application, af *appfile.Appfile) int {
	rendered := map[string]bool{}
	for _, wl := range af.ParsedComponents {
		if rendersInProcess(wl) {
			rendered[wl.Name] = true
		}
	}
	var comps []common.ApplicationComponent
	for _, c := range app.Spec.Components {
		if rendered[c.Name] {
			comps = append(comps, c)
		}
	}
	if len(comps) == 0 {
		return 0
	}
	return renderCost(app, comps, renderMetadataSize(app, af))
}

// rendersInProcess reports a component ValidateCUESchematicAppfile renders.
func rendersInProcess(wl *appfile.Component) bool {
	return wl.CapabilityCategory == types.CUECategory && wl.Type != v1alpha1.RefObjectsComponentType && wl.FullTemplate != nil
}

// renderCost is ApplicationRenderCost counting, of app's components, only
// comps, each render carrying app's whole context, with meta bytes of labels
// and annotations.
func renderCost(app *v1beta1.Application, comps []common.ApplicationComponent, meta int) int {
	// The first render's context carries the labels and annotations too
	// (context.appLabels, context.appAnnotations), at the cost of any other
	// context. The threshold was measured with the few hundred bytes of
	// metadata a hand-written Application has, so this adds little for one
	// (a 10KiB annotation, 1KiB), but 16k labels (1.3MB), which went
	// in-process unmeasured and timed out 30 renders out of 30, are sent to
	// the child.
	n := evalInputSize(app, comps) + meta/contextBytesPerParameterByte
	renders := 0
	for _, c := range comps {
		renders += 1 + len(c.Traits)
	}
	if renders > 1 {
		n += (renders - 1) * renderContextSize(app, meta) / contextBytesPerParameterByte
	}
	return n
}

// metadataSize is the bytes of app's labels and annotations, keys and values,
// which every render's context carries. Components and traits have no
// metadata of their own outside their properties, which are counted already.
func metadataSize(app *v1beta1.Application) int {
	return metadataBytes(app.Labels, app.Annotations)
}

// metadataBytes is the bytes of labels and annotations, keys and values.
func metadataBytes(labels, annotations map[string]string) int {
	n := 0
	for k, v := range labels {
		n += len(k) + len(v)
	}
	for k, v := range annotations {
		n += len(k) + len(v)
	}
	return n
}

// renderMetadataSize is the metadata af's render is charged for: the larger of
// app's and af's labels and annotations. The render carries af's
// (context.appLabels, context.appAnnotations), which for an Application pinned
// to a revision are the revision's, so an Application that dropped large
// metadata without cutting a revision would otherwise be charged for less than
// its render carries.
func renderMetadataSize(app *v1beta1.Application, af *appfile.Appfile) int {
	n := metadataSize(app)
	if af != nil {
		n = max(n, metadataBytes(af.AppLabels, af.AppAnnotations))
	}
	return n
}

// renderContextSize is about how large the render context is: the serialized
// components, meta bytes of labels and annotations, and source properties.
func renderContextSize(app *v1beta1.Application, meta int) int {
	b, _ := json.Marshal(app.Spec.Components)
	n := len(b) + meta
	for _, src := range app.Spec.Sources {
		if src.Properties != nil {
			n += len(src.Properties.Raw)
		}
	}
	return n
}

// appRender is what the child needs to render an Application's components:
// the templates and parameters the parent resolved, and the render context
// the parent's render gives every component. It needs no cluster access.
//
// The context matters for cost, not only for correctness: every component's
// context carries the whole Application's components (context.components),
// its sources and the policies' additional context, and the context is
// serialized into each component's and trait's render. So the in-process
// render costs about the number of components times the Application's size,
// and a child given less context would admit an Application whose
// in-process render it never measured (200 components, 1.3MB: 27s).
type appRender struct {
	Name            string            `json:"name"`
	Namespace       string            `json:"namespace"`
	AppRevisionName string            `json:"appRevisionName,omitempty"`
	Labels          map[string]string `json:"labels,omitempty"`
	Annotations     map[string]string `json:"annotations,omitempty"`
	WorkflowName    string            `json:"workflowName,omitempty"`
	PublishVersion  string            `json:"publishVersion,omitempty"`
	// AppComponents, Sources, SourceTypes, SourceTemplates and
	// SourceSensitivePaths are the ContextData fields of the same names.
	AppComponents        []common.ApplicationComponent     `json:"appComponents,omitempty"`
	Sources              map[string]map[string]interface{} `json:"sources,omitempty"`
	SourceTypes          map[string]string                 `json:"sourceTypes,omitempty"`
	SourceTemplates      map[string]string                 `json:"sourceTemplates,omitempty"`
	SourceSensitivePaths map[string][]string               `json:"sourceSensitivePaths,omitempty"`
	// Custom is the policies' additional context (context.custom).
	Custom map[string]interface{} `json:"custom,omitempty"`
	// SuppliedParams are the parameter keys workflow steps and override
	// policies supply (appfile.SuppliedParamKeys). Admission renders a
	// component with traits with a default for each one its properties lack,
	// and so does the child: a template may gate work on such a key.
	SuppliedParams []string `json:"suppliedParams,omitempty"`
	// PolicyContext is the policy context view admission renders every
	// component and its traits against a second time, if it has one.
	PolicyContext *policyContextSource `json:"policyContext,omitempty"`
	// CueValidation is the EnableCueValidation gate: admission then compiles
	// each component's parameters first (ValidateComponentParams), and with
	// UndeclaredParams (ValidateUndeclaredParameters) its parameter schema
	// twice more.
	CueValidation    bool `json:"cueValidation,omitempty"`
	UndeclaredParams bool `json:"undeclaredParams,omitempty"`
	// UndeclaredTraitParams (ValidateUndeclaredTraitParameters) reads each
	// CUE trait's parameter schema up to twice more.
	UndeclaredTraitParams bool              `json:"undeclaredTraitParams,omitempty"`
	Components            []renderComponent `json:"components"`
}

// policyContextSource is a policy context view's CUE (ctxschema.View): the
// imports and context.custom declaration of View.Source, and
// View.SourceWithoutImports, which a chained definition is given instead.
type policyContextSource struct {
	Imports string `json:"imports,omitempty"`
	Custom  string `json:"custom,omitempty"`
	Plain   string `json:"plain,omitempty"`
}

type renderComponent struct {
	Name      string                 `json:"name"`
	Type      string                 `json:"type"`
	Template  string                 `json:"template"`
	Ancestors []level                `json:"ancestors,omitempty"`
	Params    map[string]interface{} `json:"params,omitempty"`
	// HasTraits marks a component with traits of any kind, whose params
	// admission fills in for SuppliedParams.
	HasTraits bool          `json:"hasTraits,omitempty"`
	Traits    []renderTrait `json:"traits,omitempty"`
}

type renderTrait struct {
	Name      string                 `json:"name"`
	TypeLabel string                 `json:"typeLabel"`
	Template  string                 `json:"template"`
	Ancestors []level                `json:"ancestors,omitempty"`
	Params    map[string]interface{} `json:"params,omitempty"`
}

// GuardApplication bounds the render af's admission is about to run
// (appfile.Parser.ValidateCUESchematicAppfile) when what it costs
// (ApplicationRenderCostFor) is over ApplicationEvalThreshold(), and does nothing
// otherwise. Call it after the
// Appfile is generated, so the definitions are resolved, and just before the
// render.
//
// It returns the budget error when the child exceeds its budget. Otherwise the
// in-process render goes ahead unchanged, its cost now known to fit: the child
// rendered every component and trait the in-process render can reach, with
// the same templates and parameters, carrying on past any error where the
// in-process render stops at the first.
func GuardApplication(ctx context.Context, app *v1beta1.Application, af *appfile.Appfile) error {
	if !subproc.Enabled() || ApplicationRenderCostFor(app, af) <= ApplicationEvalThreshold() {
		return nil
	}
	// The context the in-process render gives each component, less the
	// component's own name, which renderApplication sets.
	data := appfile.GenerateContextDataFromAppFile(af, "")
	r := &appRender{Name: af.Name, Namespace: af.Namespace, AppRevisionName: af.AppRevisionName,
		Labels: af.AppLabels, Annotations: af.AppAnnotations,
		WorkflowName: data.WorkflowName, PublishVersion: data.PublishVersion,
		AppComponents: data.Components, Sources: data.Sources, SourceTypes: data.SourceTypes,
		SourceTemplates: data.SourceTemplates, SourceSensitivePaths: data.SourceSensitivePaths}
	if af.Context != nil {
		if custom, ok := af.Context.Value(oam.PolicyAdditionalContextKey).(map[string]interface{}); ok {
			r.Custom = custom
		}
	}
	r.SuppliedParams = appfile.SuppliedParamKeys(af)
	if view := af.PolicyContext; view != nil {
		imports, custom := view.Source()
		r.PolicyContext = &policyContextSource{Imports: imports, Custom: custom, Plain: view.SourceWithoutImports()}
	}
	r.CueValidation = utilfeature.DefaultMutableFeatureGate.Enabled(features.EnableCueValidation)
	r.UndeclaredParams = utilfeature.DefaultMutableFeatureGate.Enabled(features.ValidateUndeclaredParameters)
	r.UndeclaredTraitParams = utilfeature.DefaultMutableFeatureGate.Enabled(features.ValidateUndeclaredTraitParameters)
	for _, wl := range af.ParsedComponents {
		// As ValidateCUESchematicAppfile: only CUE components render.
		if !rendersInProcess(wl) {
			continue
		}
		c := renderComponent{Name: wl.Name, Type: wl.Type, Template: wl.FullTemplate.TemplateStr,
			Ancestors: levelsOf(wl.FullTemplate), Params: wl.Params, HasTraits: len(wl.Traits) > 0}
		for _, tr := range wl.Traits {
			// Every CUE trait, PostDispatch ones too, which the in-process
			// render skips: rendering more than it does only costs the child.
			if tr.CapabilityCategory != types.CUECategory {
				continue
			}
			c.Traits = append(c.Traits, renderTrait{Name: tr.Name, TypeLabel: tr.GetTypeLabel(),
				Template: tr.Template, Ancestors: levelsOf(tr.FullTemplate), Params: tr.Params})
		}
		r.Components = append(r.Components, c)
	}
	if len(r.Components) == 0 {
		return nil
	}
	payload, err := encodeGuard(opApplicationRender, guardPayload{App: r})
	if err != nil {
		return err
	}
	key := sha256.Sum256(payload)
	memo, _ := ctx.Value(applicationGuardMemoKey{}).(*applicationGuardMemo)
	if memo != nil {
		memo.mu.Lock()
		defer memo.mu.Unlock()
		if memo.done && memo.key == key {
			return memo.err
		}
	}
	err = runGuard(ctx, opApplicationRender, payload)
	var budget *subproc.ErrBudgetExceeded
	if errors.As(err, &budget) {
		err = &ApplicationBudgetError{Size: ApplicationEvalInputSize(app), Metadata: renderMetadataSize(app, af), Budget: budget}
	}
	if memo != nil {
		memo.done, memo.key, memo.err = true, key, err
	}
	return err
}

type applicationGuardMemoKey struct{}

// applicationGuardMemo is the last GuardApplication result under a context
// from WithApplicationGuardMemo, and the hash of the payload it answered.
type applicationGuardMemo struct {
	mu   sync.Mutex
	done bool
	key  [sha256.Size]byte
	err  error
}

// WithApplicationGuardMemo returns a context under which a GuardApplication
// call whose child payload is byte for byte the one the call before it asked
// about returns that call's result instead of asking again. It is for
// validating an update whose spec is unchanged: when the new Application
// fails, the stored one is rendered too, to tell a stored problem from a new
// one, and when it renders the same payload the child's answer is the same,
// so a second spawn would only double what the update costs. Labels and
// annotations go into every render's context, so a stored Application whose
// metadata differs is asked about on its own: otherwise metadata that made the
// new one too costly would pass as a problem the stored one has too.
func WithApplicationGuardMemo(ctx context.Context) context.Context {
	return context.WithValue(ctx, applicationGuardMemoKey{}, &applicationGuardMemo{})
}

// ApplicationBudgetError is GuardApplication's refusal of an Application whose
// render exceeded the child's budget. Its message speaks of the Application
// the tenant wrote, not of a template, and names the flag that would admit it.
type ApplicationBudgetError struct {
	// Size is the Application's ApplicationEvalInputSize, in bytes.
	Size int
	// Metadata is the bytes of the Application's labels and annotations,
	// which every render carries (metadataSize).
	Metadata int
	Budget   *subproc.ErrBudgetExceeded
}

// metadataWorthNaming is the metadata above which a budget refusal names the
// labels and annotations beside the properties: the size at which they cost
// as much as 1KiB of properties.
const metadataWorthNaming = 1 << 10 * contextBytesPerParameterByte

func (e *ApplicationBudgetError) Error() string {
	flag := "--admission-eval-timeout"
	if e.Budget.Kind == subproc.KindMemory {
		flag = "--admission-eval-memory"
	}
	if e.Metadata >= metadataWorthNaming {
		return fmt.Sprintf("rendering the Application's components with their properties (%d KiB) and its labels and annotations (%d KiB) %s; split the Application or reduce its properties or metadata, or raise %s if Applications this large are expected",
			(e.Size+1023)/1024, (e.Metadata+1023)/1024, e.Budget.Exceeded(), flag)
	}
	return fmt.Sprintf("rendering the Application's components with their properties (%d KiB) %s; split the Application or reduce its properties, or raise %s if Applications this large are expected",
		(e.Size+1023)/1024, e.Budget.Exceeded(), flag)
}

func (e *ApplicationBudgetError) Unwrap() error { return e.Budget }

func levelsOf(t *appfile.Template) []level {
	if t == nil {
		return nil
	}
	out := make([]level, 0, len(t.Ancestors))
	for _, a := range t.Ancestors {
		out = append(out, level{Name: a.Name, Template: a.Template})
	}
	return out
}

// renderApplication is the child side of GuardApplication. It renders each
// component and then each of its traits with the engines admission uses,
// without resolving provider functions (definition.WithoutProviderFunctions),
// and goes on past any error, so that a component or trait that fails fast
// here cannot skip work the in-process render would still do. Where admission
// renders more, so does the child: with the parameters admission fills in for
// workflow- and policy-supplied keys, once more against the policy context
// view, and, under EnableCueValidation, once per compile ValidateComponentParams
// makes of the component's parameters. When a policy context check fails,
// admission also re-evaluates once per context.custom key the templates read
// to explain it; the child does not, as the keys come from the definitions,
// not from the Application.
//
// $(...) expressions are left as the strings they are rather than typed from
// their sources' schemas: typing them needs the sources, and a string costs a
// template no more than the type that would replace it.
func renderApplication(ctx context.Context, r *appRender) error {
	if r == nil {
		return nil
	}
	if err := utilfeature.DefaultMutableFeatureGate.SetFromMap(map[string]bool{string(features.EnableCelExpressions): false}); err != nil {
		return err
	}
	ctx = definition.WithoutProviderFunctions(validation.WithValidationOnly(sources.WithTypeOnly(ctx)))
	if r.Custom != nil {
		ctx = context.WithValue(ctx, oam.PolicyAdditionalContextKey, r.Custom)
	}
	for _, c := range r.Components {
		data := velaprocess.ContextData{
			Cluster: multicluster.Local, Namespace: r.Namespace, AppNamespace: r.Namespace,
			AppName: r.Name, CompName: c.Name, AppRevisionName: r.AppRevisionName,
			AppLabels: r.Labels, AppAnnotations: r.Annotations, Ctx: ctx,
			WorkflowName: r.WorkflowName, PublishVersion: r.PublishVersion,
			Components: r.AppComponents, Sources: r.Sources, SourceTypes: r.SourceTypes,
			SourceTemplates: r.SourceTemplates, SourceSensitivePaths: r.SourceSensitivePaths,
		}
		for i := 0; i < paramCompiles(r, c); i++ {
			renderComponentOnce(newRenderContext(data, c, ""), c, c.Template, c.Params)
		}
		for i := 0; i < traitParamCompiles(r); i++ {
			renderTraitParamSchemas(data, c, r.PolicyContext)
		}
		params := c.Params
		if c.HasTraits && len(r.SuppliedParams) > 0 {
			wl := &appfile.Component{Name: c.Name, Type: c.Type, Params: c.Params,
				FullTemplate: &appfile.Template{TemplateStr: c.Template}}
			// A component admission skips the traits of is rendered here all
			// the same, with its own params: rendering more only costs the child.
			if skip, augmented := appfile.ValidationParams(wl, r.SuppliedParams, data); !skip {
				params = augmented
			}
		}
		renderComponentAndTraits(newRenderContext(data, c, ""), c, "", params)
		if pc := r.PolicyContext; pc != nil {
			imports, extra := pc.Imports, pc.Custom
			if chained(c) {
				imports, extra = "", pc.Plain
			}
			open := data
			open.Ctx = sources.WithOpenValues(ctx)
			renderComponentAndTraits(newRenderContext(open, c, extra), c, imports, params)
		}
	}
	return nil
}

// paramCompiles is how many times ValidateComponentParams compiles c's
// template before admission renders it: none without EnableCueValidation;
// otherwise once with the parameters, once more for a chain's root, and twice
// more for the parameter schema under ValidateUndeclaredParameters. The child
// renders c once for each, as a render costs at least such a compile.
func paramCompiles(r *appRender, c renderComponent) int {
	if !r.CueValidation {
		return 0
	}
	n := 1
	if len(c.Ancestors) > 0 {
		n++
	}
	if r.UndeclaredParams {
		n += 2
	}
	return n
}

// traitParamCompiles is how many times admission compiles each trait's
// template for its parameter schema: twice under ValidateUndeclaredTraitParameters.
func traitParamCompiles(r *appRender) int {
	if !r.CueValidation || !r.UndeclaredTraitParams {
		return 0
	}
	return 2
}

// renderTraitParamSchemas renders each trait admission reads the parameter
// schema of, under the policy context view that read is given.
func renderTraitParamSchemas(data velaprocess.ContextData, c renderComponent, pc *policyContextSource) {
	for _, tr := range c.Traits {
		if len(tr.Params) == 0 {
			continue
		}
		imports, extra := "", ""
		if pc != nil {
			imports, extra = pc.Imports, pc.Custom
			if len(tr.Ancestors) > 0 {
				imports, extra = "", pc.Plain
			}
		}
		pCtx := newRenderContext(data, c, extra)
		pCtx.PushData(velaprocess.ContextTraitType, tr.Name)
		_ = definition.NewTraitAbstractEngineWithTypeLabel(tr.Name, tr.TypeLabel, inheritLevels(tr.Ancestors)...).
			Complete(pCtx, appfile.WithPolicyContextImports(tr.Template, imports), tr.Params)
	}
}

// newRenderContext is the process context admission renders c in, with extra
// added to its context file if given.
func newRenderContext(data velaprocess.ContextData, c renderComponent, extra string) wfprocess.Context {
	pCtx := velaprocess.NewContext(data)
	if extra != "" {
		pCtx = appfile.WithPolicyContextFile(pCtx, extra)
	}
	pCtx.PushData(velaprocess.ContextComponentName, c.Name)
	pCtx.PushData(velaprocess.ContextComponentType, c.Type)
	return pCtx
}

func renderComponentOnce(pCtx wfprocess.Context, c renderComponent, template string, params map[string]interface{}) {
	_ = definition.NewComponentAbstractEngine(c.Name, c.Type, inheritLevels(c.Ancestors)...).Complete(pCtx, template, params)
}

// renderComponentAndTraits renders c and its traits in pCtx, each template
// with imports added.
func renderComponentAndTraits(pCtx wfprocess.Context, c renderComponent, imports string, params map[string]interface{}) {
	renderComponentOnce(pCtx, c, appfile.WithPolicyContextImports(c.Template, imports), params)
	for _, tr := range c.Traits {
		pCtx.PushData(velaprocess.ContextTraitType, tr.Name)
		_ = definition.NewTraitAbstractEngineWithTypeLabel(tr.Name, tr.TypeLabel, inheritLevels(tr.Ancestors)...).
			Complete(pCtx, appfile.WithPolicyContextImports(tr.Template, imports), tr.Params)
	}
}

// chained reports a component or trait that extends a definition, whose
// files cannot take the policy context view's imports.
func chained(c renderComponent) bool {
	if len(c.Ancestors) > 0 {
		return true
	}
	for _, tr := range c.Traits {
		if len(tr.Ancestors) > 0 {
			return true
		}
	}
	return false
}

func inheritLevels(ls []level) []inherit.Level {
	out := make([]inherit.Level, 0, len(ls))
	for _, l := range ls {
		out = append(out, inherit.Level{Name: l.Name, Template: l.Template})
	}
	return out
}
