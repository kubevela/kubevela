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

	"github.com/oam-dev/kubevela/pkg/appfile"
	velacuex "github.com/oam-dev/kubevela/pkg/cue/cuex"
	"github.com/oam-dev/kubevela/pkg/cue/definition"
	"github.com/oam-dev/kubevela/pkg/legacy"
	"github.com/oam-dev/kubevela/pkg/oam/renderscope"
)

// Defaults are each flag's default on this release line: audit for every
// flag, so a patch upgrade keeps existing Applications and definitions working
// and reports each use of an old behaviour; off enforces the new rule.
var Defaults = map[string]legacy.Mode{
	renderscope.FlagClusterScopedReads:     legacy.Audit,
	renderscope.FlagClusterScopedWrites:    legacy.Audit,
	renderscope.FlagCrossNamespaceReads:    legacy.Audit,
	renderscope.FlagCrossNamespaceWrites:   legacy.Audit,
	velacuex.FlagWorkloadReadProviders:     legacy.Audit,
	velacuex.FlagPlatformPolicyHelm:        legacy.Audit,
	definition.FlagServiceAccountRoleVerbs: legacy.Audit,
	appfile.FlagPinnedRevisionOwner:        legacy.Audit,
}

// AddRenderFlags adds the render --legacy-* flags to fs.
func AddRenderFlags(fs *pflag.FlagSet) {
	legacy.Register(fs, renderscope.FlagClusterScopedReads, &renderscope.LegacyClusterScopedReads, Defaults[renderscope.FlagClusterScopedReads],
		"Keeps kube get and list from templates and workflow steps reaching cluster-scoped objects.",
		"With off, a read of a cluster-scoped object, or a list of a cluster-scoped kind, is refused; reading the Application's own Namespace object, or one whose definition.oam.dev/readable-from annotation lists it, is a namespaced read. --legacy-cross-namespace-reads does not lift this.")
	legacy.Register(fs, renderscope.FlagClusterScopedWrites, &renderscope.LegacyClusterScopedWrites, Defaults[renderscope.FlagClusterScopedWrites],
		"Keeps cluster-scoped writes: by definitions installed outside the system definition namespace, and by Applications outside the system definition namespace whatever definition renders the object.",
		"With off, such an Application writes a cluster-scoped kind only when its Namespace lists the kind in the app.oam.dev/allowed-cluster-scoped-types annotation (Kind.version[.group], comma separated, no wildcard), or a system definition granted it; a tenant-tier definition never does. Applications in the system definition namespace are not confined. --legacy-cross-namespace-writes does not lift this.")
	legacy.Register(fs, renderscope.FlagCrossNamespaceReads, &renderscope.LegacyCrossNamespaceReads, Defaults[renderscope.FlagCrossNamespaceReads],
		"Keeps kube get and list calls from definition templates and workflow steps reaching any namespace and other clusters. Cluster-scoped objects have their own flag, --legacy-cluster-scoped-reads.",
		"With off, a read must be in the Application's namespace, or in a namespace whose definition.oam.dev/readable-from annotation lists it; Secrets are never readable across namespaces.")
	legacy.Register(fs, renderscope.FlagCrossNamespaceWrites, &renderscope.LegacyCrossNamespaceWrites, Defaults[renderscope.FlagCrossNamespaceWrites],
		"Keeps definitions installed outside the system definition namespace writing to any namespace and to other clusters, and keeps Applications outside the system definition namespace writing into it. Cluster-scoped objects have their own flag, --legacy-cluster-scoped-writes.",
		"With off, such a definition's writes must be in the Application's namespace, or in a namespace whose definition.oam.dev/writable-from annotation lists it, and never RBAC, ServiceAccount, NetworkPolicy, ResourceQuota, LimitRange or Secret objects across namespaces.",
		"Whatever definition renders an object and whatever topology or override policy places it, an Application outside the system definition namespace never writes into that namespace.",
		"Where else system definitions and the Application's topology may place objects stays governed by --allow-cross-namespace-resource.")
	legacy.Register(fs, velacuex.FlagWorkloadReadProviders, &velacuex.LegacyWorkloadReadProviders, Defaults[velacuex.FlagWorkloadReadProviders],
		"Keeps vela/kube #Get and #List callable from component, trait and default-scope policy templates; reads stay confined as --legacy-cross-namespace-reads says.",
		velacuex.WorkloadReadProvidersHelp)
	legacy.Register(fs, velacuex.FlagPlatformPolicyHelm, &velacuex.LegacyPlatformPolicyHelm, Defaults[velacuex.FlagPlatformPolicyHelm],
		"Keeps Application-scoped and global policies installed in the system definition namespace importing vela/helm.",
		"With off, such a policy is refused at admission and at render: its #Render installs or upgrades a Helm release on every render, with nothing to track or remove it. Deploy the chart with a helmchart component instead.")
	legacy.Register(fs, definition.FlagServiceAccountRoleVerbs, &definition.LegacyServiceAccountRoleVerbs, Defaults[definition.FlagServiceAccountRoleVerbs],
		"Lets the service-account trait grant a ServiceAccount outside vela-system escalate or bind on roles, clusterroles or every resource (*), impersonate on users, groups, serviceaccounts, uids, userextras/<key> or every resource, or the * verb on any of those.")
	legacy.Register(fs, appfile.FlagPinnedRevisionOwner, &appfile.LegacyPinnedRevisionOwner, Defaults[appfile.FlagPinnedRevisionOwner],
		"Lets an Application pinned with app.oam.dev/publishVersion render from an ApplicationRevision the controller did not create for it (not controlled by the Application, or without its app.oam.dev/name label).")
}
