/*
Copyright 2023 The KubeVela Authors.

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
	"sync"

	"github.com/kubevela/pkg/cue/cuex"
	"github.com/kubevela/pkg/cue/cuex/providers/base64"
	cueext "github.com/kubevela/pkg/cue/cuex/providers/cue"
	cuexutil "github.com/kubevela/pkg/cue/cuex/providers/util"
	cuexruntime "github.com/kubevela/pkg/cue/cuex/runtime"
	"github.com/kubevela/pkg/util/singleton"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/client-go/dynamic"
	"k8s.io/klog/v2"

	"github.com/oam-dev/kubevela/pkg/cue/cuex/providers/addon"
	"github.com/oam-dev/kubevela/pkg/cue/cuex/providers/application"
	"github.com/oam-dev/kubevela/pkg/cue/cuex/providers/cluster"
	"github.com/oam-dev/kubevela/pkg/cue/cuex/providers/config"
	"github.com/oam-dev/kubevela/pkg/cue/cuex/providers/configread"
	"github.com/oam-dev/kubevela/pkg/cue/cuex/providers/crate"
	"github.com/oam-dev/kubevela/pkg/cue/cuex/providers/guardedhttp"
	"github.com/oam-dev/kubevela/pkg/cue/cuex/providers/helm"
	"github.com/oam-dev/kubevela/pkg/cue/cuex/providers/kuberead"
	"github.com/oam-dev/kubevela/pkg/cue/cuex/providers/platform"
	"github.com/oam-dev/kubevela/pkg/cue/cuex/providers/registry"
	"github.com/oam-dev/kubevela/pkg/cue/cuex/providers/velaconfig"
	"github.com/oam-dev/kubevela/pkg/cue/externalpackages"
	"github.com/oam-dev/kubevela/pkg/utils/kubeconfig"
)

// ConfigCompiler ...
var ConfigCompiler = singleton.NewSingleton[*cuex.Compiler](func() *cuex.Compiler {
	compiler := cuex.NewCompilerWithInternalPackages(
		config.Package,
	)
	return compiler
})

// SourcePackages are the CueX packages a SourceDefinition may import.
//
// A source is a cached, shared read: one resolution serves every Application
// with the same key, and the value outlives the render in a Config. So the set
// is what fetches, not what acts.
//
// helm and addon are excluded for that reason rather than for tidiness.
// helm.#Render calls installOrUpgradeChart outside dry-run, and the render path
// sets no dry-run, so a source importing vela/helm would install a real release
// on every cache miss. vela/config's registry checks and
// its writes are left out too; configread.Package is its reads.
//
// Adding one here widens what every SourceDefinition on the cluster can do.
// TestSourceCompilerPackageSetIsDeliberate fails when this drifts from
// WorkloadCompiler, so the choice has to be made rather than inherited.
func SourcePackages() []cuexruntime.Package {
	return []cuexruntime.Package{
		// vela/kube with #Apply and #Patch removed. The package set alone is not
		// enough: kube carries reads and writes under one name, so a source could
		// otherwise apply arbitrary resources on every cache miss.
		kuberead.Package,
		// GET, HEAD and POST only.
		guardedhttp.SourcePackage,
		base64.Package,
		registry.Package,
		velaconfig.Package,
		configread.Package,
		application.Package,
		cluster.Package,
		platform.Package,
		cueext.Package,
	}
}

func sourceCompilerPackageNames() []string {
	names := make([]string, 0, len(SourcePackages()))
	for _, p := range SourcePackages() {
		names = append(names, p.GetName())
	}
	return names
}

// SourceCompiler is the compiler a SourceDefinition's template is resolved with.
var SourceCompiler = singleton.NewSingleton[*cuex.Compiler](func() *cuex.Compiler {
	compiler := cuex.NewCompilerWithInternalPackages(SourcePackages()...)
	externalpackages.GuardProviderClient()
	// Guarded for the same reason as WorkloadCompiler below.
	if cuex.EnableExternalPackageForDefaultCompiler {
		if err := kubeconfig.CheckFor("external CUE packages for the source compiler"); err != nil {
			return compiler
		}
		if err := externalpackages.Load(context.Background(), compiler, nil); err != nil {
			klog.Errorf("failed to load external packages for source compiler: %v", err.Error())
		}
	}
	return compiler
})

// ConditionPackages are the packages a crate's enabled condition can import:
// vela/kube without #Apply and #Patch, since deciding what to install must not
// change the cluster.
func ConditionPackages() []cuexruntime.Package {
	return []cuexruntime.Package{kuberead.Package}
}

// ConditionCompiler is the compiler crate enabled conditions are evaluated
// with. It loads no external packages.
var ConditionCompiler = singleton.NewSingleton[*cuex.Compiler](func() *cuex.Compiler {
	return cuex.NewCompilerWithInternalPackages(ConditionPackages()...)
})

// WorkloadPackages are the packages a component, trait or policy template
// can import.
//
// A render can run many times per reconcile, in admission, in dry-run and in
// vela mcp, so these templates get only what was built for them (helm, addon,
// crate) and pure computation (base64, cue, util). vela/kube and
// vela/velaconfig keep their read schemas so existing templates compile, and
// refuse every call unless vela-core runs with
// --legacy-workload-read-providers (workload_providers.go); vela/kube has no
// #Apply or #Patch, and vela/http, vela/config and vela/registry are absent:
// writes belong in workflow steps, and a template that needs the network
// should get the data from a source.
//
// TestWorkloadCompilerPackageSetIsDeliberate pins this list.
func WorkloadPackages() []cuexruntime.Package {
	return []cuexruntime.Package{
		helm.Package,
		addon.Package,
		crate.Package,
		base64.Package,
		cueext.Package,
		cuexutil.Package,
		workloadKubePackage,
		workloadVelaConfigPackage,
	}
}

// WorkloadCompiler is the compiler for workload/component definitions
var WorkloadCompiler = singleton.NewSingleton[*cuex.Compiler](func() *cuex.Compiler {
	compiler := cuex.NewCompilerWithInternalPackages(WorkloadPackages()...)
	loadExternalPackages(compiler, "workload compiler", nil)
	return compiler
})

// loadExternalPackages loads the Packages in the system definition namespace,
// or in every namespace under --legacy-namespaced-packages, into compiler,
// and keeps them current when the watch is enabled, as the
// upstream default compiler does. what names the compiler in logs. dyn is
// the client the Packages are listed with; nil is the process's.
func loadExternalPackages(compiler *cuex.Compiler, what string, dyn dynamic.Interface) {
	externalpackages.GuardProviderClient()
	// See the note in pkg/workflow/providers/compiler.go: LoadExternalPackages
	// and ListenExternalPackages reach config.GetConfigOrDie, which exits the
	// process instead of returning an error when no kubeconfig exists. A
	// client passed in needs no kubeconfig.
	if dyn == nil && (cuex.EnableExternalPackageForDefaultCompiler || cuex.EnableExternalPackageWatchForDefaultCompiler) {
		if err := kubeconfig.CheckFor("external CUE packages for the " + what); err != nil {
			return
		}
	}
	if cuex.EnableExternalPackageForDefaultCompiler {
		if err := externalpackages.Load(context.Background(), compiler, dyn); err != nil {
			klog.Errorf("failed to load external packages for %s: %v", what, err.Error())
		}
	}
	if cuex.EnableExternalPackageWatchForDefaultCompiler {
		// Created here, not in the goroutine, so a caller that closes StopCh
		// on reload never misses it.
		if compiler.StopCh == nil {
			compiler.StopCh = make(chan struct{})
		}
		go externalpackages.Listen(compiler, dyn, compiler.StopCh)
	}
}

// DefaultPackages are the packages of the upstream cuex.DefaultCompiler, with
// vela/http replaced by the guarded variant.
func DefaultPackages() []cuexruntime.Package {
	return []cuexruntime.Package{
		base64.Package,
		guardedhttp.Package,
		kuberead.DefaultPackage,
		cueext.Package,
		cuexutil.Package,
	}
}

// GuardDefaultCompiler replaces the upstream cuex.DefaultCompiler, which policy
// rendering, CUE conversion and the webhook use, with one built from
// DefaultPackages, so a vela/http call there goes through the outbound HTTP
// guard too. It loads external packages the way the upstream compiler does.
// It runs once; later calls do nothing, so a repeated configuration sync
// does not start a second external-package watcher.
func GuardDefaultCompiler() {
	guardDefaultCompilerOnce.Do(guardDefaultCompiler)
}

var guardDefaultCompilerOnce sync.Once

// guardDefaultCompiler builds and installs the guarded default compiler.
func guardDefaultCompiler() {
	compiler := cuex.NewCompilerWithInternalPackages(DefaultPackages()...)
	externalpackages.GuardProviderClient()
	if cuex.EnableExternalPackageForDefaultCompiler || cuex.EnableExternalPackageWatchForDefaultCompiler {
		if err := kubeconfig.CheckFor("external CUE packages for the default compiler"); err != nil {
			cuex.DefaultCompiler.Set(compiler)
			return
		}
	}
	if cuex.EnableExternalPackageForDefaultCompiler {
		if err := externalpackages.Load(context.Background(), compiler, nil); err != nil && !kerrors.IsNotFound(err) {
			klog.Errorf("failed to load external packages for cuex default compiler: %s", err.Error())
		}
	}
	if cuex.EnableExternalPackageWatchForDefaultCompiler {
		// Created here, not in the goroutine, so a caller that closes StopCh
		// on reload never misses it.
		if compiler.StopCh == nil {
			compiler.StopCh = make(chan struct{})
		}
		go externalpackages.Listen(compiler, nil, compiler.StopCh)
	}
	cuex.DefaultCompiler.Set(compiler)
}
