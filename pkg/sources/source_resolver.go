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

package sources

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/oam-dev/kubevela/pkg/cue/cuex/providers/velaconfig"

	"cuelang.org/go/cue"
	cueerrors "cuelang.org/go/cue/errors"
	upstreamcuex "github.com/kubevela/pkg/cue/cuex"
	"github.com/kubevela/workflow/pkg/cue/model/value"
	"github.com/kubevela/workflow/pkg/cue/process"
	"github.com/pkg/errors"
	"k8s.io/klog/v2"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	apitypes "github.com/oam-dev/kubevela/apis/types"
	velacuex "github.com/oam-dev/kubevela/pkg/cue/cuex"
	velaprocess "github.com/oam-dev/kubevela/pkg/cue/process"
	"github.com/oam-dev/kubevela/pkg/cue/render"
	"github.com/oam-dev/kubevela/pkg/definition/cachekey"
	"github.com/oam-dev/kubevela/pkg/definition/propexpr"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/oam/renderscope"
)

// ResolveSourceExpressions substitutes $(...) expressions in a properties blob.
//
// surface names the call site, which decides both what a source may read from
// context and - once the compatibility check lands - whether it may be consumed
// here at all.
func ResolveSourceExpressions(ctx process.Context, params interface{}, surface string) (interface{}, error) {
	if params == nil {
		return nil, nil
	}
	// The gate is read here rather than at each of the four render surfaces, so
	// they cannot drift: a surface that forgot to check would read $(VAR) as an
	// expression on a cluster where the feature is off, which is the failure the
	// gate exists to prevent.
	//
	// Returning params rather than the normalised copy matters. With the feature
	// off this function is a no-op, and a no-op that quietly round-tripped every
	// component's properties through JSON would still turn an int64 into a
	// float64.
	if !ExpressionsEnabledFor(appAnnotationsFrom(ctx)) {
		return params, nil
	}
	// A validation types expressions from their schemas instead of resolving
	// them: the type is all admission can judge, since the value is re-resolved
	// on each reconcile.
	if TypeOnly(ctx.GetCtx()) {
		typed, ok := params.(map[string]interface{})
		if !ok {
			return params, nil
		}
		return TypedParams(ctx, typed, surface)
	}

	bt, err := json.Marshal(params)
	if err != nil {
		return nil, err
	}
	var normalized interface{}
	if err := json.Unmarshal(bt, &normalized); err != nil {
		return nil, err
	}

	// The Application render is one caller of the engine, not the owner of the
	// machinery. Everything specific to it - reading the pushed inputs, flattening
	// the render context, pushing the statuses back - lives here and nowhere else.
	in := sourceInputsFromContext(ctx)
	engine, err := NewSourceEngine(SourceEngineOptions{
		Surface:   surface,
		Context:   contextValuesFor(ctx),
		Bindings:  in.Bindings,
		Types:     in.Types,
		Templates: in.Templates,
		Sensitive: in.Sensitive,
		Store:     in.Store,

		Namespaces:     in.Namespaces,
		ComponentReads: componentScopeFor(ctx, surface),
	})
	if err != nil {
		return nil, err
	}
	res, err := engine.Resolve(ctx.GetCtx(), normalized)
	if len(res.Statuses) > 0 {
		prior, _ := ctx.GetData(SourceResolutionStatusKey).(map[string]SourceResolutionStatus)
		ctx.PushData(SourceResolutionStatusKey, mergeStatuses(prior, res.Statuses))
	}
	if err != nil {
		return nil, err
	}
	return res.Properties, nil
}

// expressionContext pulls the fields this surface declares readable out of
// the render's process context.
func (r *sourceResolver) expressionContext() map[string]interface{} {
	out := map[string]interface{}{}
	for _, field := range propexpr.ContextFor(r.surface).ReadableFields() {
		if v := r.ctxValues[field]; v != nil {
			out[field] = v
		}
	}
	return out
}

type sourceResolver struct {
	// goCtx carries deadlines and cancellation into the fetches a template
	// performs.
	goCtx context.Context
	// ctxValues is the render context an expression and a template may read,
	// already narrowed to what the rules allow. A map rather than a
	// process.Context because reading field values is all either ever did, and
	// requiring the render's own context type would put this feature out of reach
	// of anything that is not an Application render.
	ctxValues map[string]interface{}
	// statuses accumulates what resolved, for the caller to report. Returned
	// rather than pushed back onto a context, so a caller that has no context to
	// push onto still gets it.
	statuses map[string]SourceResolutionStatus
	// readerKind and readerName name the thing currently doing the reading when it
	// is not the surface being rendered. Set while a chained source resolves its
	// own properties, empty otherwise.
	readerKind string
	readerName string
	// surface is the call site this resolver is working on behalf of. It decides
	// what a source may read from context: a chained source resolves inside
	// whichever render triggered the outer binding, so it inherits this too.
	surface         string
	sourceProps     map[string]map[string]interface{}
	sourceTypes     map[string]string
	sourceTemplates map[string]string
	sourceSchemas   map[string]string
	sensitivePaths  map[string][]string
	// sourceNamespaces is definition type -> the namespace it is installed in.
	sourceNamespaces map[string]string
	cacheStore       velaprocess.SourceCacheStore
	compiler         SourceCompiler
	resolved         map[string]map[string]interface{}
	resolving        map[string]bool
	// memoBudget records the bindings resolved has been charged for (see chargeResolved).
	memoBudget resolvedBudget
	// budget is what this render has charged against resolvedBytesBudget, shared with the
	// sub-resolvers of its prefetch.
	budget *renderBudget
	// reservedFor is what each binding reserved for the responses it read, not yet settled
	// into its value's charge (see fetchReservation).
	reservedFor map[string]int64
	// budgetRefused is set when a response a binding read was refused for the budget, or the
	// binding is held for an earlier refusal.
	budgetRefused bool
	// prefetching marks a prefetch sub-resolver. A budget refusal there depends on the order
	// concurrent bindings arrived in, so it records no hold; the lazy path that follows
	// resolves in evaluation order and records the one that counts.
	prefetching bool
	// resolvedSizes holds the sizes the cache reported with the values it served, so charging
	// them does not walk them again.
	resolvedSizes map[string]int64
	// componentReads is the delivered `component` scope.
	componentReads map[string]interface{}
}

// SourceResolutionStatus captures source runtime resolution result.
const (
	// SourceResolutionStatusKey stores per-source runtime resolution statuses in
	// the render context, for a caller that has one.
	SourceResolutionStatusKey = "sourceResolutionStatuses"

	sourceCacheTTL            = 15 * time.Minute
	sourceCacheSyncAtKey      = apitypes.AnnotationConfigLastSyncAt
	sourceCacheAccessedKey    = apitypes.AnnotationConfigLastAccessed
	sourceCacheTTLKey         = apitypes.AnnotationConfigTTL
	sourceCacheTemplateKey    = apitypes.AnnotationConfigTemplate
	sourceCacheDataKey        = "input-properties"
	sourceCachePolicyUseStale = "use-stale"
	sourceCachePolicyFail     = "fail"
)

// CacheNamespace is where cache entries live: with the definitions they are
// bookkeeping about, which is the namespace the controller was told to use
// rather than a fixed "vela-system". An install with a non-default
// systemDefinitionNamespace would otherwise write to a namespace its own chart
// granted it no access to, and every cache write, touch and sweep would be
// Forbidden.
//
// Read through a function rather than copied into a constant: the flag that
// sets it is parsed after package initialisation.
func CacheNamespace() string {
	return oam.SystemDefinitionNamespace
}

// SourceCompiler evaluates a source's CUE template. Satisfied by
// *cuex.Compiler.
//
// An interface rather than the package singleton so a caller can supply its own
// provider set, and so a test can compile without reaching for global state. The
// resolver needs both methods: the template is evaluated with providers, and the
// storage block deliberately without them.
type SourceCompiler interface {
	CompileString(ctx context.Context, src string) (cue.Value, error)
	CompileStringWithOptions(ctx context.Context, src string, opts ...upstreamcuex.CompileOption) (cue.Value, error)
}

// sourceInputs is everything a resolution needs that is not the properties being
// resolved: which bindings exist, what definition backs each, and where values
// are cached.
//
// Explicit rather than pulled from the render context. The Application controller
// pushes these onto process.Context for its own reasons, but a resolver should
// not have to know that protocol to be usable - and a second caller has no
// process.Context to push onto.
type sourceInputs struct {
	// Bindings is spec.sources[].name -> that binding's own properties.
	Bindings map[string]map[string]interface{}
	// Types is binding name -> SourceDefinition type, carrying the pinned
	// revision where one was requested.
	Types map[string]string
	// Templates is definition type -> its CUE template.
	Templates map[string]string
	// Sensitive is definition type -> the paths its schema marks +sensitive.
	Sensitive map[string][]string
	// Namespaces is definition type -> the namespace the definition is
	// installed in. A type missing here is treated as installed outside the
	// system definition namespace.
	Namespaces map[string]string
	// Store persists resolved values. Nil disables caching, which resolves
	// correctly and simply re-fetches.
	Store velaprocess.SourceCacheStore
	// Compiler evaluates source templates. Nil takes the workload compiler, which
	// is what the Application render has always used.
	Compiler SourceCompiler
	// ComponentReads is the delivered `component` scope.
	ComponentReads map[string]interface{}
}

// contextValuesFor flattens the render context into the field values a source may
// read, which is every field the cache-key rules allow. Narrowing to a surface
// happens later, when the source's own context block is rendered.
// appAnnotationsFrom reads the Application's annotations off the render context.
// Every process.Context carries them - NewContext pushes appAnnotations
// unconditionally - so this is the one thing a render knows about the
// Application it belongs to without being handed it.
func appAnnotationsFrom(ctx process.Context) map[string]string {
	switch v := ctx.GetData(velaprocess.ContextAppAnnotations).(type) {
	case map[string]string:
		return v
	case map[string]interface{}:
		out := make(map[string]string, len(v))
		for k, raw := range v {
			if s, ok := raw.(string); ok {
				out[k] = s
			}
		}
		return out
	}
	return nil
}

func contextValuesFor(ctx process.Context) map[string]interface{} {
	rules, err := cachekey.LoadRules()
	if err != nil {
		klog.Warningf("loading cache key rules for source context: %v", err)
		return map[string]interface{}{}
	}
	out := map[string]interface{}{}
	for _, field := range rules.Fields() {
		if v := ctx.GetData(field); v != nil {
			out[field] = v
		}
	}
	// Readable context is a superset of keyed context: a surface may offer fields
	// an expression can read but a key may not be built from.
	for _, surface := range propexpr.SurfaceNames() {
		for _, field := range propexpr.ContextFor(surface).ReadableFields() {
			if _, have := out[field]; have {
				continue
			}
			if v := ctx.GetData(field); v != nil {
				out[field] = v
			}
		}
	}
	return out
}

// sourceInputsFromContext reads what the Application controller pushed. It is the
// bridge from the render context's protocol to explicit inputs, and the only
// place that protocol is understood.
func sourceInputsFromContext(ctx process.Context) sourceInputs {
	in := sourceInputs{
		Bindings:   map[string]map[string]interface{}{},
		Types:      map[string]string{},
		Templates:  map[string]string{},
		Sensitive:  map[string][]string{},
		Namespaces: map[string]string{},
	}
	if v, ok := ctx.GetData(velaprocess.ContextAppSources).(map[string]map[string]interface{}); ok && v != nil {
		in.Bindings = v
	}
	if v, ok := ctx.GetData(velaprocess.ContextAppSourceTypes).(map[string]string); ok && v != nil {
		in.Types = v
	}
	if v, ok := ctx.GetData(velaprocess.ContextAppSourceTemplates).(map[string]string); ok && v != nil {
		in.Templates = v
	}
	if v, ok := ctx.GetData(velaprocess.ContextAppSourceSensitivePaths).(map[string][]string); ok && v != nil {
		in.Sensitive = v
	}
	if v, ok := ctx.GetData(velaprocess.ContextAppSourceNamespaces).(map[string]string); ok && v != nil {
		in.Namespaces = v
	}
	if v, ok := ctx.GetData(velaprocess.ContextAppSourceCacheStore).(velaprocess.SourceCacheStore); ok && v != nil {
		in.Store = v
	}
	return in
}

// newSourceResolver builds a resolver for one render.
//
// ctx is still required, for three things that are genuinely the render's: the
// context values an expression may read, the Go context for I/O, and recording
// what resolved so status can report it.
func newSourceResolver(goCtx context.Context, ctxValues map[string]interface{}, surface string, in sourceInputs) *sourceResolver {
	// Schemas are derived from the templates rather than supplied: they are a
	// projection of the definition, so accepting them separately would allow the
	// two to disagree.
	sourceSchemas := map[string]string{}
	for sourceType, sourceTemplate := range in.Templates {
		schemaExpr, err := extractSourceSchemaExpr(sourceTemplate)
		if err != nil {
			klog.Warningf("extract source schema failed for %s: %v", sourceType, err)
			continue
		}
		if schemaExpr != "" {
			sourceSchemas[sourceType] = schemaExpr
		}
	}
	compiler := in.Compiler
	if compiler == nil {
		compiler = velacuex.SourceCompilerFor(goCtx)
	}
	// Providers that read on the Application's behalf keep to its namespace by this: the one the
	// controller recorded, or else the render's appNamespace. namespace stands in only where there
	// is neither; for a placed component it is where the component is placed.
	if _, recorded := velaconfig.ConsumerNamespaceFrom(goCtx); !recorded {
		ns, _ := ctxValues[velaprocess.ContextAppNamespace].(string)
		if ns == "" {
			ns, _ = ctxValues[velaprocess.ContextNamespace].(string)
		}
		if ns != "" {
			goCtx = velaconfig.WithConsumerNamespace(goCtx, ns)
		}
	}
	return &sourceResolver{
		surface:          surface,
		goCtx:            goCtx,
		ctxValues:        ctxValues,
		statuses:         map[string]SourceResolutionStatus{},
		compiler:         compiler,
		sourceProps:      in.Bindings,
		sourceTypes:      in.Types,
		sourceTemplates:  in.Templates,
		sourceSchemas:    sourceSchemas,
		sensitivePaths:   in.Sensitive,
		sourceNamespaces: in.Namespaces,
		cacheStore:       in.Store,
		componentReads:   in.ComponentReads,
		resolved:         map[string]map[string]interface{}{},
		resolving:        map[string]bool{},
	}
}

// owner names the Application this render is for, as its namespace and name, for a hold that
// is its own (see budgetHoldKey).
func (r *sourceResolver) owner() string {
	ns, _ := r.ctxValues[velaprocess.ContextAppNamespace].(string)
	if ns == "" {
		ns, _ = r.ctxValues[velaprocess.ContextNamespace].(string)
	}
	name, _ := r.ctxValues[velaprocess.ContextAppName].(string)
	return ns + "/" + name
}

// bindingProperties are a binding's properties with their expressions
// substituted, as the binding resolves with them.
func (r *sourceResolver) bindingProperties(sourceName, sourceType string) (map[string]interface{}, error) {
	props, ok := r.sourceProps[sourceName]
	if !ok || props == nil {
		return map[string]interface{}{}, nil
	}
	// A source's own properties may read an earlier source. Those reads belong
	// to this binding, not to the component whose render happened to trigger
	// the chain - without this the chain is invisible and the reads look like
	// the component made them directly.
	prevKind, prevName := r.readerKind, r.readerName
	r.readerKind, r.readerName = "source", sourceName
	resolvedPropsNode, err := resolveSourceNode(props, r)
	r.readerKind, r.readerName = prevKind, prevName
	if err != nil {
		r.setSourceStatus(sourceName, sourceType, PhaseFailed, err.Error(), "", "")
		return nil, errors.WithMessagef(err, "resolve source properties for %s", sourceName)
	}
	rp, ok := resolvedPropsNode.(map[string]interface{})
	if !ok {
		err := fmt.Errorf("resolved source properties for %s are invalid", sourceName)
		r.setSourceStatus(sourceName, sourceType, PhaseFailed, err.Error(), "", "")
		return nil, err
	}
	return rp, nil
}

// resolve returns a binding's value, resolving it if this render has not
// already, and memoising the result for the rest of the render.
func (r *sourceResolver) resolve(sourceName string) (values map[string]interface{}, err error) {
	if v, ok := r.resolved[sourceName]; ok {
		return v, nil
	}
	if r.resolving[sourceName] {
		err := fmt.Errorf("circular source dependency detected at %q", sourceName)
		return r.fail(sourceName, "", "", err, "")
	}
	r.resolving[sourceName] = true
	defer delete(r.resolving, sourceName)

	sourceType, ok := r.sourceTypes[sourceName]
	if !ok || sourceType == "" {
		err := fmt.Errorf("source %q not found", sourceName)
		return r.fail(sourceName, "", "", err, "")
	}
	sourceTemplate, ok := r.sourceTemplates[sourceType]
	if !ok || sourceTemplate == "" {
		err := fmt.Errorf("source definition %q for source %q is missing cue template", sourceType, sourceName)
		return r.fail(sourceName, sourceType, "", err, "")
	}
	resolvedProps, err := r.bindingProperties(sourceName, sourceType)
	if err != nil {
		return nil, err
	}
	paramFile := velaprocess.ParameterFieldName + ": {}"
	if len(resolvedProps) > 0 {
		raw, err := json.Marshal(resolvedProps)
		if err != nil {
			r.setSourceStatus(sourceName, sourceType, PhaseFailed, err.Error(), "", "")
			return nil, errors.WithMessagef(err, "marshal properties for source %s", sourceName)
		}
		paramFile = fmt.Sprintf("%s: %s", velaprocess.ParameterFieldName, string(raw))
	}
	cachePolicy, identity, err := r.keyedCachePolicy(sourceName, sourceType, sourceTemplate, resolvedProps)
	if err != nil {
		return r.fail(sourceName, sourceType, "", err, "")
	}
	stored, err := r.readSourceCache(cachePolicy.Key, cachePolicy.TTL)
	if err != nil {
		klog.Warningf("read source cache failed for %s: %v", sourceName, err)
		// a refused read is no stored value, so nothing of it is served stale below
		stored = velaprocess.SourceCacheRead{}
	} else if stored.Found {
		// A stored value has been through JSON. Retyping it against the schema
		// is what makes a cache hit and a fresh resolution mean the same thing
		// to an expression.
		stored.Data = r.typeToSchema(sourceTemplate, stored.Data)
		if !stored.Stale {
			r.resolved[sourceName] = stored.Data
			r.noteResolvedSize(sourceName, stored.Size)
			r.setSourceStatus(sourceName, sourceType, PhaseResolved, "", cachePolicy.Key, formatExpiry(stored.ExpiresAt))
			return stored.Data, nil
		}
	}
	// What a failed refresh below may fall back on.
	fallback := staleFallback{name: sourceName, sourceType: sourceType, policy: cachePolicy, stored: stored, started: time.Now()}

	// A refresh that failed recently is not asked again until its hold expires.
	// Putting the template's fetch to a dead upstream on every reconcile asks it
	// nothing it can answer, and the binding's outcome is the same either way:
	// the stored value where the definition allows it, and the failure that put
	// the hold there where it does not.
	if hold, held := heldRefresh(cachePolicy.Key, time.Now()); held {
		if v, ok := r.serveStale(fallback, "refresh failed recently; serving stale cached value"); ok {
			return v, nil
		}
		if hold.cause != nil {
			return r.fail(sourceName, sourceType, cachePolicy.Key, hold.cause,
				fmt.Sprintf("refresh failed; next attempt in %s", time.Until(hold.retryAt).Round(time.Second)))
		}
	}

	// A budget refusal holds this Application's refresh of the entry the same way: the next
	// render does not fetch again what the last one could not take, and reports why.
	budgetHold := budgetHoldKey(cachePolicy.Key, r.owner())
	if hold, held := heldRefresh(budgetHold, time.Now()); held {
		// The render fails on this binding for the budget as surely as on a fresh refusal, so
		// prefetch keeps none of its other values either.
		r.budgetRefused = true
		return r.fail(sourceName, sourceType, cachePolicy.Key, hold.cause,
			fmt.Sprintf("refused for the budget; next attempt in %s", time.Until(hold.retryAt).Round(time.Second)))
	}

	// A source is compiled against the context its cache identity covers, not the
	// component's - so it cannot depend on anything the key ignores.
	c, err := sourceTemplateContext(r.ctxValues, sourceName, r.surface, cachePolicy.KeyInputs)
	if err != nil {
		return r.fail(sourceName, sourceType, cachePolicy.Key, err, "")
	}
	// What the template reads is reserved before CUE parses it (see fetchReservation).
	fetch, fetchCtx := r.beginFetch(sourceName)
	// A refused read names this SourceDefinition as it is installed, not only
	// the definition it is resolved for.
	defName := sourceDefinitionName(sourceType)
	fetchCtx = renderscope.WithReader(fetchCtx, renderscope.DefinitionRef{Kind: v1beta1.SourceDefinitionKind, Name: defName,
		Namespace: r.sourceNamespaces[sourceType]})
	fetchCtx, fallback.refused = renderscope.WithRefusalRecord(fetchCtx)
	defer func() { fetch.finish(values, err) }()
	val, err := r.compiler.CompileString(fetchCtx, strings.Join([]string{
		render.Template(sourceTemplate), paramFile, c,
	}, "\n"))
	if err != nil {
		// A response refused for the budget is this render's limit, not the upstream's
		// failure: no stale value stands in for it, and no hold on the entry delays other
		// Applications. It backs off like any failed refresh, though, under a hold of this
		// Application's own: without one, every reconcile fetched the response again only to
		// refuse it.
		if refused := fetch.refusal(); refused != nil {
			r.budgetRefused = true
			if !r.prefetching {
				recordRefreshFailureSince(budgetHold, cachePolicy.TTL, fallback.started, time.Now(), refused, false)
			}
			return r.fail(sourceName, sourceType, cachePolicy.Key, refused, "")
		}
		if v, ok := r.refreshFailed(fallback, "refresh failed; serving stale cached value", err); ok {
			return v, nil
		}
		return r.fail(sourceName, sourceType, cachePolicy.Key, err,
			fmt.Sprintf("compile source definition %s", sourceType))
	}
	if userErrs := render.UserErrors(val, "source definition", sourceType); len(userErrs) > 0 {
		// One error for both paths: a hold reports the cause it recorded, so a
		// caller matching on the type reads the same entries whether it is
		// looking at the fresh failure or the held one.
		reported := &DefinitionError{
			message: fmt.Sprintf("source definition %s reported errors: %s", sourceType, strings.Join(userErrs, "; ")),
			User:    userErrs,
		}
		if v, ok := r.refreshFailed(fallback, "refresh reported errors; serving stale cached value", reported); ok {
			return v, nil
		}
		return r.fail(sourceName, sourceType, cachePolicy.Key, reported, "")
	}
	output := map[string]interface{}{}
	if err := val.LookupPath(value.FieldPath(velaprocess.OutputFieldName)).Decode(&output); err != nil {
		if v, ok := r.refreshFailed(fallback, "refresh failed; serving stale cached value", err); ok {
			return v, nil
		}
		return r.fail(sourceName, sourceType, cachePolicy.Key, err,
			fmt.Sprintf("decode output for source definition %s", sourceType))
	}
	if err := r.validateResolvedOutput(sourceType, sourceTemplate, output); err != nil {
		var mismatches []string
		for _, e := range cueerrors.Errors(err) {
			mismatches = append(mismatches, e.Error())
		}
		reported := &DefinitionError{message: err.Error(), Schema: mismatches, cause: err}
		if v, ok := r.refreshFailed(fallback, "refresh failed; serving stale cached value", reported); ok {
			return v, nil
		}
		return r.fail(sourceName, sourceType, cachePolicy.Key, reported,
			fmt.Sprintf("validate output against schema for source definition %s", sourceType))
	}
	clearRefreshBackoff(cachePolicy.Key)
	clearRefreshBackoff(budgetHold)
	r.resolved[sourceName] = output
	expiresAt := time.Now().Add(cachePolicy.TTL).Format(time.RFC3339)
	if err := r.writeSourceCache(cachePolicy.Key, sourceType, output, cachePolicy.TTL,
		cachePolicy.KeyInputs, identity); err != nil {
		if errors.Is(err, ErrSourceCacheNotPersisted) {
			// A limit, not a fault: the in-memory layer still holds the value.
			klog.V(2).Infof("source cache entry for %s not persisted: %v", sourceName, err)
		} else {
			klog.Warningf("write source cache failed for %s: %v", sourceName, err)
		}
	}
	// Only now is the gate's room given back: the persistent cache write renders the value
	// through its Config template, a CUE evaluation of the value's JSON that costs more than
	// the parse did (see evalBytesPerReadByte).
	fetch.decoded()
	r.setSourceStatus(sourceName, sourceType, PhaseResolved, "", cachePolicy.Key, expiresAt)
	return output, nil
}
