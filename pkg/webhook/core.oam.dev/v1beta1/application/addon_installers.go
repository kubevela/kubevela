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
	"fmt"
	"slices"
	"strings"

	authenticationv1 "k8s.io/api/authentication/v1"
	authv1 "k8s.io/api/authorization/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/util/validation/field"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	"k8s.io/component-base/featuregate"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/appfile"
	"github.com/oam-dev/kubevela/pkg/auth"
	"github.com/oam-dev/kubevela/pkg/features"
	"github.com/oam-dev/kubevela/pkg/oam"
	oamutil "github.com/oam-dev/kubevela/pkg/oam/util"
	addonvalidation "github.com/oam-dev/kubevela/pkg/webhook/core.oam.dev/v1beta1/application/addon"
	cratevalidation "github.com/oam-dev/kubevela/pkg/webhook/core.oam.dev/v1beta1/application/crate"
)

// installerTypes are the component types whose render makes the controller install something
// with its own identity: an Application in the system namespace and whatever cluster-scoped
// resources it holds. Each counts only while its feature gate is on.
var installerTypes = []struct {
	name, noun string
	gate       featuregate.Feature
}{
	{addonvalidation.ComponentType, addonNoun, features.EnableAddonComponent},
	{cratevalidation.ComponentType, crateNoun, features.EnableCrateComponent},
}

const (
	addonNoun = "an addon"
	crateNoun = "a crate"
)

// installerUse is a place an Application uses an installer type, and what it installs there.
type installerUse struct {
	path *field.Path
	noun string
}

// ValidateInstallers refuses an addon or crate component whose author may not install it. The
// controller installs the addon or crate with its own identity: its Application in the system
// namespace and whatever cluster-scoped resources it holds. Creating Applications in the system
// namespace is what installing one takes, so the author must be able to do that themselves.
//
// A component is an installer however its type is spelled: pinned to a revision or a version
// range, set by a policy, or naming a definition that extends one.
//
// An update that leaves every installer use as it was installs nothing new and is not checked,
// so an Application admitted before this check keeps taking other changes.
//
// An Application the controller writes is judged for the one that dispatched it: one dispatched
// from the system namespace (an addon's own Application, installing what it depends on) may carry
// installer components, and so may an addon's own Application dispatched for an addon component
// elsewhere, for the crates it installs. One dispatched from elsewhere otherwise is checked as
// that Application's author where the identity is trusted, and refused otherwise. One the
// controller writes for itself, outside dispatch, is not checked.
func (h *ValidatingHandler) ValidateInstallers(ctx context.Context, app, oldApp *v1beta1.Application, req admission.Request) field.ErrorList {
	uses, errs := h.installerUses(ctx, app)
	if len(uses) == 0 || len(errs) > 0 {
		return errs
	}
	if oldApp != nil && h.installersUnchanged(ctx, app, oldApp, uses) {
		return nil
	}

	author := req.UserInfo
	if h.fromController(req) {
		dispatcher := dispatchingNamespace(app)
		if dispatcher == "" || dispatcher == oam.SystemDefinitionNamespace {
			return nil
		}
		forAddon, err := h.addonApplication(ctx, app, uses)
		if err != nil {
			return forbidAll(uses, func(u installerUse) *field.Error { return field.InternalError(u.path, err) })
		}
		if forAddon {
			return nil
		}
		trustedAuthor, trusted, err := h.dispatcherAuthor(ctx, app)
		if err != nil {
			return forbidAll(uses, func(u installerUse) *field.Error { return field.InternalError(u.path, err) })
		}
		if !trusted {
			return forbidAll(uses, func(u installerUse) *field.Error {
				return field.Forbidden(u.path, fmt.Sprintf("%s component can be dispatched only from an Application in namespace %q", u.noun, oam.SystemDefinitionNamespace))
			})
		}
		author = trustedAuthor
	}
	return h.mayInstall(ctx, author, uses)
}

// addonApplication reports app as an addon's own Application, which the controller writes in the
// system namespace for an addon component and which installs the addon's crates: every use in it
// is a crate, and the Application that dispatched it uses an addon. That use was checked when its
// Application was admitted, and the right it needs is the one installing a crate needs.
func (h *ValidatingHandler) addonApplication(ctx context.Context, app *v1beta1.Application, uses []installerUse) (bool, error) {
	if app.Namespace != oam.SystemDefinitionNamespace {
		return false, nil
	}
	for _, u := range uses {
		if u.noun != crateNoun {
			return false, nil
		}
	}
	dispatcher := &v1beta1.Application{}
	key := client.ObjectKey{Namespace: app.Labels[oam.LabelAppNamespace], Name: app.Labels[oam.LabelAppName]}
	if err := h.Client.Get(ctx, key, dispatcher); err != nil {
		if errors.IsNotFound(err) {
			return false, nil
		}
		return false, fmt.Errorf("cannot read Application %s to check what dispatched this one: %w", key, err)
	}
	dispatcherUses, errs := h.installerUses(ctx, dispatcher)
	if len(errs) > 0 {
		return false, errs.ToAggregate()
	}
	for _, u := range dispatcherUses {
		if u.noun == addonNoun {
			return true, nil
		}
	}
	return false, nil
}

// installerUses are the places app uses an installer type: inline, or set by an override policy
// or a Policy object a deploy step loads.
func (h *ValidatingHandler) installerUses(ctx context.Context, app *v1beta1.Application) ([]installerUse, field.ErrorList) {
	enabled := map[string]string{}
	for _, t := range installerTypes {
		if utilfeature.DefaultMutableFeatureGate.Enabled(t.gate) {
			enabled[t.name] = t.noun
		}
	}
	if len(enabled) == 0 {
		return nil, nil
	}
	var uses []installerUse
	var errs field.ErrorList
	add := func(path *field.Path, typ string, component bool) {
		if !component {
			return // only a component renders an addon or crate
		}
		noun, err := h.installerOf(ctx, app, typ, enabled)
		switch {
		case err != nil:
			errs = append(errs, field.InternalError(path, err))
		case noun != "":
			uses = append(uses, installerUse{path, noun})
		}
	}
	for i, comp := range app.Spec.Components {
		add(field.NewPath("spec", "components").Index(i).Child("type"), comp.Type, true)
	}
	for _, use := range indirectReach(ctx, h.Client, app).uses {
		_, component := use.newDef().(*v1beta1.ComponentDefinition)
		add(use.path, use.defType, component)
	}
	return uses, errs
}

// installerOf is what component type typ installs, from enabled (installer definition name to
// noun), or "" when it is no installer. Any revision typ pins is dropped for the name: every
// revision of an installer definition renders through the same provider. Any other type is
// followed up the definitions it extends, each loaded as rendering loads it (a pinned revision
// as that revision), so a definition that extends an installer, now or in the revision pinned,
// is one too.
func (h *ValidatingHandler) installerOf(ctx context.Context, app *v1beta1.Application, typ string, enabled map[string]string) (string, error) {
	if noun, ok := enabled[baseDefinitionName(typ)]; ok {
		return noun, nil
	}
	defCtx := oamutil.SetNamespaceInCtx(ctx, app.Namespace)
	resolved, err := appfile.ResolveCrateType(defCtx, h.Client, typ, types.TypeComponentDefinition)
	switch {
	case appfile.IsTypeReferenceError(err):
		return "", nil // reported where definitions are checked
	case err != nil:
		return "", fmt.Errorf("cannot resolve %q to check whether it installs an addon or crate: %w", typ, err)
	}
	seen := map[string]bool{}
	for typ = resolved; !seen[typ]; {
		if len(seen) > appfile.MaxInheritanceDepth {
			return "", fmt.Errorf("cannot check whether %q installs an addon or crate: it extends more than %d definitions", resolved, appfile.MaxInheritanceDepth)
		}
		seen[typ] = true
		if noun, ok := enabled[baseDefinitionName(typ)]; ok {
			return noun, nil
		}
		def := &v1beta1.ComponentDefinition{}
		if err := oamutil.GetCapabilityDefinition(defCtx, h.Client, def, typ, app.Annotations); err != nil {
			if errors.IsNotFound(err) || meta.IsNoMatchError(err) {
				return "", nil // reported where definitions are checked
			}
			return "", fmt.Errorf("cannot read the definition of %q to check whether it installs an addon or crate: %w", typ, err)
		}
		if def.Spec.Extends == "" {
			return "", nil
		}
		typ = def.Spec.Extends
	}
	return "", nil // a cycle, refused where definitions are validated
}

// installersUnchanged reports an update that installs nothing new: oldApp used the installer types
// at the same places, each inline installer component is as it was and takes nothing from outside
// its own properties, and nothing else that can change what a component renders changed: the
// policies, the workflow and the sources. A type set by a policy can fall on any component, so
// then every component must be as it was. An Application that reads a Workflow or Policy object
// is never unchanged: the object is read as it is now for oldApp too, so a change to it would not
// show.
func (h *ValidatingHandler) installersUnchanged(ctx context.Context, app, oldApp *v1beta1.Application, uses []installerUse) bool {
	if !apiequality.Semantic.DeepEqual(app.Spec.Policies, oldApp.Spec.Policies) ||
		!apiequality.Semantic.DeepEqual(app.Spec.Workflow, oldApp.Spec.Workflow) ||
		!apiequality.Semantic.DeepEqual(app.Spec.Sources, oldApp.Spec.Sources) {
		return false
	}
	if r := indirectReach(ctx, h.Client, app); len(r.objects) > 0 || len(r.unreadable) > 0 {
		return false
	}
	oldUses, errs := h.installerUses(ctx, oldApp)
	if len(errs) > 0 || len(oldUses) != len(uses) {
		return false
	}
	inline := field.NewPath("spec", "components")
	for i, use := range uses {
		if use.path.String() != oldUses[i].path.String() || use.noun != oldUses[i].noun {
			return false
		}
		idx := -1
		for c := range app.Spec.Components {
			if use.path.String() == inline.Index(c).Child("type").String() {
				idx = c
			}
		}
		if idx < 0 {
			if !apiequality.Semantic.DeepEqual(app.Spec.Components, oldApp.Spec.Components) ||
				slices.ContainsFunc(app.Spec.Components, readsOutside) {
				return false
			}
			continue
		}
		comp := app.Spec.Components[idx]
		if !apiequality.Semantic.DeepEqual(comp, oldApp.Spec.Components[idx]) || readsOutside(comp) {
			return false
		}
	}
	return true
}

// readsOutside reports a component whose properties can change without the component changing:
// it takes inputs from other components, or its properties hold an expression.
func readsOutside(comp common.ApplicationComponent) bool {
	return len(comp.Inputs) > 0 || (comp.Properties != nil && strings.Contains(string(comp.Properties.Raw), "$("))
}

// mayInstall refuses each use unless user may create Applications in the system namespace.
func (h *ValidatingHandler) mayInstall(ctx context.Context, user authenticationv1.UserInfo, uses []installerUse) field.ErrorList {
	allowed, err := auth.UserCan(ctx, h.Client, user, authv1.ResourceAttributes{
		Verb: "create", Group: "core.oam.dev", Version: "v1beta1", Resource: "applications", Namespace: oam.SystemDefinitionNamespace,
	})
	switch {
	case err != nil:
		return forbidAll(uses, func(u installerUse) *field.Error {
			return field.InternalError(u.path, fmt.Errorf("cannot check whether %q may install %s: %w", user.Username, u.noun, err))
		})
	case !allowed:
		return forbidAll(uses, func(u installerUse) *field.Error {
			return field.Forbidden(u.path, fmt.Sprintf("installing %s needs the right to create Applications in namespace %q, which user %q does not have",
				u.noun, oam.SystemDefinitionNamespace, user.Username))
		})
	}
	return nil
}

func forbidAll(uses []installerUse, errFor func(installerUse) *field.Error) field.ErrorList {
	errs := make(field.ErrorList, 0, len(uses))
	for _, u := range uses {
		errs = append(errs, errFor(u))
	}
	return errs
}
