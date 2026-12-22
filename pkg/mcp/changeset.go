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

package mcp

import (
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strings"

	wfTypesv1alpha1 "github.com/kubevela/pkg/apis/oam/v1alpha1"
	"github.com/kubevela/pkg/cel/template"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/oam"
)

// Change actions.
const (
	ActionAdd    = "ADD"
	ActionModify = "MODIFY"
	ActionRemove = "REMOVE"
)

// maxFieldChanges bounds the field entries listed per resource.
const maxFieldChanges = 50

// FieldChange is one leaf that differs between the base and target render.
// Values are redacted and shortened; the path is a dotted JSON path with
// list indexes in brackets.
type FieldChange struct {
	Path string `json:"path" jsonschema:"Dotted path of the leaf that differs, list indexes in brackets."`
	From any    `json:"from,omitempty" jsonschema:"Value in the base render, redacted and shortened. Absent when the leaf is new."`
	To   any    `json:"to,omitempty" jsonschema:"Value in the target render, redacted and shortened. Absent when the leaf is removed."`
}

// ResourceChange is one rendered object that differs.
type ResourceChange struct {
	Component  string        `json:"component,omitempty" jsonschema:"Component that renders this object."`
	APIVersion string        `json:"apiVersion"`
	Kind       string        `json:"kind"`
	Namespace  string        `json:"namespace,omitempty"`
	Name       string        `json:"name"`
	Action     string        `json:"action" jsonschema:"ADD, MODIFY or REMOVE."`
	Fields     []FieldChange `json:"fields,omitempty" jsonschema:"Leaves that differ, for MODIFY only."`
	// FieldsTruncated is set when more than maxFieldChanges leaves differ.
	FieldsTruncated bool `json:"fieldsTruncated,omitempty" jsonschema:"True when more leaves differ than are listed."`
	// byPolicy is set when a policy renders the object; Component then
	// holds the policy's name.
	byPolicy bool
	// refersToWorkload is set for an object whose spec.workloadRef hands it
	// a workload the render does not show, such as an Argo Rollout that
	// takes over an existing Deployment.
	refersToWorkload bool
	// examined is every leaf the classifier judges: all differing leaves
	// of a MODIFY, past the cap on Fields, and all leaves of an ADD. It is
	// never part of a result.
	examined []FieldChange
}

// ChangeSet is everything the classifier and the reader need about a
// proposed change. It is computed from two renders and two Application
// specs and holds no cluster handles, so it can be classified offline.
type ChangeSet struct {
	// NewApplication is true when no revision of the Application exists.
	NewApplication bool             `json:"newApplication" jsonschema:"True when no revision of the Application exists, so everything is new."`
	Resources      []ResourceChange `json:"resources" jsonschema:"Rendered objects that would be added, modified or removed."`
	// ComponentsAdded and ComponentsRemoved compare the declared components.
	ComponentsAdded   []string `json:"componentsAdded,omitempty" jsonschema:"Components declared in the target and not in the base."`
	ComponentsRemoved []string `json:"componentsRemoved,omitempty" jsonschema:"Components declared in the base and not in the target."`
	// PlacementChanged is true when a topology policy changed or the
	// Application moved namespace.
	PlacementChanged bool `json:"placementChanged" jsonschema:"True when a topology policy or the namespace changed."`
	// GateRemoved is true when a suspend step that preceded the first deploy
	// step in the base is absent in the target.
	GateRemoved bool `json:"gateRemoved" jsonschema:"True when a suspend step before the first deploy step was removed."`
	// WorkflowChanged is true when the declared workflow differs at all.
	WorkflowChanged bool `json:"workflowChanged" jsonschema:"True when the declared workflow differs at all."`
	// PoliciesChanged lists policy names whose type or properties changed.
	PoliciesChanged []string `json:"policiesChanged,omitempty" jsonschema:"Names of policies whose type or properties changed."`
	// ComponentsChanged lists components declared on both sides whose
	// declaration differs, whether or not their rendered objects do.
	ComponentsChanged []string `json:"componentsChanged,omitempty" jsonschema:"Components declared on both sides whose declaration differs, whether or not they render different objects."`
	// SourcesChanged is true when spec.sources differs.
	SourcesChanged bool `json:"sourcesChanged,omitempty" jsonschema:"True when the Application's sources differ."`
	// RuntimeInputs lists the parameters the workflow fills in when it
	// runs, from another component's or step's outputs or from $( )
	// expressions. The render cannot know their values, so the objects
	// listed are incomplete there.
	// OwnershipPolicies lists the declared policies that change how the
	// controller writes, keeps or adopts objects, as "name (type)".
	OwnershipPolicies []string `json:"ownershipPolicies,omitempty" jsonschema:"Declared policies that change how objects are written, kept or adopted, such as take-over, which overwrites an existing object no Application manages. An ADD under take-over or shared-resource may replace or share an object that already exists. Direct mode refuses those two."`
	RuntimeInputs     []string `json:"runtimeInputs,omitempty" jsonschema:"Parameters the workflow fills from other components' or steps' outputs when it runs, and properties holding $( ) expressions in an Application that opts in to them. The rendered objects do not show their values, so the change set is incomplete for them. Direct mode refuses such an Application."`
	// NotRendered lists components vela mcp could not render on either
	// side, so their objects are left out of Resources.
	NotRendered []string `json:"notRendered,omitempty" jsonschema:"Components vela mcp could not render (a helmchart, a source-using component, or a definition reaching outside its namespace); their changes are not in this change set."`
	// PoliciesNotRendered lists policies vela mcp could not render on
	// either side. A rendered policy object does not record which policy
	// wrote it, so one the other side rendered stays in Resources. Each
	// side names its own policies, so where a name on one side is the same
	// text as another policy's on the other, they are one entry, with one
	// side's reason.
	PoliciesNotRendered []string `json:"policiesNotRendered,omitempty" jsonschema:"Policies vela mcp could not render on either side (a definition reaching outside its namespace, or no component rendered to give it context); what they write on that side is not in this change set, so an object the other side rendered for one may show as ADD or REMOVE."`
}

// ignoredLeaf lists paths that differ between every render and carry no
// intent: revision bookkeeping the controller stamps on each object.
var ignoredLeaf = []string{
	"metadata.labels.app.oam.dev/appRevision",
	"metadata.annotations.app.oam.dev/publishVersion",
	"metadata.annotations.app.oam.dev/deployVersion",
	"metadata.annotations.oam.dev/render-hash",
	"metadata.annotations.app.oam.dev/last-applied-time",
	// The controller stamps its version on the Application it stores in a
	// revision, and renders carry it onto every object; a document the user
	// submits does not, so it would otherwise read as a removal.
	"metadata.annotations.oam.dev/kubevela-version",
}

// buildChangeSet compares a base render (nil for a new Application) with
// the target render.
func buildChangeSet(base, target *rendered) ChangeSet {
	cs := ChangeSet{Resources: []ResourceChange{}}
	// A component either side could not render is left out of both, so its
	// objects do not show as added or removed.
	unseen := map[string]bool{}
	for _, r := range []*rendered{base, target} {
		if r != nil {
			for name := range r.notRendered {
				unseen[name] = true
			}
		}
	}
	if len(unseen) > 0 {
		for _, r := range []*rendered{base, target} {
			if r != nil {
				r.drop(unseen)
			}
		}
		for name := range unseen {
			cs.NotRendered = append(cs.NotRendered, name)
		}
		sort.Strings(cs.NotRendered)
	}
	policiesUnseen := map[string]bool{}
	for _, r := range []*rendered{base, target} {
		if r != nil {
			for name := range r.policiesNotRendered {
				policiesUnseen[name] = true
			}
		}
	}
	for name := range policiesUnseen {
		cs.PoliciesNotRendered = append(cs.PoliciesNotRendered, name)
	}
	sort.Strings(cs.PoliciesNotRendered)
	if base == nil {
		cs.NewApplication = true
	}
	owner, namespace := map[string]string{}, map[string]string{}
	// byPolicy marks the objects a policy renders: their owner is a policy
	// name, which can equal a component's.
	byPolicy := map[string]bool{}
	note := func(rs []RenderedResource, policy bool) {
		for _, r := range rs {
			key := resourceKey(r.APIVersion, r.Kind, r.Namespace, r.Name)
			if _, ok := owner[key]; !ok {
				owner[key], namespace[key], byPolicy[key] = r.Component, r.Namespace, policy
			}
		}
	}
	note(target.resources, false)
	note(target.policyResources, true)
	if base != nil {
		note(base.resources, false)
		note(base.policyResources, true)
	}
	keys := map[string]bool{}
	for k := range target.objects {
		keys[k] = true
	}
	if base != nil {
		for k := range base.objects {
			keys[k] = true
		}
	}
	sorted := make([]string, 0, len(keys))
	for k := range keys {
		sorted = append(sorted, k)
	}
	sort.Strings(sorted)
	for _, key := range sorted {
		var oldObj, newObj *unstructured.Unstructured
		if base != nil {
			oldObj = base.objects[key]
		}
		newObj = target.objects[key]
		rc := compareObjects(oldObj, newObj)
		if rc == nil {
			continue
		}
		rc.Component, rc.byPolicy = owner[key], byPolicy[key]
		// The namespace the render and the apply use, which a definition
		// that leaves it blank does not carry on the object itself.
		if ns := namespace[key]; ns != "" {
			rc.Namespace = ns
		}
		cs.Resources = append(cs.Resources, *rc)
	}
	cs.RuntimeInputs = runtimeInputs(target.app)
	cs.OwnershipPolicies = ownershipPolicies(target.app)
	if base == nil {
		// Every policy of a new Application is new. None is scored as a
		// change, but each is listed, so a placement or ownership policy is
		// never applied without being shown.
		cs.PoliciesChanged = policiesChanged(&v1beta1.Application{}, target.app)
	}
	if base != nil {
		cs.ComponentsAdded, cs.ComponentsRemoved = componentDelta(base.app, target.app)
		cs.PlacementChanged = placementChanged(base.app, target.app)
		cs.PoliciesChanged = policiesChanged(base.app, target.app)
		cs.WorkflowChanged = !reflect.DeepEqual(base.app.Spec.Workflow, target.app.Spec.Workflow)
		cs.ComponentsChanged = componentsChanged(base.app, target.app)
		cs.SourcesChanged = !reflect.DeepEqual(base.app.Spec.Sources, target.app.Spec.Sources)
		cs.GateRemoved = hasGate(base.app) && !hasGate(target.app)
	}
	compNames, policyNames := renderedDisplayNames(base, target)
	cs.ComponentsAdded = displayEach(compNames, cs.ComponentsAdded)
	cs.ComponentsRemoved = displayEach(compNames, cs.ComponentsRemoved)
	cs.ComponentsChanged = displayEach(compNames, cs.ComponentsChanged)
	cs.PoliciesChanged = displayEach(policyNames, cs.PoliciesChanged)
	cs.NotRendered = displayEach(compNames, cs.NotRendered)
	cs.PoliciesNotRendered = displayEach(policyNames, cs.PoliciesNotRendered)
	// Each resource names its owner the same way, so the risk rules match
	// a changed render to its changed component.
	for i := range cs.Resources {
		names := compNames
		if cs.Resources[i].byPolicy {
			names = policyNames
		}
		cs.Resources[i].Component = displayEach(names, []string{cs.Resources[i].Component})[0]
	}
	return cs
}

// compareObjects returns nil when the objects are equal after ignoring
// revision bookkeeping.
func compareObjects(oldObj, newObj *unstructured.Unstructured) *ResourceChange {
	var ref *unstructured.Unstructured
	action := ActionModify
	switch {
	case oldObj == nil && newObj == nil:
		return nil
	case oldObj == nil:
		action, ref = ActionAdd, newObj
	case newObj == nil:
		action, ref = ActionRemove, oldObj
	default:
		ref = newObj
	}
	rc := &ResourceChange{APIVersion: ref.GetAPIVersion(), Kind: ref.GetKind(), Namespace: ref.GetNamespace(), Name: ref.GetName(), Action: action}
	if _, ok, _ := unstructured.NestedFieldNoCopy(ref.Object, "spec", "workloadRef"); ok {
		rc.refersToWorkload = true
	}
	payload := payloadFields(ref.Object)
	switch action {
	case ActionRemove:
		return rc
	case ActionAdd:
		// A new object lists no fields, but the classifier judges every leaf
		// it sets, so a privileged or exposed object is seen.
		newLeaves, newShown := leaves(newObj.Object), shownLeaves(newObj.Object)
		sortedPaths := make([]string, 0, len(newLeaves))
		for p := range newLeaves {
			if !isIgnoredLeaf(p) {
				sortedPaths = append(sortedPaths, p)
			}
		}
		sort.Strings(sortedPaths)
		for _, p := range sortedPaths {
			rc.examined = append(rc.examined, FieldChange{Path: identPath(p), To: shownLeaf(payload, p, newLeaves[p], newShown)})
		}
		return rc
	}
	oldLeaves, newLeaves := leaves(oldObj.Object), leaves(newObj.Object)
	// Changes are found on the raw objects; the values shown come from
	// redacted copies, which carry the sibling context (an env entry's name)
	// that a single leaf path does not.
	oldShown, newShown := shownLeaves(oldObj.Object), shownLeaves(newObj.Object)
	paths := map[string]bool{}
	for p := range oldLeaves {
		paths[p] = true
	}
	for p := range newLeaves {
		paths[p] = true
	}
	sortedPaths := make([]string, 0, len(paths))
	for p := range paths {
		if isIgnoredLeaf(p) {
			continue
		}
		sortedPaths = append(sortedPaths, p)
	}
	sort.Strings(sortedPaths)
	for _, p := range sortedPaths {
		from, hadFrom := oldLeaves[p]
		to, hadTo := newLeaves[p]
		if hadFrom && hadTo && reflect.DeepEqual(from, to) {
			continue
		}
		rc.examined = append(rc.examined, FieldChange{Path: identPath(p), From: shownLeaf(payload, p, from, oldShown), To: shownLeaf(payload, p, to, newShown)})
	}
	if len(rc.examined) == 0 {
		return nil
	}
	// Every differing leaf is classified on its full path; only the listing
	// is capped, in count and in path length.
	n := min(len(rc.examined), maxFieldChanges)
	rc.Fields, rc.FieldsTruncated = make([]FieldChange, n), len(rc.examined) > maxFieldChanges
	for i, f := range rc.examined[:n] {
		f.Path = truncateText(f.Path)
		rc.Fields[i] = f
	}
	return rc
}

// leaves flattens an object into path to scalar value. Lists are indexed,
// so a reordered list reads as a change, which for Kubernetes containers
// and env it is.
func leaves(v any) map[string]any {
	out := map[string]any{}
	// Two keys can print as one path (a key with a dot, or one written as
	// another's quoted form). Keys are walked in order and a repeated path
	// gets a #n suffix, so no leaf is dropped and the numbering does not
	// depend on map order.
	put := func(p string, v any) {
		if _, dup := out[p]; dup {
			for n := 2; ; n++ {
				q := fmt.Sprintf("%s#%d", p, n)
				if _, taken := out[q]; !taken {
					p = q
					break
				}
			}
		}
		out[p] = v
	}
	var walk func(prefix string, v any)
	walk = func(prefix string, v any) {
		switch t := v.(type) {
		case map[string]any:
			// An empty map carries no value of its own: what matters is the
			// leaves that disappeared from it, which the other side lists.
			if len(t) == 0 {
				return
			}
			names := redactedKeyNames(t)
			keys := make([]string, 0, len(t))
			for k := range t {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				walk(joinPath(prefix, names[k]), t[k])
			}
		case []any:
			if len(t) == 0 {
				put(prefix, []any{})
				return
			}
			for i, val := range t {
				walk(fmt.Sprintf("%s[%d]", prefix, i), val)
			}
		default:
			put(prefix, v)
		}
	}
	walk("", v)
	return out
}

// shownLeaves is leaves of redactMap(obj), keyed by obj's own paths: each
// key of the redacted copy is matched to the key it was written from, so a
// key that cleaning rewrites still finds its value. Where redaction replaced
// a map or list, the replacement sits at that map or list's path.
func shownLeaves(obj map[string]any) map[string]any {
	out := map[string]any{}
	put := func(p string, v any) {
		if _, dup := out[p]; dup {
			for n := 2; ; n++ {
				q := fmt.Sprintf("%s#%d", p, n)
				if _, taken := out[q]; !taken {
					p = q
					break
				}
			}
		}
		out[p] = v
	}
	var walk func(prefix string, raw, red any)
	walk = func(prefix string, raw, red any) {
		switch r := raw.(type) {
		case map[string]any:
			rm, ok := red.(map[string]any)
			if !ok {
				put(prefix, red)
				return
			}
			if len(r) == 0 {
				return
			}
			names := redactedKeyNames(r)
			keys := make([]string, 0, len(r))
			for k := range r {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				if v, ok := rm[names[k]]; ok {
					walk(joinPath(prefix, names[k]), r[k], v)
				}
			}
		case []any:
			rl, ok := red.([]any)
			if !ok {
				put(prefix, red)
				return
			}
			if len(r) == 0 {
				put(prefix, []any{})
				return
			}
			for i := range r {
				if i < len(rl) {
					walk(fmt.Sprintf("%s[%d]", prefix, i), r[i], rl[i])
				}
			}
		default:
			put(prefix, red)
		}
	}
	walk("", obj, redactMap(obj))
	return out
}

// pathKey is a map key as written when cleaning leaves it alone, else
// quoted, so a key that hides characters or breaks the line is shown
// escaped. identKey adds a suffix where two keys would read the same.
func pathKey(k string) string {
	if ident(k) == k {
		return k
	}
	return quoteIdent(k)
}

func joinPath(prefix, k string) string {
	if prefix == "" {
		return k
	}
	return prefix + "." + k
}

func isIgnoredLeaf(p string) bool {
	for _, ig := range ignoredLeaf {
		if p == ig {
			return true
		}
	}
	// Server-owned records. Older controllers copy them from the
	// Application onto every rendered object; they are never user intent.
	if strings.HasPrefix(p, "metadata.annotations."+mcpAnnotationPrefix) {
		return true
	}
	// These embed a serialized object, credentials included, which the
	// line patterns cannot redact reliably, so they are never compared.
	for _, a := range embeddedObjectAnnotations {
		if p == "metadata.annotations."+a {
			return true
		}
	}
	return strings.HasPrefix(p, "metadata.managedFields") || p == "metadata.resourceVersion" || p == "metadata.uid" || p == "metadata.generation" || p == "metadata.creationTimestamp"
}

// shownLeaf is the value a change reports for one side: nothing of a
// Secret or ConfigMap payload (the fields payloadFields names), the
// redacted copy's value where redaction replaced the leaf or any map or
// list above it, and otherwise the raw value through the key and text
// rules.
func shownLeaf(payload []string, path string, raw any, shown map[string]any) any {
	if raw == nil {
		return nil
	}
	for _, field := range payload {
		if path == field || strings.HasPrefix(path, field+".") || strings.HasPrefix(path, field+"[") {
			return redactedValue
		}
	}
	v, ok := shown[path]
	if ok && v == redactedValue {
		return redactedValue
	}
	if !ok {
		// The redacted copy has no such leaf: redaction replaced a map or
		// list above it, so the raw value is one redaction chose not to keep
		// at this path.
		return redactedValue
	}
	// redactMap replaces the whole value of a secret-like key, so the
	// redacted copy holds the ancestor's path and none of its children.
	for i := 1; i < len(path); i++ {
		if path[i] != '.' && path[i] != '[' {
			continue
		}
		if v, ok := shown[path[:i]]; ok && v == redactedValue {
			return redactedValue
		}
	}
	return redactLeaf(path, raw)
}

// redactLeaf applies the key and value redaction rules to one leaf.
func redactLeaf(path string, v any) any {
	if v == nil {
		return nil
	}
	last := path
	if i := strings.LastIndex(path, "."); i >= 0 {
		last = path[i+1:]
	}
	if secretKey.MatchString(last) || strings.Contains(path, "stringData") {
		return redactedValue
	}
	if s, ok := v.(string); ok {
		return text(s)
	}
	raw, err := json.Marshal(v)
	if err == nil && len(raw) > maxTextLen {
		return truncateText(string(raw))
	}
	return v
}

func componentDelta(oldApp, newApp *v1beta1.Application) (added, removed []string) {
	oldNames, newNames := map[string]bool{}, map[string]bool{}
	for _, c := range oldApp.Spec.Components {
		oldNames[c.Name] = true
	}
	for _, c := range newApp.Spec.Components {
		newNames[c.Name] = true
		if !oldNames[c.Name] {
			added = append(added, c.Name)
		}
	}
	for _, c := range oldApp.Spec.Components {
		if !newNames[c.Name] {
			removed = append(removed, c.Name)
		}
	}
	return added, removed
}

// componentsChanged names components declared on both sides whose
// declaration differs: type, properties, traits, dependencies, inputs or
// outputs.
func componentsChanged(oldApp, newApp *v1beta1.Application) []string {
	old := map[string]string{}
	for _, c := range oldApp.Spec.Components {
		raw, _ := json.Marshal(c)
		old[c.Name] = string(raw)
	}
	var changed []string
	for _, c := range newApp.Spec.Components {
		prev, ok := old[c.Name]
		if !ok {
			continue
		}
		if raw, _ := json.Marshal(c); string(raw) != prev {
			changed = append(changed, c.Name)
		}
	}
	sort.Strings(changed)
	return changed
}

func placementChanged(oldApp, newApp *v1beta1.Application) bool {
	if oldApp.Namespace != newApp.Namespace {
		return true
	}
	return !reflect.DeepEqual(policiesOfType(oldApp, "topology"), policiesOfType(newApp, "topology"))
}

func policiesOfType(app *v1beta1.Application, t string) map[string]string {
	out := map[string]string{}
	for _, p := range app.Spec.Policies {
		if p.Type != t {
			continue
		}
		props := ""
		if p.Properties != nil {
			props = string(p.Properties.Raw)
		}
		out[p.Name] = props
	}
	return out
}

// policiesChanged lists the policies, named by policyNames, whose type or
// properties differ between oldApp and newApp.
func policiesChanged(oldApp, newApp *v1beta1.Application) []string {
	index := func(app *v1beta1.Application) map[string]string {
		out := map[string]string{}
		names := policyNames(app.Spec.Policies)
		for i, p := range app.Spec.Policies {
			props := ""
			if p.Properties != nil {
				props = string(p.Properties.Raw)
			}
			out[names[i]] = p.Type + ":" + props
		}
		return out
	}
	oldP, newP := index(oldApp), index(newApp)
	changed := map[string]bool{}
	for name, v := range oldP {
		if newP[name] != v {
			changed[name] = true
		}
	}
	for name, v := range newP {
		if oldP[name] != v {
			changed[name] = true
		}
	}
	names := make([]string, 0, len(changed))
	for n := range changed {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// deploySteps are the step types that apply the rendered resources.
var deploySteps = map[string]bool{"deploy": true, "apply-component": true, "builtin-apply-component": true, "apply-application": true}

// hasGate reports whether a suspend step precedes the first deploy step,
// which is the shape gated mode relies on. A step-group counts by its
// sub-steps, which run side by side: one that deploys is the first deploy
// even when it also suspends, and one that only suspends is a gate.
func hasGate(app *v1beta1.Application) bool {
	if app.Spec.Workflow == nil {
		return false
	}
	for _, s := range app.Spec.Workflow.Steps {
		switch {
		case s.Type == "suspend":
			return true
		case deploySteps[s.Type]:
			return false
		case s.Type == "step-group":
			suspends := false
			for _, sub := range s.SubSteps {
				if deploySteps[sub.Type] {
					return false
				}
				suspends = suspends || sub.Type == "suspend"
			}
			if suspends {
				return true
			}
		}
	}
	return false
}

// identPath is a leaf path as a change reports it: its keys come from the
// document or the render, so hidden characters are stripped like any
// other identifier. The classifier reads the cleaned path too.
func identPath(p string) string {
	return sanitize(p)
}

// runtimeInputs names every component parameter, and every parameter of a
// step that applies components, that the workflow fills from an output
// when it runs. The controller writes each into the component's properties
// (convertStepProperties, fillInputs) after the render the diff shows, so
// any of them can change what is written and where: a namespace, a service
// account, an image.
//
// For an Application that opts in to $( ) property expressions, every
// component, trait, policy and deploy step whose properties hold one is
// named too: the controller resolves them when it deploys.
func runtimeInputs(app *v1beta1.Application) []string {
	var out []string
	comps, pols, steps := componentDisplayNames(app), policyDisplayNames(app), stepDisplayNames(app)
	expressions := app.Annotations[oam.AnnotationCelExpressions] == "true"
	expr := func(what string, props *runtime.RawExtension) {
		if !expressions || props == nil || len(props.Raw) == 0 {
			return
		}
		var v any
		if err := json.Unmarshal(props.Raw, &v); err != nil || template.HasExpression(v) {
			out = append(out, what+" has a $( ) property expression")
		}
	}
	for _, c := range app.Spec.Components {
		for _, in := range c.Inputs {
			out = append(out, fmt.Sprintf("component %s sets %s from input %q", displayName(comps, c.Name), ident(in.ParameterKey), ident(in.From)))
		}
		expr("component "+displayName(comps, c.Name), c.Properties)
		for _, t := range c.Traits {
			expr(fmt.Sprintf("trait %s of component %s", ident(t.Type), displayName(comps, c.Name)), t.Properties)
		}
	}
	for _, p := range app.Spec.Policies {
		expr("policy "+displayName(pols, p.Name), p.Properties)
	}
	if app.Spec.Workflow == nil {
		return out
	}
	note := func(s wfTypesv1alpha1.WorkflowStepBase) {
		if !deploySteps[s.Type] {
			return
		}
		for _, in := range s.Inputs {
			out = append(out, fmt.Sprintf("workflow step %s sets %s from input %q", displayName(steps, s.Name), ident(in.ParameterKey), ident(in.From)))
		}
		expr("workflow step "+displayName(steps, s.Name), s.Properties)
	}
	for _, s := range app.Spec.Workflow.Steps {
		note(s.WorkflowStepBase)
		for _, sub := range s.SubSteps {
			note(sub)
		}
	}
	return out
}

// ownershipTypes are the policy types that change how the controller
// writes, keeps or adopts the objects it renders. adoptingTypes among them
// let it write an object that already exists and that no Application, or
// another Application, manages: what the diff shows as an ADD can then be
// an overwrite.
var (
	ownershipTypes = map[string]bool{"take-over": true, "shared-resource": true, "read-only": true, "apply-once": true, "resource-update": true, "garbage-collect": true}
	adoptingTypes  = map[string]bool{"take-over": true, "shared-resource": true}
)

// ownershipPolicies lists the declared ownership policies as "name (type)".
func ownershipPolicies(app *v1beta1.Application) []string {
	dn := policyDisplayNames(app)
	var out []string
	for _, p := range app.Spec.Policies {
		if ownershipTypes[p.Type] {
			out = append(out, displayName(dn, p.Name)+" ("+ident(p.Type)+")")
		}
	}
	return out
}
