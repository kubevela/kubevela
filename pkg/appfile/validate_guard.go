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
	"sort"

	"github.com/kubevela/workflow/pkg/cue/process"

	velaprocess "github.com/oam-dev/kubevela/pkg/cue/process"
)

// What the bounded admission child (webhookutils.GuardApplication) needs to
// render an Application the way ValidateCUESchematicAppfile does, without the
// Appfile, which it does not have.

// SuppliedParamKeys are the parameter keys workflow steps and override
// policies supply at runtime (getWorkflowAndPolicySuppliedParams), sorted.
func SuppliedParamKeys(a *Appfile) []string {
	set := getWorkflowAndPolicySuppliedParams(a)
	keys := make([]string, 0, len(set))
	for k := range set {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// ValidationParams returns the parameters ValidateCUESchematicAppfile renders a
// component with traits and with supplied keys: its own, plus a default for each
// supplied parameter it lacks (augmentComponentParamsForValidation). skip
// reports a component whose traits it does not validate at all.
func ValidationParams(wl *Component, supplied []string, ctxData velaprocess.ContextData) (skip bool, params map[string]any) {
	set := make(map[string]bool, len(supplied))
	for _, k := range supplied {
		set[k] = true
	}
	return (&Parser{}).augmentComponentParamsForValidation(wl, set, ctxData)
}

// WithPolicyContextImports is a template with the policy context view's
// imports added, as the policy context pass evaluates it.
func WithPolicyContextImports(template, imports string) string {
	return withImports(template, imports)
}

// WithPolicyContextFile is pCtx with extra added to the context file every
// template is evaluated with, as the policy context pass does.
func WithPolicyContextFile(pCtx process.Context, extra string) process.Context {
	return policyContextFile{Context: pCtx, extra: extra}
}
