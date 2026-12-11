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
	"errors"
	"fmt"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/appfile"
	"github.com/oam-dev/kubevela/pkg/definition/appliesto"
	"github.com/oam-dev/kubevela/pkg/oam"
	oamutil "github.com/oam-dev/kubevela/pkg/oam/util"
	webhookutils "github.com/oam-dev/kubevela/pkg/webhook/utils"
)

const (
	errFmtTraitNotAppliable            = "trait %q cannot apply to component %q of type %q (workload %q); appliesToWorkloads: %q"
	errFmtTraitNotAppliableToComponent = "trait %q cannot apply to component %q of type %q; appliesToComponents: %q"
	// The %s is the workload clause, left out for a component with no
	// workload type such as k8s-objects.
	errFmtTraitNotAppliableToEither = "trait %q cannot apply to component %q of type %q%s; appliesToWorkloads: %q; appliesToComponents: %q"
)

// appliesToTarget is what a trait's appliesToWorkloads and appliesToComponents
// are matched against.
type appliesToTarget struct {
	// written is the component type as the Application wrote it.
	written string
	// definition is the ComponentDefinition name the type resolved to.
	definition string
	// ancestors are the definitions it extends, nearest first, as written.
	ancestors []string
	// workload is <plural>.<group>, or empty when unknown (autodetect, unmapped).
	workload string
}

// traitAttachment identifies a trait on a component, to tell if an update added it.
type traitAttachment struct {
	component, componentType, trait string
}

// ValidateTraitAppliesTo checks each trait against its TraitDefinition's
// appliesToWorkloads and appliesToComponents; a trait has to pass each one it
// sets. Like ValidateTraitConflicts, it sits outside
// ValidateComponents so it also runs under sharding. oldApp is nil on create;
// on update, a trait the Application already had on the same component only
// warns, so existing Applications stay editable.
func (h *ValidatingHandler) ValidateTraitAppliesTo(ctx context.Context, app, oldApp *v1beta1.Application) (field.ErrorList, []string) {
	var errs field.ErrorList
	var warnings []string
	defCtx := oamutil.SetNamespaceInCtx(ctx, app.Namespace)
	existing := traitAttachments(oldApp)

	// Resolve each type once, and report a failure where it first appears.
	resolveTarget := memoize(func(compType string) (*appliesToTarget, error) {
		return h.resolveAppliesToTarget(defCtx, app, compType)
	})
	resolveTrait := memoize(func(traitType string) (*v1beta1.TraitDefinition, error) {
		return h.resolveAppliesToTrait(defCtx, app, traitType)
	})

	for compIdx, comp := range app.Spec.Components {
		if len(comp.Traits) == 0 {
			continue
		}
		compPath := field.NewPath("spec", "components").Index(compIdx)
		target, first, err := resolveTarget(comp.Type)
		if err != nil {
			if first {
				klog.Errorf("Failed to resolve ComponentDefinition %q for appliesTo validation: %v", comp.Type, err)
				errs = append(errs, field.InternalError(compPath.Child("type"), err))
			}
			continue
		}
		if target == nil {
			continue
		}

		for i, trait := range comp.Traits {
			traitPath := compPath.Child("traits").Index(i).Child("type")
			def, first, err := resolveTrait(trait.Type)
			if err != nil {
				// Fail closed: a lookup error must not let the trait through.
				if first {
					klog.Errorf("Failed to resolve TraitDefinition %q for appliesTo validation: %v", trait.Type, err)
					errs = append(errs, field.InternalError(traitPath, err))
				}
				continue
			}
			if def == nil || traitApplies(def, *target) {
				continue
			}
			msg := traitNotAppliable(def, comp.Name, *target)
			if existing[traitAttachment{component: comp.Name, componentType: comp.Type, trait: trait.Type}] {
				klog.V(2).Infof("Admitting Application %s/%s with a trait it already had: %s", app.Namespace, app.Name, msg)
				warnings = append(warnings, msg+"; allowed because the Application already had it")
				continue
			}
			errs = append(errs, field.Invalid(traitPath, trait.Type, msg))
		}
	}
	return errs, warnings
}

// traitApplies reports whether def may go on a component resolved to target.
func traitApplies(def *v1beta1.TraitDefinition, target appliesToTarget) bool {
	// The type as written counts as well as the resolved definition: a
	// definition that replaces a type keeps apps written for the old name
	// working, traits included. The workload check still uses the resolved
	// definition.
	names := append([]string{target.written, target.definition}, target.ancestors...)
	return appliesto.Allows(def.Spec.AppliesToWorkloads, target.workload) &&
		appliesto.AllowsComponent(def.Spec.AppliesToComponents, names...)
}

// traitNotAppliable says why def may not go on component comp. It names the
// fields the trait sets, so a trait without appliesToComponents keeps the
// message it had before that field existed.
func traitNotAppliable(def *v1beta1.TraitDefinition, comp string, target appliesToTarget) string {
	workloads, components := def.Spec.AppliesToWorkloads, def.Spec.AppliesToComponents
	switch {
	case len(components) == 0:
		return fmt.Sprintf(errFmtTraitNotAppliable, def.Name, comp, target.definition, target.workload, workloads)
	case len(workloads) == 0:
		return fmt.Sprintf(errFmtTraitNotAppliableToComponent, def.Name, comp, target.definition, components)
	default:
		workload := ""
		if target.workload != "" {
			workload = fmt.Sprintf(" (workload %q)", target.workload)
		}
		return fmt.Sprintf(errFmtTraitNotAppliableToEither, def.Name, comp, target.definition, workload, workloads, components)
	}
}

// memoize caches f per key, errors included, and reports a key's first call.
func memoize[T any](f func(string) (T, error)) func(string) (T, bool, error) {
	type result struct {
		value T
		err   error
	}
	cache := make(map[string]result)
	return func(key string) (T, bool, error) {
		if r, ok := cache[key]; ok {
			return r.value, false, r.err
		}
		value, err := f(key)
		cache[key] = result{value: value, err: err}
		return value, true, err
	}
}

// traitAttachments lists the traits on app's components. app may be nil.
func traitAttachments(app *v1beta1.Application) map[traitAttachment]bool {
	if app == nil {
		return nil
	}
	attached := make(map[traitAttachment]bool)
	for _, comp := range app.Spec.Components {
		for _, trait := range comp.Traits {
			attached[traitAttachment{component: comp.Name, componentType: comp.Type, trait: trait.Type}] = true
		}
	}
	return attached
}

// resolveAppliesToTarget resolves a component type. nil means nothing to check.
func (h *ValidatingHandler) resolveAppliesToTarget(ctx context.Context, app *v1beta1.Application, compType string) (*appliesToTarget, error) {
	cd := &v1beta1.ComponentDefinition{}
	found, err := h.readDefinition(ctx, app, compType, types.TypeComponentDefinition, cd)
	if !found || err != nil {
		return nil, err
	}
	var ancestors []string
	if cd.Spec.Extends != "" {
		if cd, ancestors, err = appfile.InheritedComponentDefinitionAndAncestors(ctx, h.Client, cd, app.GetAnnotations()); err != nil {
			return nil, chainFailure(compType, err)
		}
	}
	workload, err := h.workloadOf(ctx, cd)
	if err != nil {
		return nil, err
	}
	return &appliesToTarget{written: compType, definition: cd.Name, ancestors: ancestors, workload: workload}, nil
}

// resolveAppliesToTrait resolves a trait type with its inherited fields. nil
// means nothing to check.
func (h *ValidatingHandler) resolveAppliesToTrait(ctx context.Context, app *v1beta1.Application, traitType string) (*v1beta1.TraitDefinition, error) {
	td := &v1beta1.TraitDefinition{}
	found, err := h.readDefinition(ctx, app, traitType, types.TypeTrait, td)
	if !found || err != nil {
		return nil, err
	}
	if td.Spec.Extends != "" {
		if td, err = appfile.InheritedTraitDefinition(ctx, h.Client, td, app.GetAnnotations()); err != nil {
			return nil, chainFailure(traitType, err)
		}
	}
	return td, nil
}

// chainFailure returns err only when the API server failed to answer. Other
// extends errors (inheritance turned off, missing or cross-namespace parent,
// cycle) are definition problems that rendering reports, so the check skips
// them instead of failing every write.
func chainFailure(typ string, err error) error {
	var status apierrors.APIStatus
	if (errors.As(err, &status) && !apierrors.IsNotFound(err)) ||
		errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return err
	}
	klog.V(4).InfoS("Skipping appliesTo validation for a type whose extends chain does not resolve", "type", typ, "err", err)
	return nil
}

// readDefinition reads the definition a type names into def, resolved as at
// render and retried against the API server on a cache miss. false means it
// doesn't exist; a read error is returned. A type that doesn't resolve is
// skipped, since ValidateAbstractTypes already refuses it in the same phase.
func (h *ValidatingHandler) readDefinition(ctx context.Context, app *v1beta1.Application, typ string, capType types.CapType, def client.Object) (bool, error) {
	resolved, err := appfile.ResolveCrateType(ctx, h.Client, typ, capType)
	if err != nil {
		klog.V(4).InfoS("Skipping appliesTo validation for a type that does not resolve", "type", typ, "err", err)
		return false, nil
	}
	err = webhookutils.ReadWithLiveRetry(h.Client, h.Live, func(cli client.Client) error {
		return oamutil.GetCapabilityDefinition(ctx, cli, def, resolved, app.GetAnnotations())
	})
	if apierrors.IsNotFound(err) {
		return false, nil
	}
	return err == nil, err
}

// workloadOf returns cd's workload as <plural>.<group>, or "" if it has none.
// With a GVK, spec.workload.type is the mapped name (mapped here if missing).
// Without one, spec.workload.type names a WorkloadDefinition.
func (h *ValidatingHandler) workloadOf(ctx context.Context, cd *v1beta1.ComponentDefinition) (string, error) {
	w := cd.Spec.Workload
	if w.Type == types.AutoDetectWorkloadDefinition {
		return "", nil
	}
	if w.Definition == (common.WorkloadGVK{}) {
		// Use cd's namespace, as its mutating webhook did, so a same-named
		// WorkloadDefinition in the Application's namespace can't change the result.
		ns := cd.Namespace
		if ns == "" {
			ns = oam.SystemDefinitionNamespace
		}
		return h.workloadDefinitionRef(oamutil.SetNamespaceInCtx(ctx, ns), w.Type)
	}
	if w.Type != "" {
		return w.Type, nil
	}
	ref, err := oamutil.ConvertWorkloadGVK2Definition(h.Client.RESTMapper(), w.Definition)
	if err != nil {
		// An unserved kind (say, a CRD not installed yet) has no workload type.
		// Any other error fails closed.
		if !meta.IsNoMatchError(err) {
			return "", err
		}
		klog.V(2).InfoS("Workload kind is not served, so it has no workload type", "componentDefinition", cd.Name,
			"apiVersion", w.Definition.APIVersion, "kind", w.Definition.Kind, "err", err)
		return "", nil
	}
	return ref.Name, nil
}

// workloadDefinitionRef returns the workload a WorkloadDefinition refers to.
// WorkloadDefinitions are named after their workload, so the name is the fallback.
func (h *ValidatingHandler) workloadDefinitionRef(ctx context.Context, name string) (string, error) {
	if name == "" {
		return "", nil
	}
	wd := &v1beta1.WorkloadDefinition{}
	if err := oamutil.GetDefinition(ctx, h.Client, wd, name); err != nil {
		if apierrors.IsNotFound(err) {
			return name, nil
		}
		return "", err
	}
	if wd.Spec.Reference.Name == "" {
		return name, nil
	}
	return wd.Spec.Reference.Name, nil
}
