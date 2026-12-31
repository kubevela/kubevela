/*
Copyright 2022 The KubeVela Authors.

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

package providers

import (
	"context"

	"github.com/kubevela/pkg/cue/cuex"
	cuexruntime "github.com/kubevela/pkg/cue/cuex/runtime"
	"github.com/kubevela/pkg/util/runtime"
	"github.com/kubevela/pkg/util/singleton"
	"k8s.io/klog/v2"

	"github.com/kubevela/workflow/pkg/providers/builtin"
	"github.com/kubevela/workflow/pkg/providers/email"
	"github.com/kubevela/workflow/pkg/providers/http"
	"github.com/kubevela/workflow/pkg/providers/kube"
	"github.com/kubevela/workflow/pkg/providers/metrics"
	"github.com/kubevela/workflow/pkg/providers/time"
	"github.com/kubevela/workflow/pkg/providers/util"

	addonprovider "github.com/oam-dev/kubevela/pkg/cue/cuex/providers/addon"
	applicationprovider "github.com/oam-dev/kubevela/pkg/cue/cuex/providers/application"
	clusterprovider "github.com/oam-dev/kubevela/pkg/cue/cuex/providers/cluster"
	"github.com/oam-dev/kubevela/pkg/cue/cuex/providers/configread"
	crateprovider "github.com/oam-dev/kubevela/pkg/cue/cuex/providers/crate"
	platformprovider "github.com/oam-dev/kubevela/pkg/cue/cuex/providers/platform"
	velaregistry "github.com/oam-dev/kubevela/pkg/cue/cuex/providers/registry"
	velaconfig "github.com/oam-dev/kubevela/pkg/cue/cuex/providers/velaconfig"
	"github.com/oam-dev/kubevela/pkg/cue/externalpackages"
	"github.com/oam-dev/kubevela/pkg/utils/kubeconfig"
	"github.com/oam-dev/kubevela/pkg/workflow/providers/config"
	"github.com/oam-dev/kubevela/pkg/workflow/providers/helm"
	"github.com/oam-dev/kubevela/pkg/workflow/providers/legacy"
	legacyquery "github.com/oam-dev/kubevela/pkg/workflow/providers/legacy/query"
	"github.com/oam-dev/kubevela/pkg/workflow/providers/multicluster"
	"github.com/oam-dev/kubevela/pkg/workflow/providers/oam"
	"github.com/oam-dev/kubevela/pkg/workflow/providers/query"
	"github.com/oam-dev/kubevela/pkg/workflow/providers/terraform"
)

const (
	// LegacyProviderName is the name of legacy provider
	LegacyProviderName = "op"
	// QLProviderName is the name of ql provider
	QLProviderName = "ql"
)

// WorkflowPackages are the packages a workflow step template can import.
func WorkflowPackages() []cuexruntime.Package {
	return []cuexruntime.Package{
		// legacy packages
		runtime.Must(cuexruntime.NewInternalPackage(LegacyProviderName, legacy.GetLegacyTemplate(), confineKube(legacy.GetLegacyProviders(), true))),
		runtime.Must(cuexruntime.NewInternalPackage(QLProviderName, legacyquery.GetTemplate(), confineQuery(legacyquery.GetProviders(), true))),

		// workflow internal packages
		runtime.Must(cuexruntime.NewInternalPackage("email", email.GetTemplate(), email.GetProviders())),
		runtime.Must(cuexruntime.NewInternalPackage("http", http.GetTemplate(), http.GetProviders())),
		// kube reads and writes are confined by the running step's definition:
		// see stepscope.go.
		runtime.Must(cuexruntime.NewInternalPackage("kube", kube.GetTemplate(), confineKube(kube.GetProviders(), false))),
		runtime.Must(cuexruntime.NewInternalPackage("metrics", metrics.GetTemplate(), metrics.GetProviders())),
		runtime.Must(cuexruntime.NewInternalPackage("time", time.GetTemplate(), time.GetProviders())),
		runtime.Must(cuexruntime.NewInternalPackage("util", util.GetTemplate(), util.GetProviders())),
		runtime.Must(cuexruntime.NewInternalPackage("builtin", builtin.GetTemplate(), builtin.GetProviders())),

		// kubevela internal packages
		runtime.Must(cuexruntime.NewInternalPackage("multicluster", multicluster.GetTemplate(), multicluster.GetProviders())),
		runtime.Must(cuexruntime.NewInternalPackage("config", config.GetTemplate(), withReads(config.GetProviders(), asStep(configread.GetProviders())))),
		runtime.Must(cuexruntime.NewInternalPackage("helm", helm.GetTemplate(), helm.GetProviders())),
		runtime.Must(cuexruntime.NewInternalPackage("oam", oam.GetTemplate(), oam.GetProviders())),
		runtime.Must(cuexruntime.NewInternalPackage("query", query.GetTemplate(), confineQuery(query.GetProviders(), false))),
		runtime.Must(cuexruntime.NewInternalPackage("terraform", terraform.GetTemplate(), terraform.GetProviders())),

		// Component provider packages, so definitions importing "vela/addon" and
		// "vela/crate" can be compiled for OpenAPI schema generation and
		// definition validation. Reuse the package each provider already exports
		// rather than rebuilding it here: the name would otherwise be spelled in
		// two places and the provider's own ProviderName in a third.
		addonprovider.Package,
		crateprovider.Package,
		// SourceDefinitions compile against this compiler too - vela def render,
		// the SDK generator and dry-run all reach it - so the packages a source
		// may import belong here as well as in WorkloadCompiler.
		velaregistry.Package,
		velaconfig.Package,
		runtime.Must(cuexruntime.NewInternalPackage(applicationprovider.ProviderName, applicationprovider.GetTemplate(), asStep(applicationprovider.GetProviders()))),
		runtime.Must(cuexruntime.NewInternalPackage(clusterprovider.ProviderName, clusterprovider.GetTemplate(), asStep(clusterprovider.GetProviders()))),
		runtime.Must(cuexruntime.NewInternalPackage(platformprovider.ProviderName, platformprovider.GetTemplate(), asStep(platformprovider.GetProviders()))),
	}
}

// withReads returns a step package's functions with the reads it shares with
// other definitions.
func withReads(own, reads map[string]cuexruntime.ProviderFn) map[string]cuexruntime.ProviderFn {
	for do, fn := range reads {
		own[do] = fn
	}
	return own
}

// compiler is the workflow default compiler
var compiler = singleton.NewSingletonE[*cuex.Compiler](func() (*cuex.Compiler, error) {
	return cuex.NewCompilerWithInternalPackages(WorkflowPackages()...), nil
})

// DefaultCompiler compiler for cuex to compile
var DefaultCompiler = singleton.NewSingleton[*cuex.Compiler](func() *cuex.Compiler {
	c := compiler.Get()
	externalpackages.GuardProviderClient()
	// Both calls below reach the shared client singletons, which resolve their
	// REST config through config.GetConfigOrDie. Without a kubeconfig that
	// exits the process rather than returning an error, so the error handling
	// here would never run. Checking first keeps it reachable, and keeps
	// cluster-free callers (vela def render, unit tests, make manifests) alive
	// with external packages simply absent.
	if cuex.EnableExternalPackageForDefaultCompiler || cuex.EnableExternalPackageWatchForDefaultCompiler {
		if err := kubeconfig.CheckFor("external CUE packages for the cuex default compiler"); err != nil {
			return c
		}
	}
	if cuex.EnableExternalPackageForDefaultCompiler {
		if err := externalpackages.Load(context.Background(), c, nil); err != nil {
			klog.Errorf("failed to load external packages for cuex default compiler: %v", err.Error())
		}
	}
	if cuex.EnableExternalPackageWatchForDefaultCompiler {
		// Created here, not in the goroutine, so a caller that closes StopCh
		// on reload never misses it.
		if c.StopCh == nil {
			c.StopCh = make(chan struct{})
		}
		go externalpackages.Listen(c, nil, c.StopCh)
	}
	return c
})
