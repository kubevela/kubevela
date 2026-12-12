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
	"k8s.io/klog/v2"

	"github.com/oam-dev/kubevela/pkg/cue/cuex/providers/config"
	"github.com/oam-dev/kubevela/pkg/cue/cuex/providers/guardedhttp"
	"github.com/oam-dev/kubevela/pkg/cue/cuex/providers/helm"
	"github.com/oam-dev/kubevela/pkg/cue/cuex/providers/kuberead"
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

// WorkloadPackages are the packages a component, trait or default-scope
// policy template can import.
//
// A render can run many times per reconcile, in admission and in dry-run,
// so these templates get only what was built for them (helm) and pure
// computation (base64, cue, util). vela/kube keeps its read schema so
// existing templates compile, and its calls run only while vela-core runs
// with --legacy-workload-read-providers=audit or on (the default on this
// release line is audit; workload_providers.go). vela/kube has no #Apply or
// #Patch, and vela/http and vela/config are absent: writes belong in
// workflow steps.
//
// TestWorkloadCompilerPackageSetIsDeliberate pins this list.
func WorkloadPackages() []cuexruntime.Package {
	return []cuexruntime.Package{
		helm.Package,
		base64.Package,
		cueext.Package,
		cuexutil.Package,
		workloadKubePackage,
	}
}

// WorkloadCompiler is the compiler for workload/component definitions
var WorkloadCompiler = singleton.NewSingleton[*cuex.Compiler](func() *cuex.Compiler {
	compiler := cuex.NewCompilerWithInternalPackages(WorkloadPackages()...)
	loadExternalPackages(compiler, "workload compiler")
	return compiler
})

// loadExternalPackages loads the Packages in the system definition namespace,
// or in every namespace under --legacy-namespaced-packages, into compiler,
// and keeps them current when the watch is enabled. what names the compiler
// in logs.
func loadExternalPackages(compiler *cuex.Compiler, what string) {
	externalpackages.GuardProviderClient()
	// See the note in pkg/workflow/providers/compiler.go: LoadExternalPackages
	// and ListenExternalPackages reach config.GetConfigOrDie, which exits the
	// process instead of returning an error when no kubeconfig exists.
	if cuex.EnableExternalPackageForDefaultCompiler || cuex.EnableExternalPackageWatchForDefaultCompiler {
		if err := kubeconfig.CheckFor("external CUE packages for the " + what); err != nil {
			return
		}
	}
	if cuex.EnableExternalPackageForDefaultCompiler {
		// A cluster without the Package API has none to load.
		if err := externalpackages.Load(context.Background(), compiler, nil); err != nil && !kerrors.IsNotFound(err) {
			klog.Errorf("failed to load external packages for %s: %v", what, err.Error())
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
}

// DefaultPackages are the packages of the upstream cuex.DefaultCompiler, with
// vela/http replaced by the guarded variant.
func DefaultPackages() []cuexruntime.Package {
	return []cuexruntime.Package{
		base64.Package,
		guardedhttp.Package,
		// #Get and #List confined whenever a render scope is recorded.
		kuberead.DefaultPackage,
		cueext.Package,
		cuexutil.Package,
	}
}

// GuardDefaultCompiler replaces the upstream cuex.DefaultCompiler with one built
// from DefaultPackages, so a vela/http call in a template rendered by it goes
// through the outbound HTTP guard. It loads external packages the way the
// upstream compiler does. Call it once at startup.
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
