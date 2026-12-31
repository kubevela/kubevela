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

package cuex

import (
	"fmt"
	"path"
	"sort"
	"strconv"
	"strings"

	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/parser"

	"github.com/oam-dev/kubevela/pkg/oam"
)

// refusedWorkloadImports are packages component, trait and policy templates
// may not import at all.
var refusedWorkloadImports = map[string]string{
	"vela/http":     "templates may not reach the network; resolve the data with a SourceDefinition",
	"vela/config":   "config validation belongs in config templates",
	"vela/registry": "templates may not reach the network; resolve the data with a SourceDefinition",
}

// refusedSelectors are the functions those templates may not call of the
// packages they may import, and why.
var refusedSelectors = map[string]map[string]string{
	"vela/kube": {
		"#Apply": "templates may not write to the cluster; use a workflow step",
		"#Patch": "templates may not write to the cluster; use a workflow step",
	},
	"vela/config": {
		"#ImageRegistry":  refusedWorkloadImports["vela/config"],
		"#HelmRepository": refusedWorkloadImports["vela/config"],
	},
}

// CheckWorkloadTemplate refuses a component, trait or policy template that
// writes to the cluster or reaches the network: one that imports vela/http,
// vela/config or vela/registry, or calls vela/kube #Apply or #Patch. Writes
// belong in workflow steps. It is checked on the template's syntax because
// provider calls usually sit in hidden fields, which validation does not
// visit, so an undefined selector there would not be reported.
func CheckWorkloadTemplate(src string) error {
	return checkTemplate(src, nil)
}

// checkTemplate is CheckWorkloadTemplate with the refused imports in allowed
// let through.
func checkTemplate(src string, allowed map[string]bool) error {
	f, err := parser.ParseFile("template", src, parser.ParseComments)
	if err != nil {
		// A template that does not parse is reported by compilation, with
		// its position; this check has nothing to add.
		return nil //nolint:nilerr
	}
	refused := map[string]map[string]string{}
	var problems []string
	for _, spec := range f.Imports {
		p, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			continue
		}
		if why, ok := refusedWorkloadImports[p]; ok && !allowed[p] {
			problems = append(problems, fmt.Sprintf("import %q: %s", p, why))
			continue
		}
		if selectors, ok := refusedSelectors[p]; ok {
			name := path.Base(p)
			if spec.Name != nil {
				name = spec.Name.Name
			}
			refused[name] = selectors
		}
	}
	seen := map[string]bool{}
	ast.Walk(f, func(n ast.Node) bool {
		sel, ok := n.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		x, ok := sel.X.(*ast.Ident)
		if !ok || refused[x.Name] == nil {
			return true
		}
		label, _, _ := ast.LabelName(sel.Sel)
		if why, ok := refused[x.Name][label]; ok && !seen[x.Name+label] {
			seen[x.Name+label] = true
			problems = append(problems, fmt.Sprintf("%s.%s: %s", x.Name, label, why))
		}
		return true
	}, nil)
	if len(problems) == 0 {
		return nil
	}
	sort.Strings(problems)
	switch {
	case allowed["vela/http"]:
		return fmt.Errorf("policy templates may not write to the cluster: %s", strings.Join(problems, "; "))
	case len(allowed) > 0:
		return fmt.Errorf("policy templates outside %s may not write or reach the network: %s", oam.SystemDefinitionNamespace, strings.Join(problems, "; "))
	}
	return fmt.Errorf("component, trait and policy templates may not write or reach the network: %s", strings.Join(problems, "; "))
}
