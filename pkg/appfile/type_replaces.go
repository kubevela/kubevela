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

package appfile

import (
	"context"
	stderrors "errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/crate/naming"
	"github.com/oam-dev/kubevela/pkg/oam"
	oamutil "github.com/oam-dev/kubevela/pkg/oam/util"
)

// resolveReplaced resolves a type to the definition of capType that declares
// it replaces the type, whether or not a definition of the type's own name is
// still installed: an Application writing the old name follows the
// replacement, and only one pinned to a revision of it keeps rendering the
// old definition. The claim is searched in the app namespace, the
// X-definition namespace, then vela-system, as exact names are, the first
// namespace holding one deciding; a component type is claimed by a
// ComponentDefinition or a WorkloadDefinition. ok is false when none claims
// it, and for a pinned type. Two in one namespace are refused, as is one
// whose replaces labels and annotation disagree. A search that fails is a
// miss. One hop only: what the replacing definition itself replaces plays no
// part.
func resolveReplaced(ctx context.Context, cli client.Reader, typeName string, capType types.CapType) (Resolution, bool, error) {
	if strings.Contains(typeName, "@") {
		return Resolution{}, false, nil
	}
	for _, ns := range definitionNamespaces(ctx) {
		claimers, err := DefinitionsReplacing(ctx, cli, capType, typeName, client.InNamespace(ns))
		if err != nil {
			if IsTypeReferenceError(err) {
				return Resolution{}, false, err
			}
			// As with the crate name hint, a failed search does not block
			// the lookup: the type resolves as written.
			klog.V(4).InfoS("search for a replacing definition failed", "type", typeName, "err", err)
			return Resolution{}, false, nil
		}
		switch len(claimers) {
		case 0:
			continue
		case 1:
			return Resolution{Name: claimers[0].GetName(), ReplacedBy: DefinitionReference(claimers[0])}, true, nil
		default:
			return Resolution{}, false, claimedByMany(typeName, claimers)
		}
	}
	return Resolution{}, false, nil
}

// refuseUnlabelledClaim refuses a type no definition is named for that a
// definition claims in its replaces annotation without the label a claim is
// found by. It reads every definition of the claiming kinds, so it runs only
// once nothing has resolved the type.
func refuseUnlabelledClaim(ctx context.Context, cli client.Reader, typeName string, capType types.CapType) error {
	if strings.Contains(typeName, "@") {
		return nil
	}
	return unlabelledClaim(ctx, cli, capType, typeName, definitionNamespaces(ctx))
}

// definitionNamespaces are the namespaces a type is looked up in, in order:
// the app namespace, the X-definition namespace and vela-system.
func definitionNamespaces(ctx context.Context) []string {
	var out []string
	for _, ns := range []string{oamutil.GetDefinitionNamespaceWithCtx(ctx), oamutil.GetXDefinitionNamespaceWithCtx(ctx), oam.SystemDefinitionNamespace} {
		if !slices.Contains(out, ns) {
			out = append(out, ns)
		}
	}
	return out
}

// claimTypes are the capability types whose definitions can claim a type of
// capType: a component type names a ComponentDefinition or a
// WorkloadDefinition.
func claimTypes(capType types.CapType) []types.CapType {
	if capType == types.TypeComponentDefinition || capType == types.TypeWorkload {
		return []types.CapType{types.TypeComponentDefinition, types.TypeWorkload}
	}
	return []types.CapType{capType}
}

// claimedByMany is the refusal of a type more than one definition replaces.
func claimedByMany(typeName string, claimers []client.Object) error {
	names := make([]string, 0, len(claimers))
	for _, c := range claimers {
		names = append(names, DefinitionReference(c))
	}
	sort.Strings(names)
	return refusef("more than one definition replaces %q: %s; name the one to use",
		typeName, strings.Join(names, ", "))
}

// unlabelledClaim refuses a definition in namespaces whose replaces
// annotation names old without the label a claim is found by. It reads every
// definition of the claiming kinds, so it runs only once nothing has resolved
// the type; a failed search finds nothing.
func unlabelledClaim(ctx context.Context, cli client.Reader, capType types.CapType, old string, namespaces []string) error {
	for _, ns := range namespaces {
		for _, ct := range claimTypes(capType) {
			objs, err := listDefinitions(ctx, cli, ct, client.InNamespace(ns))
			if err != nil {
				klog.V(4).InfoS("search for an unlabelled replacing definition failed", "type", old, "err", err)
				return nil
			}
			for _, o := range objs {
				if slices.Contains(strings.Split(o.GetAnnotations()[naming.AnnoReplacesKey], ","), old) {
					if err := checkClaim(o, DefinitionKind(ct), old); err != nil {
						return err
					}
				}
			}
		}
	}
	return nil
}

// DefinitionsReplacing lists the definitions of capType, matching opts, that
// declare they replace old; for a component type, of either component kind.
// Each must carry replaces labels and an annotation that agree and name old
// exactly; one that does not is refused, named, rather than skipped.
func DefinitionsReplacing(ctx context.Context, cli client.Reader, capType types.CapType, old string, opts ...client.ListOption) ([]client.Object, error) {
	opts = append(opts, client.MatchingLabels{naming.ReplacesLabel(old): "true"})
	var out []client.Object
	for _, ct := range claimTypes(capType) {
		objs, err := listDefinitions(ctx, cli, ct, opts...)
		if err != nil {
			return nil, fmt.Errorf("search the definitions replacing %q: %w", old, err)
		}
		for _, o := range objs {
			if err := checkClaim(o, DefinitionKind(ct), old); err != nil {
				return nil, err
			}
		}
		out = append(out, objs...)
	}
	return out, nil
}

// checkClaim reports whether obj, found by the replaces label of old, does
// replace old: its labels and annotation agree, and the annotation names old.
// A label alone can match another name whose key is the same digest.
func checkClaim(obj client.Object, kind, old string) error {
	names, err := naming.ReplacesOf(obj.GetLabels(), obj.GetAnnotations())
	if err != nil {
		return refusef("%s %s/%s claims %q but its replaces labels and annotation disagree: %w",
			kind, obj.GetNamespace(), obj.GetName(), old, err)
	}
	if !slices.Contains(names, old) {
		return refusef("%s %s/%s carries the replaces label for %q but its annotation %s names %s",
			kind, obj.GetNamespace(), obj.GetName(), old, naming.AnnoReplacesKey, strings.Join(names, ", "))
	}
	return nil
}

// DefinitionReference is how Applications name a definition: its
// <crate>/<line>/<name> reference when it is crate-backed and its identity
// agrees with itself, its object name otherwise.
func DefinitionReference(obj client.Object) string {
	crate, apiVersion := definitionIdentity(obj)
	if crate == "" {
		return obj.GetName()
	}
	if ref, ok := naming.ReferenceOf(naming.StampFrom(crate, apiVersion, obj.GetName(), obj.GetLabels(), obj.GetAnnotations())); ok {
		return ref
	}
	return obj.GetName()
}

// DefinitionKind is the kind of the definitions capType resolves to.
func DefinitionKind(capType types.CapType) string {
	switch capType {
	case types.TypeTrait:
		return "TraitDefinition"
	case types.TypePolicy:
		return "PolicyDefinition"
	case types.TypeWorkflowStep:
		return "WorkflowStepDefinition"
	case types.TypeWorkload:
		return "WorkloadDefinition"
	case types.TypeSource:
		return "SourceDefinition"
	default:
		return "ComponentDefinition"
	}
}

// ReplacesType reports whether def declares, consistently, that it replaces
// typeName.
func ReplacesType(def client.Object, typeName string) bool {
	names, err := naming.ReplacesOf(def.GetLabels(), def.GetAnnotations())
	return err == nil && slices.Contains(names, typeName)
}

// revisionReplacing finds the key of the one definition of capType apprev
// holds that replaces typeName, as resolveReplaced finds it on the cluster,
// and refuses a type more than one replaces. A pinned type is never
// redirected.
func revisionReplacing(typeName string, capType types.CapType, apprev *v1beta1.ApplicationRevision) (string, bool, error) {
	if strings.Contains(typeName, "@") {
		return "", false, nil
	}
	defs := revisionDefinitions(capType, apprev)
	var found []string
	var claimers []client.Object
	for _, key := range slices.Sorted(maps.Keys(defs)) {
		if ReplacesType(defs[key], typeName) {
			found = append(found, key)
			claimers = append(claimers, defs[key])
		}
	}
	switch len(found) {
	case 0:
		return "", false, nil
	case 1:
		return found[0], true, nil
	default:
		return "", false, claimedByMany(typeName, claimers)
	}
}

// revisionDefinitions are the definitions of capType apprev holds, by the key
// it holds each under. A component type reads WorkloadDefinitions too; a
// ComponentDefinition holds its key over a WorkloadDefinition, as it does
// when the revision is rendered.
func revisionDefinitions(capType types.CapType, apprev *v1beta1.ApplicationRevision) map[string]client.Object {
	out := map[string]client.Object{}
	switch capType {
	case types.TypeComponentDefinition, types.TypeWorkload:
		for k := range apprev.Spec.WorkloadDefinitions {
			d := apprev.Spec.WorkloadDefinitions[k]
			out[k] = &d
		}
		for k, d := range apprev.Spec.ComponentDefinitions {
			out[k] = d
		}
	case types.TypeTrait:
		for k, d := range apprev.Spec.TraitDefinitions {
			out[k] = d
		}
	case types.TypePolicy:
		for k := range apprev.Spec.PolicyDefinitions {
			d := apprev.Spec.PolicyDefinitions[k]
			out[k] = &d
		}
	case types.TypeWorkflowStep:
		for k, d := range apprev.Spec.WorkflowStepDefinitions {
			out[k] = d
		}
	case types.TypeSource:
		for k, d := range apprev.Spec.SourceDefinitions {
			out[k] = d
		}
	}
	return out
}

// redirectedTypeError is an error rendering a type redirected to the
// definition replacing it.
type redirectedTypeError struct {
	written, to string
	err         error
}

func (e *redirectedTypeError) Error() string {
	return fmt.Sprintf("type %q (redirected to %q): %v", e.written, e.to, e.err)
}

func (e *redirectedTypeError) Unwrap() error { return e.err }

// replacedTypeError says, on an error rendering a type redirected to the
// definition replacing it, which type was written and where it was
// redirected: the parameters were written for the old type and are checked
// against the new one. An error that already says so for that type is
// returned as it is.
func replacedTypeError(written string, tmpl *Template, err error) error {
	if err == nil || tmpl == nil || tmpl.ReplacedBy == "" {
		return err
	}
	var named *redirectedTypeError
	if stderrors.As(err, &named) && named.written == written {
		return err
	}
	return &redirectedTypeError{written: written, to: tmpl.ReplacedBy, err: err}
}

// TypeReplacement is a type an Application names that is redirected to the
// definition declaring it replaces it.
type TypeReplacement struct {
	// Kind is the kind of definition, such as ComponentDefinition.
	Kind string
	// Type is the type as the Application wrote it.
	Type string
	// ReplacedBy is the replacing definition as Applications name it.
	ReplacedBy string
	// Denied is set when the Application's user may not get the replacing
	// definition, so the type does not render.
	Denied bool
}

// String is how an event or an admission warning says the type is
// redirected.
func (r TypeReplacement) String() string {
	return fmt.Sprintf("type %q is redirected to %q", r.Type, r.ReplacedBy)
}

// kindNouns name each kind of definition as the Redirected condition does.
var kindNouns = map[string]string{
	"ComponentDefinition":    "component type",
	"TraitDefinition":        "trait",
	"PolicyDefinition":       "policy",
	"WorkflowStepDefinition": "workflow step",
	"SourceDefinition":       "source",
}

// redirectPattern reads one entry of RedirectsMessage.
var redirectPattern = regexp.MustCompile(`^(component type|trait|policy|workflow step|source) ("[^"]*") is redirected to ("[^"]*")( \(not permitted\))?$`)

// notPermitted marks a denied redirect in RedirectsMessage.
const notPermitted = " (not permitted)"

// RedirectsMessage is the message of an Application's Redirected condition:
// each redirect in rs, in order, naming the type by its kind and marking a
// denied one, joined by "; ".
func RedirectsMessage(rs []TypeReplacement) string {
	parts := make([]string, 0, len(rs))
	for _, r := range rs {
		part := fmt.Sprintf("%s %q is redirected to %q", kindNouns[r.Kind], r.Type, r.ReplacedBy)
		if r.Denied {
			part += notPermitted
		}
		parts = append(parts, part)
	}
	return strings.Join(parts, "; ")
}

// ParseRedirects reads the redirects back from a RedirectsMessage, skipping
// what it does not recognise.
func ParseRedirects(msg string) []TypeReplacement {
	var out []TypeReplacement
	for _, part := range strings.Split(msg, "; ") {
		m := redirectPattern.FindStringSubmatch(part)
		if m == nil {
			continue
		}
		typ, err1 := strconv.Unquote(m[2])
		to, err2 := strconv.Unquote(m[3])
		if err1 != nil || err2 != nil {
			continue
		}
		for kind, noun := range kindNouns {
			if noun == m[1] {
				out = append(out, TypeReplacement{Kind: kind, Type: typ, ReplacedBy: to, Denied: m[4] != ""})
			}
		}
	}
	return out
}

// ReplacedTypes lists, once each and sorted, the types the Appfile redirected
// to a replacing definition: components, their traits and policies as their
// templates recorded it, workflow steps and sources from the definitions
// held under the type written.
func (af *Appfile) ReplacedTypes() []TypeReplacement {
	seen := map[TypeReplacement]bool{}
	var out []TypeReplacement
	add := func(r TypeReplacement) {
		if r.ReplacedBy != "" && !seen[r] {
			seen[r] = true
			out = append(out, r)
		}
	}
	fromTemplate := func(kind, written string, tmpl *Template) {
		if tmpl != nil {
			add(TypeReplacement{Kind: kind, Type: written, ReplacedBy: tmpl.ReplacedBy})
		}
	}
	for _, c := range af.ParsedComponents {
		if c == nil {
			continue
		}
		fromTemplate("ComponentDefinition", c.Reference, c.FullTemplate)
		for _, t := range c.Traits {
			if t != nil {
				fromTemplate("TraitDefinition", t.Reference, t.FullTemplate)
			}
		}
	}
	for _, p := range af.ParsedPolicies {
		if p != nil {
			fromTemplate("PolicyDefinition", p.Reference, p.FullTemplate)
		}
	}
	for written, def := range af.RelatedWorkflowStepDefinitions {
		if def != nil && def.Name != written && ReplacesType(def, written) {
			add(TypeReplacement{Kind: "WorkflowStepDefinition", Type: written, ReplacedBy: DefinitionReference(def)})
		}
	}
	for written, def := range af.RelatedSourceDefinitions {
		if def != nil && def.Name != written && ReplacesType(def, written) {
			add(TypeReplacement{Kind: "SourceDefinition", Type: written, ReplacedBy: DefinitionReference(def)})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		return out[i].Type < out[j].Type
	})
	return out
}

// ListDefinitions lists the definitions of capType matching opts.
func ListDefinitions(ctx context.Context, cli client.Reader, capType types.CapType, opts ...client.ListOption) ([]client.Object, error) {
	return listDefinitions(ctx, cli, capType, opts...)
}
