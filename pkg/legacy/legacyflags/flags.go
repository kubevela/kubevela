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

// Package legacyflags registers the --legacy-* flags that change how
// definitions render. vela-core and the vela commands that render
// (dry-run, live-diff, debug) register the same set, so a render on a
// workstation follows the rules the controller runs with.
package legacyflags

import (
	"github.com/spf13/pflag"

	velacuex "github.com/oam-dev/kubevela/pkg/cue/cuex"
	"github.com/oam-dev/kubevela/pkg/legacy"
	"github.com/oam-dev/kubevela/pkg/oam/renderscope"
)

// Defaults are each flag's default on this release line. Component and
// trait templates reading the cluster keep working here, reported, until
// the reads move into workflow steps. Each entry must equal its variable's
// initial value, so code that runs without the flags registered behaves as
// the default does (TestDefaultsMatchInitialValues).
var Defaults = map[string]legacy.Mode{
	renderscope.FlagCrossNamespaceReads:  legacy.Off,
	renderscope.FlagCrossNamespaceWrites: legacy.Off,
	velacuex.FlagWorkloadReadProviders:   legacy.Audit,
}

// AddRenderFlags adds the render --legacy-* flags to fs.
func AddRenderFlags(fs *pflag.FlagSet) {
	legacy.Register(fs, renderscope.FlagCrossNamespaceReads, &renderscope.LegacyCrossNamespaceReads, Defaults[renderscope.FlagCrossNamespaceReads],
		"Keeps kube get and list calls from definition templates and workflow steps reaching any namespace, cluster-scoped objects and other clusters.",
		"With off, a read must be in the Application's namespace, or in a namespace whose definition.oam.dev/readable-from annotation lists it; Secrets are never readable across namespaces.")
	legacy.Register(fs, renderscope.FlagCrossNamespaceWrites, &renderscope.LegacyCrossNamespaceWrites, Defaults[renderscope.FlagCrossNamespaceWrites],
		"Keeps definitions installed outside the system definition namespace writing to any namespace, to cluster-scoped objects and to other clusters, and keeps Applications outside the system definition namespace writing into it.",
		"With off, such a definition's writes must be in the Application's namespace, or in a namespace whose definition.oam.dev/writable-from annotation lists it, and never RBAC, ServiceAccount, NetworkPolicy, ResourceQuota, LimitRange or Secret objects across namespaces.",
		"Whatever definition renders an object and whatever topology or override policy places it, an Application outside the system definition namespace never writes into that namespace.",
		"Where else system definitions and the Application's topology may place objects stays governed by --allow-cross-namespace-resource.")
	legacy.Register(fs, velacuex.FlagWorkloadReadProviders, &velacuex.LegacyWorkloadReadProviders, Defaults[velacuex.FlagWorkloadReadProviders],
		"Keeps vela/kube #Get and #List callable from component, trait and policy templates; reads stay confined as --legacy-cross-namespace-reads says.",
		velacuex.WorkloadReadProvidersHelp)
}
