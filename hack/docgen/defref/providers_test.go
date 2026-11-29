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

// A provider file from 1.10 on: parameters under $params, results under $returns.
func TestProviderFile(t *testing.T) {
	src := []byte(`// kube.cue

#Apply: {
	#do:       "apply"
	#provider: "kube"

	$params: {
		// +usage=The cluster to use
		cluster: *"" | string
		// +usage=The resource to apply
		value: {...}
		patch?: {...}
		options?: {
			// +usage=Wait for it
			wait: *false | bool
		}
	}

	$returns?: {
		// +usage=The error message if the action failed
		err?: string
	}
	...
}

#Helper: string
`)
	fns, err := providerFile("vela/kube", src, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(fns) != 1 {
		t.Fatalf("want only #Apply, which calls a provider, got %d functions", len(fns))
	}
	f := fns[0]
	if f.Package != "vela/kube" || f.Name != "#Apply" || f.Do != "apply" {
		t.Errorf("got %s %s do=%s", f.Package, f.Name, f.Do)
	}
	want := []Field{
		{Name: "cluster", Type: "string", Default: `""`, Usage: "The cluster to use"},
		{Name: "value", Type: "{...}", Usage: "The resource to apply"},
		{Name: "patch", Type: "{...}", Optional: true},
		{Name: "options", Type: "struct", Optional: true, Fields: []Field{
			{Name: "wait", Type: "bool", Default: "false", Usage: "Wait for it"},
		}},
	}
	if !reflect.DeepEqual(f.Params, want) {
		t.Errorf("params:\n got %+v\nwant %+v", f.Params, want)
	}
	if want := []Field{{Name: "err", Type: "string", Optional: true, Usage: "The error message if the action failed"}}; !reflect.DeepEqual(f.Returns, want) {
		t.Errorf("returns:\n got %+v\nwant %+v", f.Returns, want)
	}
	if f.Hash == "" {
		t.Error("want a hash of the function's source")
	}
}

// Before 1.10 a function's fields are flat: parameters and results side by side, so all are listed as fields.
func TestProviderFileFlat(t *testing.T) {
	src := []byte(`#Read: {
	#do:       "read"
	#provider: "kube"
	// +usage=The cluster to use
	cluster: *"" | string
	value: {...}
	err?: string
	...
}
`)
	fns, err := providerFile("vela/kube", src, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(fns) != 1 || len(fns[0].Params) != 3 || fns[0].Returns != nil {
		t.Fatalf("want one function with three flat fields, got %+v", fns)
	}
}

// The hash follows the function's content, not its spacing or the comments between functions.
func TestProviderHashIgnoresFormatting(t *testing.T) {
	a := []byte("#X: {\n\t#do: \"x\"\n\t#provider: \"p\"\n\t$params: {v: string}\n}\n")
	b := []byte("// header\n\n#X: {\n\t#do:       \"x\"\n\t#provider: \"p\"\n\t$params: {\n\t\tv: string\n\t}\n}\n")
	fa, _ := providerFile("vela/p", a, false)
	fb, _ := providerFile("vela/p", b, false)
	if fa[0].Hash != fb[0].Hash {
		t.Errorf("hashes differ: %s, %s", fa[0].Hash, fb[0].Hash)
	}
}

// vela/op's own functions before 1.10 are the ones that aren't an alias of a provider package's.
func TestOpOwnFunctions(t *testing.T) {
	src := []byte(`#Apply: kube.#Apply
#ConditionalWait: {
	#do: "wait"
	continue: bool
	message?: string
}
#Steps: {
	#do: "steps"
	...
}
#ApplyApplication: #Steps & {
	components: #Steps & {}
}
`)
	fns, err := opOwnFunctions(opPackage, src)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, f := range fns {
		names = append(names, f.Name)
		if f.Package != opPackage {
			t.Errorf("%s is in %s, want %s", f.Name, f.Package, opPackage)
		}
	}
	if want := []string{"#ConditionalWait", "#Steps", "#ApplyApplication"}; !reflect.DeepEqual(names, want) {
		t.Errorf("got %v, want %v", names, want)
	}
}

// A legacy provider file belongs to the package whose directory, in the same repository, holds the file of that name.
func TestLegacyCounterpart(t *testing.T) {
	files := []string{
		"pkg/providers/builtin/workspace.cue",
		"pkg/providers/kube/kube.cue",
		"pkg/providers/legacy/workspace/workspace.cue",
		"pkg/providers/legacy/kube/kube.cue",
		"pkg/providers/legacy/time/time.cue",
	}
	for legacy, want := range map[string]string{
		"pkg/providers/legacy/workspace/workspace.cue": "vela/builtin",
		"pkg/providers/legacy/kube/kube.cue":           "vela/kube",
		"pkg/providers/legacy/time/time.cue":           "vela/time",
	} {
		if got, _ := legacyCounterpart(files, legacy); got != want {
			t.Errorf("%s: got %s, want %s", legacy, got, want)
		}
	}
}

// A function built from another names it and lists the fields it sets; a lowercase definition is a helper, not a
// function; #Steps has no #do and is still one.
func TestProviderFileComposites(t *testing.T) {
	src := []byte(`#HTTPDo: {
	#do:       "do"
	#provider: "http"
	$params: {method: *"GET" | string}
}
#HTTPPost: #HTTPDo & {method: "POST"}
#loadSecretInfo: {
	#do: "load"
}
#Steps: {
	...
}
`)
	fns, err := providerFile("vela/http", src, false)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]Function{}
	for _, f := range fns {
		got[f.Name] = f
	}
	if len(got) != 3 || got["#Steps"].Name == "" {
		t.Fatalf("want #HTTPDo, #HTTPPost and #Steps, got %v", sortedKeys(got))
	}
	post := got["#HTTPPost"]
	if post.Extends != "#HTTPDo" || !reflect.DeepEqual(post.Params, []Field{{Name: "method", Type: `"POST"`}}) {
		t.Errorf("#HTTPPost: %+v", post)
	}
}

// A struct of plain fields is a type, not a function; a composite that calls others is one.
func TestProviderFileTypes(t *testing.T) {
	src := []byte(`#Placement: {
	clusterSelector?: {name?: string}
}
#DeployCloudResource: {
	env: string
	prepare: #Placement & {}
	apply: kube.#Apply & {}
}
`)
	fns, err := providerFile("vela/op", src, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(fns) != 1 || fns[0].Name != "#DeployCloudResource" {
		t.Fatalf("want only #DeployCloudResource, got %+v", fns)
	}
}

func TestLegacyOwnFlat(t *testing.T) {
	dir := t.TempDir()
	legacy := "pkg/providers/legacy/terraform/terraform.cue"
	if err := os.MkdirAll(filepath.Join(dir, filepath.Dir(legacy)), 0o750); err != nil {
		t.Fatal(err)
	}
	src := "#DeployCloudResource: {\n\t// +usage=The env to deploy to\n\tenv: string\n\tname: string\n\tdeploy: #Apply & {}\n}\n#Apply: {\n\t#do: \"apply\"\n}\n"
	if err := os.WriteFile(filepath.Join(dir, legacy), []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	r := repo{dir: dir}
	for _, args := range [][]string{{"init", "-q"}, {"add", "-A"}, {"-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", "x"}} {
		if _, err := r.git(args...); err != nil {
			t.Fatal(err)
		}
	}
	got, err := legacyOwn(r, "HEAD", []string{legacy}, legacy)
	if err != nil {
		t.Fatal(err)
	}
	fn := got["#DeployCloudResource"]
	if !fn.Flat || len(fn.Params) < 2 || fn.Params[0].Name != "env" {
		t.Fatalf("want the legacy layout's own fields as parameters, got %+v", fn)
	}
}

func TestSignatureKeepsOptionalReturns(t *testing.T) {
	fns, err := providerFile("vela/x", []byte(`#Get: {
	#do: "get"
	$params: name: string
	$returns?: {
		result: {
			value: string
		} | {
			error: string
		}
	}
}
`), false)
	if err != nil || len(fns) != 1 {
		t.Fatal(fns, err)
	}
	fn := fns[0]
	if got := signature(fn.Name, fn.Flat, fn.ReturnsOptional, fn.Params, fn.Returns); !strings.Contains(got, "$returns?: {") {
		t.Errorf("signature drops the ?:\n%s", got)
	}
	for _, alt := range results(fn.Returns)[0].Alternatives {
		if !alt[0].Optional {
			t.Errorf("a result in an alternative shows as required: %+v", alt[0])
		}
	}
}

func TestProviderFileFlatComposite(t *testing.T) {
	fns, err := providerFile("vela/op", []byte(`#DeployCloudResource: {
	env:       string
	namespace: *"default" | string
	retries:   *3 | uint
	env_:      env
	prepare: #Prepare & {inputs: env: env_}
	deploy: #Steps & {
		apply: #Apply & {value: prepare.outputs}
	}
}
#ShareCloudResource: {
	#do: "steps"
	env:   string
	env_:  env
	share: #Apply & {value: env_}
}
#Apply: {
	#do: "apply"
	value: {...}
}
`), true)
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range [][]string{{"env", "namespace", "retries"}, {"env"}} {
		var names []string
		for _, f := range fns[i].Params {
			names = append(names, f.Name)
		}
		if !reflect.DeepEqual(names, want) {
			t.Errorf("%s: a composite's parameters are its inputs, not its steps: got %v, want %v", fns[i].Name, names, want)
		}
	}
}
