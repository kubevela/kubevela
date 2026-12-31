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
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"cuelang.org/go/cue/parser"

	"github.com/kubevela/pkg/cue/cuex"
	"github.com/kubevela/pkg/cue/cuex/providers/kube"
	cuexruntime "github.com/kubevela/pkg/cue/cuex/runtime"
	"github.com/kubevela/pkg/util/runtime"
	"github.com/kubevela/pkg/util/singleton"
	"k8s.io/client-go/dynamic"

	"github.com/oam-dev/kubevela/pkg/cue/cuex/providers/configread"
	"github.com/oam-dev/kubevela/pkg/cue/cuex/providers/guardedhttp"
	"github.com/oam-dev/kubevela/pkg/cue/cuex/providers/helm"
	"github.com/oam-dev/kubevela/pkg/cue/cuex/providers/kuberead"
	"github.com/oam-dev/kubevela/pkg/cue/cuex/providers/velaconfig"
	"github.com/oam-dev/kubevela/pkg/legacy"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/oam/renderscope"
)

// platformKubeReads is vela/kube with #Get and #List and no writes, not
// confined to the Application's namespace: an Application-scoped policy
// installed in the system definition namespace reads what the platform
// needs, such as the Application's Namespace or a ConfigMap in vela-system.
// A read that names a managed cluster goes to that cluster through
// cluster-gateway (kuberead.GetOnCluster), not to the hub.
var platformKubeReads = runtime.Must(cuexruntime.NewInternalPackage(kuberead.ProviderName, strings.Join(kuberead.Package.GetTemplates(), "\n"),
	map[string]cuexruntime.ProviderFn{
		"get":  cuexruntime.GenericProviderFn[kube.ResourceParams, kube.ResourceReturns](kuberead.GetOnCluster),
		"list": cuexruntime.GenericProviderFn[kube.ListParams, kube.ListReturns](kuberead.ListOnCluster),
	}))

// PlatformPolicyPackages are what an Application-scoped or global
// PolicyDefinition installed in the system definition namespace compiles
// with: the workload packages, plus cluster reads, Config reads and the
// guarded vela/http. These policies are platform code that enriches every
// Application they cover, which is what they were documented to do. They do
// not get kube writes, and vela/helm only while --legacy-platform-policy-helm
// allows it (CheckPlatformPolicyHelm). The same policies installed in any
// other namespace compile with TenantPolicyPackages.
//
// TestPlatformPolicyPackageSetIsDeliberate pins this list.
func PlatformPolicyPackages() []cuexruntime.Package {
	var out []cuexruntime.Package
	for _, p := range WorkloadPackages() {
		switch p.GetName() {
		case kuberead.ProviderName, velaconfig.ProviderName:
			continue
		}
		out = append(out, p)
	}
	return append(out, platformKubeReads, velaconfig.Package, configread.Package, guardedhttp.Package)
}

// PlatformPolicyCompiler compiles Application-scoped policies installed in
// the system definition namespace. Like WorkloadCompiler, it loads the
// Packages in the system definition namespace: these policies are platform
// code, as the ComponentDefinitions there are, and in 1.11 every policy
// compiled with the Packages.
var PlatformPolicyCompiler = singleton.NewSingleton[*cuex.Compiler](func() *cuex.Compiler {
	return newPlatformPolicyCompiler(nil)
})

// newPlatformPolicyCompiler builds PlatformPolicyCompiler, listing Packages
// with dyn (nil is the process's client).
func newPlatformPolicyCompiler(dyn dynamic.Interface) *cuex.Compiler {
	compiler := cuex.NewCompilerWithInternalPackages(PlatformPolicyPackages()...)
	loadExternalPackages(compiler, "platform policy compiler", dyn)
	return compiler
}

// The sandboxed twin loads no Packages, as sandboxWorkloadCompiler does: a
// Package's provider is an HTTP call to a server the platform runs.
var sandboxPlatformPolicyCompiler = singleton.NewSingleton[*cuex.Compiler](func() *cuex.Compiler {
	return cuex.NewCompilerWithInternalPackages(sandboxed(PlatformPolicyPackages())...)
})

// TenantPolicyPackages are what an Application-scoped PolicyDefinition
// installed outside the system definition namespace compiles with: the
// workload packages, with the reads of vela/config, and vela/kube #Get and
// #List and vela/velaconfig #Read callable without --legacy-workload-read-providers, since these policies
// are documented to read. The reads follow the same rule as every other
// definition's: the Application's namespace, or a namespace whose
// definition.oam.dev/readable-from annotation lists it. No vela/http, no
// writes, no vela/helm (refusedPolicyImports), and no Packages: a Package
// can carry a provider, which is a network call. CheckTenantPolicyTemplate
// says so at admission and render.
func TenantPolicyPackages() []cuexruntime.Package {
	var out []cuexruntime.Package
	for _, p := range WorkloadPackages() {
		switch p.GetName() {
		case kuberead.ProviderName, velaconfig.ProviderName, helm.ProviderName:
			continue
		}
		out = append(out, p)
	}
	return append(out, kuberead.Package, velaconfig.Package, configread.Package)
}

// refusedPolicyImports are the workload packages no Application-scoped or
// global policy may import, and why: outside the system definition
// namespace always, and in it while --legacy-platform-policy-helm is off.
var refusedPolicyImports = map[string]string{
	"vela/helm": "its #Render installs or upgrades a Helm release, and a policy renders on every reconcile with nothing to track or remove what it installs; deploy the chart with a helmchart component",
}

// CheckPolicyImports refuses an Application-scoped or global policy template
// that imports a package in refusedPolicyImports, saying why. Without it the
// template fails to compile with CUE's "builtin package ... undefined". The
// controller applies it at render, for a policy admitted before 1.12.
func CheckPolicyImports(src string) error {
	f, err := parser.ParseFile("template", src, parser.ImportsOnly)
	if err != nil {
		return nil //nolint:nilerr // compilation reports it, with its position
	}
	for _, spec := range f.Imports {
		imp, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			continue
		}
		imp, _, _ = strings.Cut(imp, ":")
		if why, ok := refusedPolicyImports[imp]; ok {
			return fmt.Errorf("an Application-scoped PolicyDefinition may not import %q: %s", imp, why)
		}
	}
	return nil
}

// TenantPolicyCompiler compiles Application-scoped policies installed
// outside the system definition namespace.
var TenantPolicyCompiler = singleton.NewSingleton[*cuex.Compiler](func() *cuex.Compiler {
	return cuex.NewCompilerWithInternalPackages(TenantPolicyPackages()...)
})

var sandboxTenantPolicyCompiler = singleton.NewSingleton[*cuex.Compiler](func() *cuex.Compiler {
	return cuex.NewCompilerWithInternalPackages(sandboxed(TenantPolicyPackages())...)
})

// ApplicationPolicyCompilerFor returns the compiler an Application-scoped
// PolicyDefinition installed in namespace renders with under ctx.
func ApplicationPolicyCompilerFor(ctx context.Context, namespace string) *cuex.Compiler {
	if renderscope.TierOf(namespace) != renderscope.TierPlatform {
		if Sandboxed(ctx) {
			return sandboxTenantPolicyCompiler.Get()
		}
		return TenantPolicyCompiler.Get()
	}
	if Sandboxed(ctx) {
		return sandboxPlatformPolicyCompiler.Get()
	}
	return PlatformPolicyCompiler.Get()
}

// CheckTenantPolicyTemplate refuses an Application-scoped policy template
// installed outside the system definition namespace that imports vela/helm
// or a CueX Package, saying why and, for a Package, where it can be used.
// Without it the template fails to compile with CUE's "builtin package ...
// undefined", which does not say why. Admission applies
// CheckTenantPolicyCalls as well.
//
// An import is a Package's when a Package loaded into the workload compiler
// (the Packages in the system definition namespace) has its path. An import
// no Package provides is left to compilation to report.
func CheckTenantPolicyTemplate(src string) error {
	if err := CheckPolicyImports(src); err != nil {
		return err
	}
	f, err := parser.ParseFile("template", src, parser.ImportsOnly)
	if err != nil {
		return nil //nolint:nilerr // compilation reports it, with its position
	}
	builtin := map[string]bool{}
	for _, p := range TenantPolicyPackages() {
		builtin[p.GetPath()] = true
	}
	externals := WorkloadCompiler.Get().Externals
	byPath := map[string]string{}
	for _, key := range externals.Keys() {
		if p, ok := externals.Get(key); ok {
			byPath[p.GetPath()] = strings.TrimPrefix(key, "external://")
		}
	}
	var problems []string
	for _, spec := range f.Imports {
		imp, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			continue
		}
		imp, _, _ = strings.Cut(imp, ":")
		if builtin[imp] {
			continue
		}
		if pkg, ok := byPath[imp]; ok {
			problems = append(problems, fmt.Sprintf("import %q is Package %s", imp, pkg))
		}
	}
	if len(problems) == 0 {
		return nil
	}
	sort.Strings(problems)
	return fmt.Errorf("an Application-scoped PolicyDefinition outside %s may not import a CueX Package (%s): Packages are offered only to policies installed in %s, since a Package can call its provider over the network; install the PolicyDefinition in %s, or move what it needs out of the Package",
		oam.SystemDefinitionNamespace, strings.Join(problems, "; "), oam.SystemDefinitionNamespace, oam.SystemDefinitionNamespace)
}

// CheckPlatformPolicyTemplate refuses what PlatformPolicyPackages does not
// offer and validation would not report: kube writes and vela/registry. vela/helm follows --legacy-platform-policy-helm
// (CheckPlatformPolicyHelm).
func CheckPlatformPolicyTemplate(ctx context.Context, src string) error {
	if err := CheckPlatformPolicyHelm(ctx, src); err != nil {
		return err
	}
	return checkTemplate(src, map[string]bool{"vela/http": true, "vela/config": true})
}

// CheckTenantPolicyCalls is CheckWorkloadTemplate for an Application-scoped
// policy outside the system definition namespace, which may read Configs with
// vela/config.
func CheckTenantPolicyCalls(src string) error {
	return checkTemplate(src, map[string]bool{"vela/config": true})
}

// FlagPlatformPolicyHelm is --legacy-platform-policy-helm: whether an
// Application-scoped or global policy installed in the system definition
// namespace may still import vela/helm.
const FlagPlatformPolicyHelm = "platform-policy-helm"

// LegacyPlatformPolicyHelm is --legacy-platform-policy-helm.
var LegacyPlatformPolicyHelm = legacy.Off

// CheckPlatformPolicyHelm refuses, under --legacy-platform-policy-helm=off, a
// platform Application-scoped or global policy template that imports a
// package in refusedPolicyImports, saying why; audit admits it and reports
// the use, on admits it silently. A policy outside the system definition
// namespace never gets vela/helm (CheckTenantPolicyTemplate).
func CheckPlatformPolicyHelm(ctx context.Context, src string) error {
	if err := CheckPolicyImports(src); err != nil {
		return LegacyPlatformPolicyHelm.Check(ctx, nil, nil, FlagPlatformPolicyHelm, err.Error())
	}
	return nil
}
