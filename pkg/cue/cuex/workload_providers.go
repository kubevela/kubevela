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
	"strings"

	"cuelang.org/go/cue"
	cuexruntime "github.com/kubevela/pkg/cue/cuex/runtime"
	"github.com/kubevela/pkg/util/runtime"

	"github.com/oam-dev/kubevela/pkg/cue/cuex/providers/kuberead"
	"github.com/oam-dev/kubevela/pkg/legacy"
	"github.com/oam-dev/kubevela/pkg/oam/renderscope"
)

// FlagWorkloadReadProviders is --legacy-workload-read-providers, without the
// legacy- prefix.
const FlagWorkloadReadProviders = "workload-read-providers"

// LegacyWorkloadReadProviders is --legacy-workload-read-providers: whether
// component, trait and policy templates may still call vela/kube #Get and
// #List. It defaults to audit on this release line, so existing definitions
// keep working and each use is reported.
var LegacyWorkloadReadProviders = legacy.Audit

// WorkloadReadProvidersHelp is the flag's help after the uniform legacy text,
// and what the documentation says about it.
const WorkloadReadProvidersHelp = "Calling providers such as vela/kube from component, trait or policy templates is not " +
	"recommended and has never been documented. This flag is a temporary way to keep existing definitions working " +
	"while that use is removed. Workload-safe functionality for these templates will be added in a future release."

// gatedRead keeps a read provider's schema and refuses each call unless
// --legacy-workload-read-providers allows it. pkg and fn name the call in
// the refusal, as a template writes it. The detail names the definition and
// the Application namespace the render scope records, so the audit log says
// which definition relies on the flag and is throttled per definition.
func gatedRead(pkg, fn string, call cuexruntime.ProviderFn) cuexruntime.ProviderFn {
	return cuexruntime.NativeProviderFn(func(ctx context.Context, v cue.Value) (cue.Value, error) {
		detail := fmt.Sprintf("%s.%s is not available in component, trait or policy templates", pkg, fn)
		if s, ok := renderscope.From(ctx); ok {
			if by := renderedBy(s); by != "" {
				detail += " (" + by + ")"
			}
		}
		if err := LegacyWorkloadReadProviders.Check(ctx, nil, nil, FlagWorkloadReadProviders, detail); err != nil {
			return v, fmt.Errorf("%w; use a workflow step to read or write the cluster", err)
		}
		return call.Call(ctx, v)
	})
}

// renderedBy names the definition and Application namespace s records.
func renderedBy(s renderscope.Scope) string {
	var parts []string
	if d := s.Definition; d.Name != "" {
		def := d.Name
		if d.Kind != "" {
			def = d.Kind + " " + def
		}
		if d.Namespace != "" {
			def += " in namespace " + d.Namespace
		}
		parts = append(parts, def)
	}
	if s.AppNamespace != "" {
		parts = append(parts, "Application namespace "+s.AppNamespace)
	}
	return strings.Join(parts, ", ")
}

// workloadKubePackage is vela/kube for component, trait and policy
// templates: the #Get and #List schema, gated, and no #Apply or #Patch. A
// template that writes is refused when its definition is applied.
var workloadKubePackage = runtime.Must(cuexruntime.NewInternalPackage(kuberead.ProviderName, strings.Join(kuberead.Package.GetTemplates(), "\n"),
	map[string]cuexruntime.ProviderFn{
		"get":  gatedRead("kube", "#Get", kuberead.Package.GetProviderFn("get")),
		"list": gatedRead("kube", "#List", kuberead.Package.GetProviderFn("list")),
	}))
