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

// Workflow steps import what compiler.go registers, by the name it gives each, or a package's own Package.
func TestStepRegistrations(t *testing.T) {
	src := []byte(`package providers

import (
	"github.com/kubevela/workflow/pkg/providers/kube"
	"github.com/kubevela/workflow/pkg/providers/legacy"
	"github.com/oam-dev/kubevela/pkg/cue/cuex/providers/addon"
	"github.com/oam-dev/kubevela/pkg/workflow/providers/oam"
)

const LegacyProviderName = "op"

func packages() []cuexruntime.Package {
	return []cuexruntime.Package{
		runtime.Must(cuexruntime.NewInternalPackage(LegacyProviderName, legacy.GetLegacyTemplate(), legacy.GetLegacyProviders())),
		runtime.Must(cuexruntime.NewInternalPackage("kube", kube.GetTemplate(), kube.GetProviders())),
		runtime.Must(cuexruntime.NewInternalPackage("oam", oam.GetTemplate(), oam.GetProviders())),
		addon.Package,
	}
}
`)
	got, err := stepRegistrations(src)
	if err != nil {
		t.Fatal(err)
	}
	want := []registration{
		{Name: "op", ImportPath: "github.com/kubevela/workflow/pkg/providers/legacy"},
		{Name: "kube", ImportPath: "github.com/kubevela/workflow/pkg/providers/kube"},
		{Name: "oam", ImportPath: "github.com/oam-dev/kubevela/pkg/workflow/providers/oam"},
		{ImportPath: "github.com/oam-dev/kubevela/pkg/cue/cuex/providers/addon"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v\nwant %+v", got, want)
	}
}

// Templates import what WorkloadCompiler is built with, listed inline or by a function it calls; other compilers in
// the file don't count.
func TestTemplateRegistrations(t *testing.T) {
	src := []byte(`package cuex

import (
	"github.com/kubevela/pkg/cue/cuex/providers/kube"
	"github.com/oam-dev/kubevela/pkg/cue/cuex/providers/config"
	"github.com/oam-dev/kubevela/pkg/cue/cuex/providers/helm"
	"github.com/oam-dev/kubevela/pkg/cue/cuex/providers/registry"
)

var SourceCompiler = singleton.NewSingleton(func() *cuex.Compiler {
	return cuex.NewCompilerWithInternalPackages(registry.Package)
})

func WorkloadPackages() []cuexruntime.Package {
	return []cuexruntime.Package{config.Package, kube.Package}
}

var WorkloadCompiler = singleton.NewSingleton(func() *cuex.Compiler {
	compiler := cuex.NewCompilerWithInternalPackages(append(WorkloadPackages(), helm.Package)...)
	return compiler
})
`)
	got, err := compilerRegistrations(src, "WorkloadCompiler")
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, r := range got {
		paths = append(paths, r.ImportPath)
	}
	want := []string{
		"github.com/oam-dev/kubevela/pkg/cue/cuex/providers/config",
		"github.com/kubevela/pkg/cue/cuex/providers/kube",
		"github.com/oam-dev/kubevela/pkg/cue/cuex/providers/helm",
	}
	if !reflect.DeepEqual(paths, want) {
		t.Errorf("got %v, want %v", paths, want)
	}
}

func TestProviderName(t *testing.T) {
	src := [][]byte{[]byte("package kuberead\n\n// ProviderName is imported as vela/kube.\nconst ProviderName = \"kube\"\n")}
	if got := providerName(src); got != "kube" {
		t.Errorf("got %q", got)
	}
}

func TestWrappedPackage(t *testing.T) {
	src := [][]byte{[]byte(`package guardedhttp

import (
	"strings"

	kvhttp "github.com/kubevela/pkg/cue/cuex/providers/http"
	cuexruntime "github.com/kubevela/pkg/cue/cuex/runtime"
	"github.com/kubevela/pkg/util/runtime"
)

// Package is vela/http with a guarded "do".
var Package = runtime.Must(cuexruntime.NewInternalPackage(kvhttp.ProviderName,
	strings.Join(kvhttp.Package.GetTemplates(), "\n"), nil))
`)}
	if got := wrappedPackage(src); got != "github.com/kubevela/pkg/cue/cuex/providers/http" {
		t.Errorf("got %q", got)
	}
	own := [][]byte{[]byte("package kube\n\nconst ProviderName = \"kube\"\n")}
	if got := wrappedPackage(own); got != "" {
		t.Errorf("a package with its own template: got %q", got)
	}
}

func TestExtendedPackage(t *testing.T) {
	src := func(body string) [][]byte {
		return [][]byte{[]byte("package application\nimport reads \"github.com/oam-dev/kubevela/pkg/cue/cuex/providers/application\"\n" + body)}
	}
	if got := extendedPackage(src("func GetTemplate() string { return reads.GetTemplate() + actions }")); got != "github.com/oam-dev/kubevela/pkg/cue/cuex/providers/application" {
		t.Errorf("a template added to another's: got %q", got)
	}
	if got := extendedPackage(src("func GetTemplate() string { return reads.Template }")); got != "github.com/oam-dev/kubevela/pkg/cue/cuex/providers/application" {
		t.Errorf("another's template: got %q", got)
	}
	if got := extendedPackage(src("func GetTemplate() string { return actions }\nfunc other() { reads.GetTemplate() }")); got != "" {
		t.Errorf("a template of its own: got %q", got)
	}
}
