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
	"reflect"
	"testing"
)

func TestUses(t *testing.T) {
	src := `
import (
	"vela/kube"
	h "vela/http"
	"strings"
)

"apply-thing": {type: "workflow-step"}
template: {
	apply: kube.#Apply & {$params: value: parameter.value}
	again: kube.#Apply & {}
	call:  h.#HTTPDo & {}
	name:  strings.ToLower("X")
	parameter: value: {...}
}
`
	got, err := uses([]byte(src), nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []Use{{Package: "vela/http", Function: "#HTTPDo"}, {Package: "vela/kube", Function: "#Apply"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("uses:\n got %v\nwant %v", got, want)
	}
}

func TestUsesFollowsVelaOp(t *testing.T) {
	op, err := opAliases(opPackage, []byte(`
import (
	"vela/kube"
	"vela/oam"
)

#Apply: kube.#Apply
#ApplyComponent: oam.#ApplyComponent
#Steps: {...}
`))
	if err != nil {
		t.Fatal(err)
	}
	src := `
import "vela/op"

template: {
	a: op.#Apply & {}
	c: op.#ApplyComponent & {}
	s: op.#Steps & {}
}
`
	got, err := uses([]byte(src), wrappers{opPackage: op})
	if err != nil {
		t.Fatal(err)
	}
	want := []Use{
		{Package: "vela/kube", Function: "#Apply", Via: "vela/op"},
		{Package: "vela/oam", Function: "#ApplyComponent", Via: "vela/op"},
		{Package: "vela/op", Function: "#Steps"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("uses:\n got %v\nwant %v", got, want)
	}
}

func TestLegacyFunctions(t *testing.T) {
	got, err := legacyFunctions("vela/kube", []byte(`
#Apply: {
	#do:       "apply"
	#provider: "op"
	value: {...}
}
#Read: {
	#do: "read"
}
#Placement: {
	cluster:   string
	namespace: string
}
#LoadComponets: {
	#do: "load"
}
#Load: #LoadComponets
helper: 1
`))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]Use{
		"#Apply":         {Package: "vela/kube", Function: "#Apply", Via: "vela/op"},
		"#Read":          {Package: "vela/kube", Function: "#Read", Via: "vela/op"},
		"#LoadComponets": {Package: "vela/kube", Function: "#LoadComponets", Via: "vela/op"},
		"#Load":          {Package: "vela/kube", Function: "#LoadComponets", Via: "vela/op"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("legacyFunctions:\n got %v\nwant %v", got, want)
	}
}

func TestOpAliasesWithoutImports(t *testing.T) {
	got, err := opAliases(opPackage, []byte(`
#Deploy: multicluster.#Deploy
#ApplyApplication: #Steps & {}
`))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]Use{"#Deploy": {Package: "vela/multicluster", Function: "#Deploy", Via: "vela/op"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("opAliases:\n got %v\nwant %v", got, want)
	}
}

func TestPinnedRef(t *testing.T) {
	goMod := "module x\n\nrequire (\n\tgithub.com/kubevela/workflow v0.6.1-0.20241210074645-d8a85b26c862\n\tgithub.com/kubevela/pkg v1.11.2\n)\n"
	if got, _ := pinnedRef(goMod, "github.com/kubevela/workflow"); got != "d8a85b26c862" {
		t.Fatalf("pseudo-version: got %q", got)
	}
	if got, _ := pinnedRef(goMod, "github.com/kubevela/pkg"); got != "v1.11.2" {
		t.Fatalf("tag: got %q", got)
	}
	if got, _ := pinnedRef("module x\n\nrequire github.com/kubevela/pkg v1.11.2 // indirect\n", "github.com/kubevela/pkg"); got != "v1.11.2" {
		t.Fatalf("single-line, indirect: got %q", got)
	}
	if got, _ := pinnedRef("module x\n\nrequire (\n\tgithub.com/kubevela/pkg v1.11.2 // indirect\n)\n", "github.com/kubevela/pkg"); got != "v1.11.2" {
		t.Fatalf("block, indirect: got %q", got)
	}
	if _, err := pinnedRef(goMod, "github.com/kubevela/missing"); err == nil {
		t.Fatal("a module go.mod lacks is an error")
	}
}

func TestPkgRefPinned(t *testing.T) {
	// A pinned pkg tree is read at its pin, not at the version kubevela's go.mod names (which isn't read at all).
	if got, err := pkgRef(repo{dir: "/nonexistent"}, repo{pin: "HEAD"}, "v1.11.0"); err != nil || got != "HEAD" {
		t.Fatalf("got %q, %v", got, err)
	}
}
