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
// component's workload, and its appliesToComponents against the component's
// definition. Admission uses both checks; filters.ByAppliedWorkload is given
// only a workload, so it checks appliesToWorkloads alone.
package appliesto

import (
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/crate/naming"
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

// AllowsComponent reports whether components, a trait's appliesToComponents,
// allow it on a component known by names: its type as the Application wrote
// it, the definition that type resolved to, and the definitions it extends.
// One listed name is enough. An empty list allows anything.
//
// Names and entries are compared by the definition they name, so a pinned
// revision ("webservice@v3") counts as its definition, and a crate reference
// ("kit/v1/bucket") matches its installed name ("kit-v1-bucket").
func AllowsComponent(components []string, names ...string) bool {
	if len(components) == 0 {
		return true
	}
	listed := make(map[string]bool, len(components))
	for _, c := range components {
		listed[definitionKey(c)] = true
	}
	return slices.ContainsFunc(names, func(name string) bool {
		return listed[definitionKey(name)]
	})
}

// definitionKey is the installed definition name a type or entry refers to.
func definitionKey(name string) string {
	if i := strings.LastIndex(name, "@"); i > 0 {
		name = name[:i]
	}
	return naming.DefinitionNameOf(name)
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
