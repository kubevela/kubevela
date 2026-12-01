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

package main

import (
	"fmt"
	"path"
	"regexp"
	"strconv"
	"strings"

	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/format"
	"cuelang.org/go/cue/parser"
)

// Projects the reference is generated for: KubeVela's definitions and providers, or standalone workflow's.
const (
	kubevelaProject = "kubevela"
	workflowProject = "workflow"
)

// project is the one this run generates for, from -project.
var project = kubevelaProject

// workflowDefinitionDirs are where workflow's chart keeps its step definitions: templates/definitions until 0.8, then
// definitions, applied after the controller is up.
var workflowDefinitionDirs = []string{"charts/vela-workflow/templates/definitions", "charts/vela-workflow/definitions"}

// definitionFiles lists the definitions a tag ships, as name (<type>/<name>) to file.
func definitionFiles(r repo, tag, defsDir string) (map[string]string, error) {
	out := map[string]string{}
	if project == workflowProject {
		for _, dir := range workflowDefinitionDirs {
			files, err := r.files(tag, dir)
			if err != nil {
				return nil, err
			}
			for _, f := range files {
				if path.Dir(f) == dir && strings.HasSuffix(f, ".yaml") {
					out["workflowstep/"+strings.TrimSuffix(path.Base(f), ".yaml")] = f
				}
			}
		}
		return out, nil
	}
	files, err := r.files(tag, defsDir)
	if err != nil {
		return nil, err
	}
	for _, f := range files {
		if name, ok := definitionName(defsDir, f); ok {
			out[name] = f
		}
	}
	return out, nil
}

// definitionSource is a definition's CUE at a tag: the file itself, or the CUE a chart's YAML carries.
func definitionSource(r repo, tag, file string) ([]byte, error) {
	src, err := r.show(tag, file)
	if err != nil || !strings.HasSuffix(file, ".yaml") {
		return src, err
	}
	out, err := cueFromYAML(src)
	if err != nil {
		return nil, fmt.Errorf("%s at %s: %w", file, tag, err)
	}
	return out, nil
}

var (
	yamlKind        = regexp.MustCompile(`(?m)^kind:\s*(\S+)\s*$`)
	yamlName        = regexp.MustCompile(`(?m)^  name:\s*(\S+)\s*$`)
	yamlDescription = regexp.MustCompile(`(?m)^\s*definition\.oam\.dev/description:\s*(.+?)\s*$`)
	yamlTemplate    = regexp.MustCompile(`^(\s*)template:\s*\|[-+]?\s*$`)
)

// definitionTypes is the type a definition's CUE header names, by its kind.
var definitionTypes = map[string]string{
	"ComponentDefinition":    "component",
	"TraitDefinition":        "trait",
	"PolicyDefinition":       "policy",
	"WorkflowStepDefinition": "workflow-step",
}

// cueFromYAML writes a definition rendered into a chart's YAML back as the CUE file it was generated from: a header
// naming its type and description, and its template. The YAML is a Helm template, so it is read as text.
func cueFromYAML(src []byte) ([]byte, error) {
	s := string(src)
	kind := yamlKind.FindStringSubmatch(s)
	name := yamlName.FindStringSubmatch(s)
	if kind == nil || name == nil || definitionTypes[kind[1]] == "" {
		return nil, fmt.Errorf("not a definition")
	}
	desc := ""
	if m := yamlDescription.FindStringSubmatch(s); m != nil {
		desc = yamlScalar(m[1])
	}
	tmpl, err := yamlBlock(s)
	if err != nil {
		return nil, err
	}
	f, err := parser.ParseFile("template.cue", tmpl, parser.ParseComments)
	if err != nil {
		return nil, err
	}
	var imports, rest []ast.Decl
	for _, d := range f.Decls {
		if _, ok := d.(*ast.ImportDecl); ok {
			imports = append(imports, d)
		} else {
			rest = append(rest, d)
		}
	}
	var b strings.Builder
	if len(imports) > 0 {
		out, err := format.Node(&ast.File{Decls: imports})
		if err != nil {
			return nil, err
		}
		b.Write(out)
		b.WriteString("\n")
	}
	fmt.Fprintf(&b, "%s: {\n\ttype:        %s\n\tdescription: %s\n}\n",
		strconv.Quote(name[1]), strconv.Quote(definitionTypes[kind[1]]), strconv.Quote(desc))
	body, err := format.Node(&ast.File{Decls: rest})
	if err != nil {
		return nil, err
	}
	b.WriteString("template: {\n")
	b.Write(body)
	b.WriteString("\n}\n")
	return []byte(b.String()), nil
}

// yamlBlock is the literal block under the template key, its indentation removed.
func yamlBlock(s string) ([]byte, error) {
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		m := yamlTemplate.FindStringSubmatch(l)
		if m == nil {
			continue
		}
		indent := -1
		var out []string
		for _, b := range lines[i+1:] {
			if strings.TrimSpace(b) == "" {
				out = append(out, "")
				continue
			}
			n := len(b) - len(strings.TrimLeft(b, " "))
			if indent < 0 {
				indent = n
			}
			if n < indent || n <= len(m[1]) {
				break
			}
			out = append(out, b[indent:])
		}
		return []byte(strings.Join(out, "\n")), nil
	}
	return nil, fmt.Errorf("no template")
}

// yamlScalar is a plain, single- or double-quoted YAML scalar's value.
func yamlScalar(v string) string {
	switch {
	case strings.HasPrefix(v, `"`):
		if u, err := strconv.Unquote(v); err == nil {
			return u
		}
	case strings.HasPrefix(v, "'") && strings.HasSuffix(v, "'") && len(v) > 1:
		return strings.ReplaceAll(v[1:len(v)-1], "''", "'")
	}
	return v
}

// sidebar is the docs sidebar the project's pages show.
func sidebar() string {
	if project == workflowProject {
		return workflowProject
	}
	return "docs"
}
