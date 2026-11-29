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
	if got := displayType(byName["labels"].Type); got != "map of string to string" {
		t.Errorf("labels: %s", got)
	}
	if f := byName["check"]; f.Type != "one of" || len(f.Alternatives) != 2 {
		t.Errorf("check: %+v", f)
	}
}

func TestDisplayType(t *testing.T) {
	for src, want := range map[string]string{
		`"a" | "b"`:   "a or b",
		`[...string]`: "list of string",
		`{...}`:       "object",
		`int`:         "int",
	} {
		if got := displayType(src); got != want {
			t.Errorf("%s: got %q, want %q", src, got, want)
		}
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
