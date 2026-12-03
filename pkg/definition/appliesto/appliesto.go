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

// Package appliesto matches a TraitDefinition's appliesToWorkloads entries
// against a component's workload type. Both admission validation and definition
// filtering share it so the UI picker agrees with admission.
package appliesto

import (
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/oam-dev/kubevela/apis/types"
)

// Matches reports whether rules allow a trait on workload.
//
// An empty list allows anything. So does an empty workload or
// types.AutoDetectWorkloadDefinition (the component kind is not fixed before
// render, so traits cannot be ruled out by workload).
func Matches(rules []string, workload string) bool {
	workload, _, _ = strings.Cut(workload, "/")
	if len(rules) == 0 || workload == "" || workload == types.AutoDetectWorkloadDefinition {
		return true
	}
	return slices.ContainsFunc(rules, func(rule string) bool {
		return ruleMatches(rule, workload)
	})
}

// ruleMatches checks one appliesToWorkloads entry against a normalized workload.
func ruleMatches(rule, workload string) bool {
	// "deployments.apps/v1" is matched as "deployments.apps".
	rule, _, _ = strings.Cut(rule, "/")
	switch {
	// "*" matches any workload.
	case rule == "*":
		return true
	// "*.apps" matches any workload in the apps group, e.g. deployments.apps.
	case strings.HasPrefix(rule, "*."):
		group := strings.TrimPrefix(rule, "*.")
		return group != "" && schema.ParseGroupResource(workload).Group == group
	// "deployments.apps" matches only that workload.
	default:
		return rule == workload
	}
}
