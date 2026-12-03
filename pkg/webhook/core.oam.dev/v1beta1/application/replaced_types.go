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

	"k8s.io/apimachinery/pkg/util/validation/field"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/appfile"
	oamutil "github.com/oam-dev/kubevela/pkg/oam/util"
	"github.com/oam-dev/kubevela/pkg/workflow/step"
)

// ValidateReplacedTypes warns of each type the Application names that no
// definition has and that resolves to the definition replacing it. A type
// that does not resolve is left to the rest of validation.
func (h *ValidatingHandler) ValidateReplacedTypes(ctx context.Context, app *v1beta1.Application) []string {
	defCtx := oamutil.SetNamespaceInCtx(ctx, app.Namespace)
	var warnings []string
	check := func(typ string, capType types.CapType, paths []*field.Path) {
		r, err := appfile.ResolveType(defCtx, h.Client, typ, capType)
		if err != nil || r.ReplacedBy == "" {
			return
		}
		msg := appfile.TypeReplacement{Type: typ, ReplacedBy: r.ReplacedBy}.String()
		for _, p := range paths {
			warnings = append(warnings, p.String()+": "+msg)
		}
	}
	usage := collectDefinitionUsage(app)
	for _, typ := range sortedKeys(usage.componentTypes) {
		check(typ, types.TypeComponentDefinition, componentTypePaths(usage.componentTypes[typ]))
	}
	for _, typ := range sortedKeys(usage.traitTypes) {
		check(typ, types.TypeTrait, traitTypePaths(usage.traitTypes[typ]))
	}
	for _, typ := range sortedKeys(usage.policyTypes) {
		if !appfile.IsBuiltinPolicyType(typ) {
			check(typ, types.TypePolicy, policyTypePaths(usage.policyTypes[typ]))
		}
	}
	for _, typ := range sortedKeys(usage.workflowStepTypes) {
		if !step.IsBuiltinWorkflowStepType(typ) {
			check(typ, types.TypeWorkflowStep, workflowStepTypePaths(usage.workflowStepTypes[typ]))
		}
	}
	for _, typ := range sortedKeys(usage.sourceTypes) {
		check(typ, types.TypeSource, sourceTypePaths(usage.sourceTypes[typ]))
	}
	return warnings
}
