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
	"strings"

	"github.com/kubevela/pkg/cue/cuex"
	"github.com/kubevela/pkg/cue/cuex/providers/kube"
	cuexruntime "github.com/kubevela/pkg/cue/cuex/runtime"
	"github.com/kubevela/pkg/util/runtime"
	"github.com/kubevela/pkg/util/singleton"

	"github.com/oam-dev/kubevela/pkg/cue/cuex/providers/guardedhttp"
	"github.com/oam-dev/kubevela/pkg/cue/cuex/providers/kuberead"
	"github.com/oam-dev/kubevela/pkg/cue/cuex/providers/velaconfig"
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
// not get kube writes. The same policies installed in any other namespace
// compile with WorkloadPackages, like components and traits.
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
	return append(out, platformKubeReads, velaconfig.Package, guardedhttp.Package)
}

// PlatformPolicyCompiler compiles Application-scoped policies installed in
// the system definition namespace.
var PlatformPolicyCompiler = singleton.NewSingleton[*cuex.Compiler](func() *cuex.Compiler {
	return cuex.NewCompilerWithInternalPackages(PlatformPolicyPackages()...)
})

var sandboxPlatformPolicyCompiler = singleton.NewSingleton[*cuex.Compiler](func() *cuex.Compiler {
	return cuex.NewCompilerWithInternalPackages(sandboxed(PlatformPolicyPackages())...)
})

// TenantPolicyPackages are what an Application-scoped PolicyDefinition
// installed outside the system definition namespace compiles with: the
// workload packages, with vela/kube #Get and #List and vela/velaconfig #Read
// callable without --legacy-workload-read-providers, since these policies
// are documented to read. The reads follow the same rule as every other
// definition's: the Application's namespace, or a namespace whose
// definition.oam.dev/readable-from annotation lists it. No network, no
// writes.
func TenantPolicyPackages() []cuexruntime.Package {
	var out []cuexruntime.Package
	for _, p := range WorkloadPackages() {
		switch p.GetName() {
		case kuberead.ProviderName, velaconfig.ProviderName:
			continue
		}
		out = append(out, p)
	}
	return append(out, kuberead.Package, velaconfig.Package)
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

// CheckPlatformPolicyTemplate refuses what PlatformPolicyPackages does not
// offer and validation would not report: kube writes, vela/config and
// vela/registry.
func CheckPlatformPolicyTemplate(src string) error {
	return checkTemplate(src, map[string]bool{"vela/http": true})
}
