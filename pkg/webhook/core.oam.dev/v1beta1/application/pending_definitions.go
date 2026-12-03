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
	"sort"
	"strings"

	"k8s.io/apimachinery/pkg/util/validation/field"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/appfile"
	"github.com/oam-dev/kubevela/pkg/oam"
	oamutil "github.com/oam-dev/kubevela/pkg/oam/util"
	"github.com/oam-dev/kubevela/pkg/workflow/step"
)

// ValidatePendingDefinitions refuses a definition its addon has not finished
// enabling to any Application but that addon's own. A definition that does
// not resolve or exist is left to the rest of validation.
func (h *ValidatingHandler) ValidatePendingDefinitions(ctx context.Context, app *v1beta1.Application) field.ErrorList {
	defCtx := oamutil.SetNamespaceInCtx(ctx, app.Namespace)
	var errs field.ErrorList
	check := func(typ, noun string, capType types.CapType, def client.Object, paths []*field.Path) {
		resolved, err := appfile.ResolveCrateType(defCtx, h.Client, typ, capType)
		if err != nil || oamutil.GetDefinition(defCtx, h.Client, def, baseDefinitionName(resolved)) != nil {
			return
		}
		owner := def.GetLabels()[oam.LabelAddonPending]
		if owner == "" || (app.Namespace == oam.SystemDefinitionNamespace && app.Name == owner) {
			return
		}
		msg := fmt.Sprintf("%s %s comes with addon %s, which is still being enabled; it can be used once the addon's workflow succeeds",
			noun, typ, strings.TrimPrefix(owner, "addon-"))
		for _, p := range paths {
			errs = append(errs, field.Forbidden(p, msg))
		}
	}
	usage := collectDefinitionUsage(app)
	for _, typ := range sortedKeys(usage.componentTypes) {
		check(typ, "component type", types.TypeComponentDefinition, &v1beta1.ComponentDefinition{}, componentTypePaths(usage.componentTypes[typ]))
	}
	for _, typ := range sortedKeys(usage.traitTypes) {
		check(typ, "trait", types.TypeTrait, &v1beta1.TraitDefinition{}, traitTypePaths(usage.traitTypes[typ]))
	}
	for _, typ := range sortedKeys(usage.policyTypes) {
		if !appfile.IsBuiltinPolicyType(typ) {
			check(typ, "policy", types.TypePolicy, &v1beta1.PolicyDefinition{}, policyTypePaths(usage.policyTypes[typ]))
		}
	}
	for _, typ := range sortedKeys(usage.workflowStepTypes) {
		if !step.IsBuiltinWorkflowStepType(typ) {
			check(typ, "workflow step", types.TypeWorkflowStep, &v1beta1.WorkflowStepDefinition{}, workflowStepTypePaths(usage.workflowStepTypes[typ]))
		}
	}
	for _, typ := range sortedKeys(usage.sourceTypes) {
		check(typ, "source", types.TypeSource, &v1beta1.SourceDefinition{}, sourceTypePaths(usage.sourceTypes[typ]))
	}
	return errs
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// ValidateDeprecatedDefinitions refuses a new use of a definition an addon
// upgrade deprecated, unless the Application lists it in
// app.oam.dev/allow-deprecated, and warns of every use it admits. A use the
// stored Application already had is not new.
func (h *ValidatingHandler) ValidateDeprecatedDefinitions(ctx context.Context, app, oldApp *v1beta1.Application) (field.ErrorList, []string) {
	defCtx := oamutil.SetNamespaceInCtx(ctx, app.Namespace)
	allowed := map[string]bool{}
	for _, n := range strings.Split(app.GetAnnotations()[oam.AnnotationAllowDeprecated], ",") {
		allowed[strings.TrimSpace(n)] = true
	}
	old := &definitionUsage{}
	if oldApp != nil {
		old = collectDefinitionUsage(oldApp)
	}
	var errs field.ErrorList
	var warnings []string
	check := func(typ, noun string, capType types.CapType, def client.Object, paths []*field.Path, hadIt bool) {
		resolved, err := appfile.ResolveCrateType(defCtx, h.Client, typ, capType)
		if err != nil || oamutil.GetDefinition(defCtx, h.Client, def, baseDefinitionName(resolved)) != nil {
			return
		}
		life := oam.LifecycleOf(def.GetLabels(), def.GetAnnotations())
		switch {
		case life.Retired:
			for _, p := range paths {
				if hadIt {
					warnings = append(warnings, fmt.Sprintf("%s: %s %s is retired: the Application does not reconcile while it uses it", p, noun, typ))
				} else {
					errs = append(errs, field.Forbidden(p, fmt.Sprintf("%s %s is retired and cannot be used", noun, typ)))
				}
			}
			return
		case !life.Deprecated:
			return
		}
		msg := fmt.Sprintf("%s %s is deprecated", noun, typ)
		if life.By != "" {
			msg += fmt.Sprintf(": %s, as it is enabled now, no longer installs it", life.ByText())
		}
		if hadIt || life.Permitted || allowed[typ] || allowed[def.GetName()] {
			for _, p := range paths {
				warnings = append(warnings, p.String()+": "+msg)
			}
			return
		}
		for _, p := range paths {
			errs = append(errs, field.Forbidden(p, msg+"; to use it anyway, list it in the "+oam.AnnotationAllowDeprecated+" annotation"))
		}
	}
	usage := collectDefinitionUsage(app)
	for _, typ := range sortedKeys(usage.componentTypes) {
		_, had := old.componentTypes[typ]
		check(typ, "component type", types.TypeComponentDefinition, &v1beta1.ComponentDefinition{}, componentTypePaths(usage.componentTypes[typ]), had)
	}
	for _, typ := range sortedKeys(usage.traitTypes) {
		_, had := old.traitTypes[typ]
		check(typ, "trait", types.TypeTrait, &v1beta1.TraitDefinition{}, traitTypePaths(usage.traitTypes[typ]), had)
	}
	for _, typ := range sortedKeys(usage.policyTypes) {
		if !appfile.IsBuiltinPolicyType(typ) {
			_, had := old.policyTypes[typ]
			check(typ, "policy", types.TypePolicy, &v1beta1.PolicyDefinition{}, policyTypePaths(usage.policyTypes[typ]), had)
		}
	}
	for _, typ := range sortedKeys(usage.workflowStepTypes) {
		if !step.IsBuiltinWorkflowStepType(typ) {
			_, had := old.workflowStepTypes[typ]
			check(typ, "workflow step", types.TypeWorkflowStep, &v1beta1.WorkflowStepDefinition{}, workflowStepTypePaths(usage.workflowStepTypes[typ]), had)
		}
	}
	for _, typ := range sortedKeys(usage.sourceTypes) {
		_, had := old.sourceTypes[typ]
		check(typ, "source", types.TypeSource, &v1beta1.SourceDefinition{}, sourceTypePaths(usage.sourceTypes[typ]), had)
	}
	for _, typ := range sortedKeys(usage.overrideComponentTypes) {
		_, had := old.componentTypes[typ]
		_, hadOverride := old.overrideComponentTypes[typ]
		check(typ, "component type", types.TypeComponentDefinition, &v1beta1.ComponentDefinition{}, usage.overrideComponentTypes[typ], had || hadOverride)
	}
	for _, typ := range sortedKeys(usage.overrideTraitTypes) {
		_, had := old.traitTypes[typ]
		_, hadOverride := old.overrideTraitTypes[typ]
		check(typ, "trait", types.TypeTrait, &v1beta1.TraitDefinition{}, usage.overrideTraitTypes[typ], had || hadOverride)
	}
	return errs, warnings
}
