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

	"cuelang.org/go/cue"
	"github.com/kubevela/pkg/cue/cuex"
	"github.com/kubevela/pkg/cue/cuex/providers/base64"
	cueext "github.com/kubevela/pkg/cue/cuex/providers/cue"
	cuexutil "github.com/kubevela/pkg/cue/cuex/providers/util"
	cuexruntime "github.com/kubevela/pkg/cue/cuex/runtime"
	"github.com/kubevela/pkg/util/singleton"
)

// sandboxKey marks a render whose templates or parameters are not trusted.
type sandboxKey struct{}

// WithSandbox marks ctx so every render under it compiles with a sandboxed
// compiler: provider functions that write, read the cluster, read
// credentials or reach the network fail instead of running.
//
// A plan render started from untrusted input needs this. vela mcp renders
// documents and definitions a model supplies, and a definition template is
// code: under the ordinary compilers it can call kube.#Apply or vela/http
// with the server's credentials, and a source binding or a helm chart can
// name a host to send them to.
func WithSandbox(ctx context.Context) context.Context {
	return context.WithValue(ctx, sandboxKey{}, true)
}

// Sandboxed reports whether ctx asks for a sandboxed render.
func Sandboxed(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	v, _ := ctx.Value(sandboxKey{}).(bool)
	return v
}

// pureProviders are the packages whose functions only compute: no I/O, no
// cluster, no credentials. A sandboxed compiler keeps these and denies the
// rest. Adding one here lets untrusted templates run it.
var pureProviders = map[string]bool{
	base64.Package.GetName():   true,
	cueext.Package.GetName():   true,
	cuexutil.Package.GetName(): true,
}

// deniedPackage keeps a package's CUE schema, so templates importing it
// still compile, and refuses every one of its functions when called.
type deniedPackage struct {
	cuexruntime.Package
}

// SandboxDenied is the phrase every refusal carries, so a caller can tell a
// sandbox refusal from a broken template.
const SandboxDenied = "not available in a sandboxed render"

func (p deniedPackage) GetProviderFn(do string) cuexruntime.ProviderFn {
	name := p.GetName()
	return cuexruntime.NativeProviderFn(func(_ context.Context, v cue.Value) (cue.Value, error) {
		return v, fmt.Errorf("provider %s function %q is %s: it can write, read the cluster or reach the network", name, do, SandboxDenied)
	})
}

// sandboxed returns pkgs with every impure package's functions denied.
func sandboxed(pkgs []cuexruntime.Package) []cuexruntime.Package {
	out := make([]cuexruntime.Package, 0, len(pkgs))
	for _, p := range pkgs {
		if pureProviders[p.GetName()] {
			out = append(out, p)
			continue
		}
		out = append(out, deniedPackage{Package: p})
	}
	return out
}

// The sandboxed twins of WorkloadCompiler, SourceCompiler and the default
// compiler. They load no external packages: an external package is an HTTP
// call to a server the platform runs.
var (
	sandboxWorkloadCompiler = singleton.NewSingleton[*cuex.Compiler](func() *cuex.Compiler {
		return cuex.NewCompilerWithInternalPackages(sandboxed(WorkloadPackages())...)
	})
	sandboxSourceCompiler = singleton.NewSingleton[*cuex.Compiler](func() *cuex.Compiler {
		return cuex.NewCompilerWithInternalPackages(sandboxed(SourcePackages())...)
	})
	sandboxDefaultCompiler = singleton.NewSingleton[*cuex.Compiler](func() *cuex.Compiler {
		return cuex.NewCompilerWithInternalPackages(sandboxed(DefaultPackages())...)
	})
)

// WorkloadCompilerFor returns the compiler a component, trait or policy
// template renders with under ctx.
func WorkloadCompilerFor(ctx context.Context) *cuex.Compiler {
	if Sandboxed(ctx) {
		return sandboxWorkloadCompiler.Get()
	}
	return WorkloadCompiler.Get()
}

// SourceCompilerFor returns the compiler a SourceDefinition template
// resolves with under ctx.
func SourceCompilerFor(ctx context.Context) *cuex.Compiler {
	if Sandboxed(ctx) {
		return sandboxSourceCompiler.Get()
	}
	return SourceCompiler.Get()
}

// DefaultCompilerFor returns the default compiler under ctx.
func DefaultCompilerFor(ctx context.Context) *cuex.Compiler {
	if Sandboxed(ctx) {
		return sandboxDefaultCompiler.Get()
	}
	return cuex.DefaultCompiler.Get()
}
