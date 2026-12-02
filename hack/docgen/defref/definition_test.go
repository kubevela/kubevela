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
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A definition's header gives its kind and description; its parameter's fields expand the file's own definitions,
// lists of structs, and fields that take one of several structs.
func TestReadDefinition(t *testing.T) {
	src := []byte(`"probe": {
	type: "trait"
	description: "Add a probe."
}
template: {
	#Port: {
		// +usage=The port
		port: int
	}
	parameter: {
		// +usage=The container
		containerName: *"" | string
		ports?: [...#Port]
		labels: [string]: string
		check: close({value: string}) | close({secretRef: {name: string}})
	}
}
`)
	d, err := readDefinition(src)
	if err != nil {
		t.Fatal(err)
	}
	if d.Kind != "trait" || d.Description != "Add a probe." || len(d.Params) != 4 {
		t.Fatalf("got %+v", d)
	}
	byName := map[string]Field{}
	for _, f := range d.Params {
		byName[f.Name] = f
	}
	if f := byName["containerName"]; f.Default != `""` || f.Usage != "The container" || displayType(f.Type) != "string" {
		t.Errorf("containerName: %+v", f)
	}
	if f := byName["ports"]; f.Type != "list" || len(f.Fields) != 1 || f.Fields[0].Usage != "The port" {
		t.Errorf("ports: %+v", f)
	}
	if got := displayType(byName["labels"].Type); got != "map[string]string" {
		t.Errorf("labels: %s", got)
	}
	if f := byName["check"]; f.Type != "one of" || len(f.Alternatives) != 2 {
		t.Errorf("check: %+v", f)
	}
}

func TestDisplayType(t *testing.T) {
	for src, want := range map[string]string{
		`"a" | "b"`:       "a or b",
		`[...string]`:     "[]string",
		`{...}`:           "object",
		`int`:             "int",
		`int & >=0`:       "int",
		`_`:               "any",
		`{[string]: int}`: "map[string]int",
	} {
		if got := displayType(src); got != want {
			t.Errorf("%s: got %q, want %q", src, got, want)
		}
	}
}

// Fields are listed as the addon catalog lists them: hidden ones left out, a default stated in the usage moved to
// the default tag, immutable ones locked.
func TestFieldMarkers(t *testing.T) {
	d, err := readDefinition([]byte(`
"x": {type: "trait", attributes: {}}
template: parameter: {
	// +usage=The image to run
	// +immutable
	image: string
	// +ignore
	internal?: bool
	// +usage=Replicas to run. Default: 1
	replicas?: int
}
`))
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Params) != 2 || d.Params[0].Name != "image" || !d.Params[0].Immutable {
		t.Fatalf("params: %+v", d.Params)
	}
	row := fieldRow(d.Params[1])
	if !strings.Contains(row, "default <code>1</code>") || !strings.Contains(row, ">Replicas to run.<") {
		t.Errorf("replicas: %s", row)
	}
	if !strings.Contains(fieldRow(d.Params[0]), "addon-param-lock") {
		t.Errorf("image is not locked")
	}
}

// Text from definitions can't break the page: MDX and Markdown markup is escaped.
func TestEsc(t *testing.T) {
	got := esc("*x* {y} <z> `c` [l]")
	for _, bad := range []string{"*", "{", "<", "`", "["} {
		if strings.Contains(got, bad) {
			t.Errorf("%q still holds %q", got, bad)
		}
	}
}

// A definition labelled deprecated, with the label KubeVela 1.12 reads or the one before it, says so on its page, so a
// reader doesn't start using one an Application will be refused for.
func TestDeprecatedDefinition(t *testing.T) {
	for _, label := range []string{`"definition.oam.dev/deprecated": "true"`, `"deprecated": "true"`, `"custom.definition.oam.dev/deprecated": "true"`} {
		d, err := readDefinition([]byte(`"pure-ingress": {
	type: "trait"
	labels: {` + label + `}
	description: "Enable public web traffic for the component without creating a Service."
}
template: parameter: domain: string
`))
		if err != nil {
			t.Fatal(err)
		}
		if !d.Deprecated {
			t.Errorf("%s: not read as deprecated", label)
		}
	}
	d, err := readDefinition([]byte(`"gateway": {type: "trait", labels: {"definition.oam.dev/deprecated": "false"}}` + "\ntemplate: parameter: {}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if d.Kind != "trait" || d.Deprecated {
		t.Errorf(`"false" is not deprecated: %+v`, d)
	}

	w := &writer{dir: t.TempDir(), minor: "next"}
	d, err = readDefinition([]byte(`"pure-ingress": {type: "trait", labels: {"definition.oam.dev/deprecated": "true"}, description: "Enable public web traffic."}` + "\ntemplate: parameter: domain: string\n"))
	if err != nil {
		t.Fatal(err)
	}
	if err := w.definitionPages("trait/pure-ingress", []DefinitionRange{{Range: Range{From: "HEAD"}, Definition: d}}); err != nil {
		t.Fatal(err)
	}
	page, err := os.ReadFile(filepath.Join(w.dir, definitionsDir, "trait", "pure-ingress.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(page), ":::warning Deprecated\n") {
		t.Errorf("the page doesn't say it's deprecated:\n%s", page)
	}
}
