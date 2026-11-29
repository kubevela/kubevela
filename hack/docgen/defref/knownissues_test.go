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
	"reflect"
	"strings"
	"testing"
)

// A reference to a definition no file of the package declares is reported; one in another package, a declared one
// and #do are not.
func TestUndeclaredRefs(t *testing.T) {
	a := []byte("#Load: {\n\t#do: \"load\"\n\tcomponents: [...#Component]\n\tplacement: #Placement\n\tother: multicluster.#Cluster\n}\n")
	b := []byte("#Placement: {cluster: string}\n")
	if got := undeclaredRefs([][]byte{a, b}); !reflect.DeepEqual(got, []string{"#Component"}) {
		t.Errorf("got %v", got)
	}
}

// A repro fails inside an affected range, passes from a fix on, and isn't checked elsewhere.
func TestIssueExpect(t *testing.T) {
	is := Issue{
		Affected: []VersionRange{{From: "v1.10.0", To: "v1.10.4"}, {From: "v1.11.0", To: "v1.11.0"}},
		Fixed:    []string{"v1.10.5", "v1.11.1"},
	}
	for tag, want := range map[string][2]bool{
		"v1.9.15": {false, false},
		"v1.10.4": {true, false},
		"v1.10.5": {false, true},
		"v1.11.0": {true, false},
		"v1.11.1": {false, true},
		"v1.12.0": {false, true},
	} {
		if a, f := is.expect(tag); [2]bool{a, f} != want {
			t.Errorf("%s: got affected=%v fixed=%v", tag, a, f)
		}
	}
}

func TestReadIssues(t *testing.T) {
	dir := t.TempDir()
	write := func(slug, name, body string) {
		if err := os.MkdirAll(filepath.Join(dir, slug), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, slug, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("typo", "issue.yaml", "title: t\npackage: step vela/x\naffected:\n- {from: v1.10.0, to: v1.10.2}\n")
	write("typo", "repro.cue", "import \"vela/x\"\na: x.#A & {}\n")
	got, err := readIssues(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Slug != "typo" || got[0].Context != stepContext || len(got[0].Repro) == 0 {
		t.Fatalf("got %+v", got)
	}
	for name, body := range map[string]string{
		"both":    "title: t\npackage: step vela/x\ndefinition: trait/x\naffected:\n- {from: v1.10.0, to: v1.10.2}\n",
		"range":   "title: t\npackage: step vela/x\naffected:\n- {from: v1.10.2, to: v1.10.0}\n",
		"unknown": "title: t\npackage: step vela/x\nfixedIn: v1.11.0\naffected:\n- {from: v1.10.0, to: v1.10.2}\n",
	} {
		bad := t.TempDir()
		dir = bad
		write(name, "issue.yaml", body)
		if _, err := readIssues(bad); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("%s: want an error naming the folder, got %v", name, err)
		}
	}
}

func TestReproducesOnlyWhereTheTargetIs(t *testing.T) {
	// A patch without the definition or package: the repro isn't run there, so it can't count as a claim that fails.
	x := &tagIndex{kv: repo{dir: t.TempDir()},
		ps: map[string]*providers{"v1.9.0": {Functions: map[string]Function{}}},
		w:  map[string]wrappers{"v1.9.0": {}}}
	repro := []byte("import \"vela/kube\"\na: kube.#Apply & {}\n")
	for _, is := range []Issue{{Definition: "component/missing"}, {Package: "step vela/kube", Context: stepContext}} {
		got, err := is.reproduces(x, "vela-templates/definitions/internal", "v1.9.0", repro)
		if err != nil {
			t.Fatal(err)
		}
		if got.Present {
			t.Errorf("%+v: want absent at a patch without its target, got %+v", is, got)
		}
	}
}

func TestReproducesDefinitionInItsOwnContext(t *testing.T) {
	// A component's own source is checked where components render, whatever the issue's repro context defaults to.
	dir := t.TempDir()
	defs := "vela-templates/definitions/internal"
	if err := os.MkdirAll(filepath.Join(dir, defs, "component"), 0o750); err != nil {
		t.Fatal(err)
	}
	src := "import \"vela/kube\"\ntemplate: cm: kube.#Get & {$params: resource: {}}\n"
	if err := os.WriteFile(filepath.Join(dir, defs, "component", "web.cue"), []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	r := repo{dir: dir}
	for _, args := range [][]string{{"init", "-q"}, {"add", "-A"}, {"-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", "x"}} {
		if _, err := r.git(args...); err != nil {
			t.Fatal(err)
		}
	}
	fns := map[string]Function{fnKey(templateContext, "vela/kube", "#Get"): {Name: "#Get", Params: []Field{{Name: "resource"}}}}
	x := &tagIndex{kv: r, ps: map[string]*providers{"HEAD": {Functions: fns}}, w: map[string]wrappers{"HEAD": {}}}
	got, err := Issue{Definition: "component/web", Context: stepContext}.reproduces(x, defs, "HEAD", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Present || got.Shown != nil {
		t.Fatalf("want the component checked as a template, got %+v", got)
	}
}
