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
	"strings"
	"testing"
)

const kubeV110 = `import "strings"

#Apply: {
	#do:       "apply"
	#provider: "kube"
	$params: {
		cluster: *"" | string
		value: {...}
	}
	$returns?: {
		value?: {...}
	}
	...
}

_lower: strings.ToLower("X")
`

// An example's title is its leading comment; its calls go through the wrappers to the function behind them.
func TestReadExample(t *testing.T) {
	src := []byte("// Apply a ConfigMap\n// to the hub.\nimport \"vela/op\"\n\na: op.#Apply & {}\n")
	w := wrappers{opPackage: {"#Apply": {Package: "vela/kube", Function: "#Apply", Via: opPackage}}}
	ex, err := readExample("x.cue", src, w)
	if err != nil {
		t.Fatal(err)
	}
	if ex.Title != "Apply a ConfigMap to the hub." || strings.HasPrefix(ex.Source, "//") {
		t.Errorf("title %q, source %q", ex.Title, ex.Source)
	}
	if want := []Use{{Package: "vela/kube", Function: "#Apply", Via: opPackage}}; !reflect.DeepEqual(ex.Calls, want) {
		t.Errorf("calls %v, want %v", ex.Calls, want)
	}
}

// Call sites are the fields that call a function, filed under the function behind any wrapper.
func TestCallSites(t *testing.T) {
	src := []byte(`import (
	"vela/kube"
	"vela/op"
)

template: {
	apply: kube.#Apply & {
		$params: value: parameter.value
	}
	wait: op.#ConditionalWait & {continue: apply.$returns.value != _|_}
}
`)
	w := wrappers{opPackage: {}}
	got, err := callSites("workflowstep/apply-object", src, w)
	if err != nil {
		t.Fatal(err)
	}
	if len(got["vela/kube.#Apply"]) != 1 || !strings.HasPrefix(got["vela/kube.#Apply"][0].Source, "apply: kube.#Apply") {
		t.Errorf("vela/kube.#Apply: %+v", got["vela/kube.#Apply"])
	}
	if len(got["vela/op.#ConditionalWait"]) != 1 {
		t.Errorf("want vela/op's own #ConditionalWait, got %v", sortedKeys(got))
	}
}

func TestCallSitesNested(t *testing.T) {
	src := []byte(`import (
	"vela/kube"
	"vela/op"
)

template: deploy: op.#Steps & {
	apply: kube.#Apply & {
		$params: value: parameter.value
	}
}
`)
	got, err := callSites("workflowstep/deploy", src, wrappers{opPackage: {}})
	if err != nil {
		t.Fatal(err)
	}
	if len(got["vela/kube.#Apply"]) != 1 || len(got["vela/op.#Steps"]) != 1 {
		t.Errorf("want the group and the call inside it, got %v", sortedKeys(got))
	}
}

func TestShortest(t *testing.T) {
	sites := []CallSite{{"a", "xxxxx"}, {"b", "xx"}, {"b", "x"}, {"c", "xxx"}}
	got := shortest(sites, 2)
	if want := []CallSite{{"b", "x"}, {"c", "xxx"}}; !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

// The site's CUE actions page gives one example per function heading that has one.
func TestActionsDocExamples(t *testing.T) {
	md := []byte("## Resource Management\n\n### Apply\n\nApply resources.\n\n**Parameters**\n\n```\n#Apply: {}\n```\n\n" +
		"**Example**\n\n```\nimport \"vela/op\"\nmyApply: op.#Apply & {value: {}}\n```\n\n### Read\n\nNo example here.\n")
	w := wrappers{opPackage: {"#Apply": {Package: "vela/kube", Function: "#Apply", Via: opPackage}}}
	exs, err := actionsDocExamples("cue-actions.md", md, w)
	if err != nil {
		t.Fatal(err)
	}
	if len(exs) != 1 || exs[0].File != "cue-actions.md#apply" || exs[0].Calls[0].Package != "vela/kube" {
		t.Fatalf("got %+v", exs)
	}
}

// An example written for another layout compiles, since functions end in ..., but sets fields the function doesn't
// declare.
func TestExampleFits(t *testing.T) {
	fns, err := providerFile("vela/kube", []byte(kubeV110), false)
	if err != nil {
		t.Fatal(err)
	}
	index := map[string]Function{fnKey(stepContext, "vela/kube", "#Apply"): fns[0]}
	for name, c := range map[string]struct {
		src string
		ok  bool
	}{
		"as declared":          {"import \"vela/kube\"\na: kube.#Apply & {$params: {cluster: \"x\", value: {}}}\n", true},
		"the 1.9 flat layout":  {"import \"vela/kube\"\na: kube.#Apply & {value: {}}\n", false},
		"an unknown parameter": {"import \"vela/kube\"\na: kube.#Apply & {$params: wait: true}\n", false},
		"a scalar $params":     {"import \"vela/kube\"\na: kube.#Apply & {$params: \"x\"}\n", false},
		"a list $returns":      {"import \"vela/kube\"\na: kube.#Apply & {$returns: []}\n", false},
		"an unknown function":  {"import \"vela/kube\"\na: kube.#Patch & {}\n", false},
		"the wrong kind":       {"import \"vela/kube\"\na: kube.#Apply & {$params: cluster: {name: \"x\"}}\n", false},
		"a reference":          {"import \"vela/kube\"\na: kube.#Apply & {$params: cluster: parameter.cluster}\n", true},
	} {
		err := exampleFits([]byte(c.src), stepContext, wrappers{}, index, nil)
		if (err == nil) != c.ok {
			t.Errorf("%s: got %v", name, err)
		}
	}
	// vela/kube in a template is another package: workflow's #Apply isn't there.
	if err := exampleFits([]byte("import \"vela/kube\"\na: kube.#Apply & {}\n"), templateContext, wrappers{}, index, nil); err == nil {
		t.Error("in a template: want an error")
	}
}

func TestCallsAFunction(t *testing.T) {
	fns := map[string]Function{fnKey(stepContext, "vela/kube", "#Apply"): {Name: "#Apply"}}
	types := Example{Calls: []Use{{Package: "vela/kube", Function: "#Resource"}}}
	if callsAFunction(types, stepContext, fns) {
		t.Error("an example naming only a type calls no function")
	}
	calls := Example{Calls: []Use{{Package: "vela/kube", Function: "#Resource"}, {Package: "vela/kube", Function: "#Apply"}}}
	if !callsAFunction(calls, stepContext, fns) {
		t.Error("an example calling #Apply calls a function")
	}
}
