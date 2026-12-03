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
	"fmt"
	"slices"

	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	velatypes "github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/appfile"
	"github.com/oam-dev/kubevela/pkg/crate/naming"
	"github.com/oam-dev/kubevela/pkg/logging"
	"github.com/oam-dev/kubevela/pkg/oam"
)

// ValidateReplaces judges what a definition declares it replaces, and its own
// name against what others replace. Its replaces labels and annotation must
// agree, and it must not replace the name Applications give it. One name
// names one definition of a kind: it may not replace a name a visible
// definition of its kind has, nor have a name a visible definition of its
// kind replaces, nor replace a name a visible definition of its kind already
// replaces. Two definitions see each other when they share a namespace
// or one is in vela-system. A definition installed by the same Application as
// the other is exempt, since an upgrade that drops a definition and ships the
// one replacing it applies both before the old one is collected, and a
// rollback does the reverse. With no client only the object itself is judged.
func ValidateReplaces(ctx context.Context, cli client.Reader, obj client.Object, capType velatypes.CapType) error {
	kind := appfile.DefinitionKind(capType)
	olds, err := naming.ReplacesOf(obj.GetLabels(), obj.GetAnnotations())
	if err != nil {
		return err
	}
	own := appfile.DefinitionReference(obj)
	if slices.Contains(olds, own) {
		return fmt.Errorf("%s %s replaces itself: replaces lists the older names Applications move from", kind, own)
	}
	if cli == nil {
		return nil
	}
	scopes := visibleScopes(obj.GetNamespace())
	for _, old := range olds {
		named, err := definitionsNamed(ctx, cli, capType, old, scopes)
		if err != nil {
			return err
		}
		for _, other := range named {
			if !isSelf(obj, other) && !sameInstaller(obj, other) {
				return fmt.Errorf("%s %s replaces %q, which %s %s/%s is; one name names one definition, so remove the claim or the definition",
					kind, own, old, kind, other.GetNamespace(), other.GetName())
			}
		}
		for _, scope := range scopes {
			claimers, err := appfile.ListDefinitions(ctx, cli, capType, scope, client.MatchingLabels{naming.ReplacesLabel(old): "true"})
			if err != nil {
				return fmt.Errorf("search the definitions replacing %q: %w", old, err)
			}
			for _, other := range claimers {
				if isSelf(obj, other) || sameInstaller(obj, other) || !appfile.ReplacesType(other, old) {
					continue
				}
				return fmt.Errorf("%s %s replaces %q, which %s %s/%s already replaces; one name moves to one definition, so remove one of the claims",
					kind, own, old, kind, other.GetNamespace(), other.GetName())
			}
		}
	}
	for _, scope := range scopes {
		claimers, err := appfile.ListDefinitions(ctx, cli, capType, scope, client.MatchingLabels{naming.ReplacesLabel(own): "true"})
		if err != nil {
			return fmt.Errorf("search the definitions replacing %q: %w", own, err)
		}
		for _, other := range claimers {
			if isSelf(obj, other) || sameInstaller(obj, other) || !appfile.ReplacesType(other, own) {
				continue
			}
			return fmt.Errorf("%s %s is named %q, which %s %s/%s replaces; one name names one definition, so remove the claim or the definition",
				kind, own, own, kind, other.GetNamespace(), other.GetName())
		}
	}
	return nil
}

// DenyOnInvalidReplaces runs ValidateReplaces and, on failure, logs it and
// builds the admission.Denied response every definition webhook uses for it.
func DenyOnInvalidReplaces(ctx context.Context, logger logging.Logger, cli client.Reader, obj client.Object, capType velatypes.CapType, requestUID types.UID) (admission.Response, bool) {
	if err := ValidateReplaces(ctx, cli, obj, capType); err != nil {
		logger.WithStep("validate-replaces").WithError(err).Info(appfile.DefinitionKind(capType) + " replaces is refused")
		return admission.Denied(fmt.Sprintf("%s (requestUID=%s)", err.Error(), requestUID)), true
	}
	return admission.Response{}, false
}

// visibleScopes are the list scopes of the definitions one in ns sees: its
// namespace and vela-system, or every namespace from vela-system.
func visibleScopes(ns string) []client.ListOption {
	if ns == oam.SystemDefinitionNamespace || ns == "" {
		return []client.ListOption{client.InNamespace("")}
	}
	return []client.ListOption{client.InNamespace(ns), client.InNamespace(oam.SystemDefinitionNamespace)}
}

// definitionsNamed lists the definitions of capType in scopes that
// Applications name ref: a definition outside any crate named ref, or the
// crate-backed definition whose reference is ref.
func definitionsNamed(ctx context.Context, cli client.Reader, capType velatypes.CapType, ref string, scopes []client.ListOption) ([]client.Object, error) {
	name := naming.DefinitionNameOf(ref)
	var out []client.Object
	for _, scope := range scopes {
		objs, err := appfile.ListDefinitions(ctx, cli, capType, scope)
		if err != nil {
			return nil, fmt.Errorf("search the definitions named %q: %w", ref, err)
		}
		for _, o := range objs {
			if o.GetName() == name && appfile.DefinitionReference(o) == ref {
				out = append(out, o)
			}
		}
	}
	return out, nil
}

func isSelf(a, b client.Object) bool {
	return a.GetNamespace() == b.GetNamespace() && a.GetName() == b.GetName()
}

// sameInstaller reports whether one Application installed both definitions:
// the Application whose resources they are (app.oam.dev/name and
// app.oam.dev/namespace, as an addon or crate Application stamps what it
// applies), the Application owning them, or the addon Application a
// definition waits on while pending.
func sameInstaller(a, b client.Object) bool {
	theirs := installersOf(b)
	for _, i := range installersOf(a) {
		if slices.Contains(theirs, i) {
			return true
		}
	}
	return false
}

func installersOf(obj client.Object) []string {
	var out []string
	labels := obj.GetLabels()
	if name := labels[oam.LabelAppName]; name != "" {
		out = append(out, labels[oam.LabelAppNamespace]+"/"+name)
	}
	if pending := labels[oam.LabelAddonPending]; pending != "" {
		out = append(out, oam.SystemDefinitionNamespace+"/"+pending)
	}
	for _, o := range obj.GetOwnerReferences() {
		if o.Kind == "Application" && o.Controller != nil && *o.Controller {
			out = append(out, obj.GetNamespace()+"/"+o.Name)
		}
	}
	return out
}
