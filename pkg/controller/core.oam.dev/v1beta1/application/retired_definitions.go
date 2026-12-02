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
	"sort"

	kerrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/appfile"
	velacache "github.com/oam-dev/kubevela/pkg/cache"
	"github.com/oam-dev/kubevela/pkg/oam"
	oamutil "github.com/oam-dev/kubevela/pkg/oam/util"
	"github.com/oam-dev/kubevela/pkg/workflow/step"
)

// definitionsActiveCondition is False while the Application uses a retired
// definition, which stops its reconcile.
const definitionsActiveCondition = "DefinitionsActive"

// retiredDefinitionsIn lists, as "<kind> <type>", each definition app uses
// that is labelled retired, sorted.
func retiredDefinitionsIn(ctx context.Context, cli client.Client, app *v1beta1.Application) ([]string, error) {
	ctx = oamutil.SetNamespaceInCtx(ctx, app.Namespace)
	seen := map[string]bool{}
	var out []string
	check := func(typ, noun string, capType types.CapType, def client.Object) error {
		key := noun + " " + typ
		if typ == "" || seen[key] {
			return nil
		}
		seen[key] = true
		resolved, err := appfile.ResolveCrateType(ctx, cli, typ, capType)
		if appfile.IsTypeReferenceError(err) {
			return nil // a type that does not resolve is reported by the parse, not as retired
		}
		if err != nil {
			return err
		}
		if err := oamutil.GetDefinition(ctx, cli, def, velacache.BaseTypeName(resolved)); err != nil {
			if kerrors.IsNotFound(err) {
				return nil
			}
			return err
		}
		if oam.LifecycleOf(def.GetLabels(), def.GetAnnotations()).Retired {
			out = append(out, key)
		}
		return nil
	}
	for _, c := range app.Spec.Components {
		if err := check(c.Type, "component type", types.TypeComponentDefinition, &v1beta1.ComponentDefinition{}); err != nil {
			return nil, err
		}
		for _, t := range c.Traits {
			if err := check(t.Type, "trait", types.TypeTrait, &v1beta1.TraitDefinition{}); err != nil {
				return nil, err
			}
		}
	}
	for _, typ := range velacache.OverrideComponentTypes(app) {
		if err := check(typ, "component type", types.TypeComponentDefinition, &v1beta1.ComponentDefinition{}); err != nil {
			return nil, err
		}
	}
	for _, typ := range velacache.OverrideTraitTypes(app) {
		if err := check(typ, "trait", types.TypeTrait, &v1beta1.TraitDefinition{}); err != nil {
			return nil, err
		}
	}
	for _, src := range app.Spec.Sources {
		if err := check(src.Type, "source", types.TypeSource, &v1beta1.SourceDefinition{}); err != nil {
			return nil, err
		}
	}
	for _, p := range app.Spec.Policies {
		if !appfile.IsBuiltinPolicyType(p.Type) {
			if err := check(p.Type, "policy", types.TypePolicy, &v1beta1.PolicyDefinition{}); err != nil {
				return nil, err
			}
		}
	}
	if app.Spec.Workflow != nil {
		stepType := func(typ string) error {
			if step.IsBuiltinWorkflowStepType(typ) {
				return nil
			}
			return check(typ, "workflow step", types.TypeWorkflowStep, &v1beta1.WorkflowStepDefinition{})
		}
		for _, s := range app.Spec.Workflow.Steps {
			if err := stepType(s.Type); err != nil {
				return nil, err
			}
			for _, sub := range s.SubSteps {
				if err := stepType(sub.Type); err != nil {
					return nil, err
				}
			}
		}
	}
	sort.Strings(out)
	return out, nil
}
