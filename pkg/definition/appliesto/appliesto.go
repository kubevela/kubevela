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

// Package appliesto matches a TraitDefinition's appliesToWorkloads against a
// component's workload. Admission and the trait list both use it, so the same
// workload gets the same answer from each.
package appliesto

import (
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/oam-dev/kubevela/apis/types"
)

// Allows reports whether rules allow a trait on a component whose workload is
// workload, in <plural>.<group> form. An empty list allows anything. So does a
// component with no workload type (empty, or the autodetect type of e.g.
// k8s-objects), since there is no workload to compare.
func Allows(rules []string, workload string) bool {
	if len(rules) == 0 || workload == "" || workload == types.AutoDetectWorkloadDefinition {
		return true
	}
	return slices.ContainsFunc(rules, func(rule string) bool {
		return ruleMatches(rule, workload)
	})
}

// ruleMatches checks one appliesToWorkloads entry against a workload.
func ruleMatches(rule, workload string) bool {
	// "deployments.apps/v1" is matched as "deployments.apps".
	rule, _, _ = strings.Cut(rule, "/")
	switch {
	// "*" matches any workload.
	case rule == "*":
		return true
	// "*.apps" matches any workload in the apps group, e.g. deployments.apps.
	case strings.HasPrefix(rule, "*."):
		return schema.ParseGroupResource(workload).Group == strings.TrimPrefix(rule, "*.")
	// "deployments.apps" matches only that workload.
	default:
		return rule == workload
	}
}
