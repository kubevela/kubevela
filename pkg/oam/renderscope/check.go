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

package renderscope

import (
	"context"
	"fmt"
	"time"

	"github.com/kubevela/pkg/multicluster"
	"github.com/kubevela/pkg/util/singleton"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/oam-dev/kubevela/pkg/legacy"
	"github.com/oam-dev/kubevela/pkg/oam"
)

// The --legacy-* flags that keep the behaviour before confinement.
const (
	// FlagClusterScopedReads keeps template and workflow-step reads of
	// cluster-scoped objects.
	FlagClusterScopedReads = "cluster-scoped-reads"
	// FlagClusterScopedWrites keeps cluster-scoped writes: by tenant-tier
	// definitions here, and by any Application outside the system namespace
	// at dispatch (pkg/scopeconfine).
	FlagClusterScopedWrites = "cluster-scoped-writes"
	// FlagCrossNamespaceReads keeps template and workflow-step reads in any
	// namespace, without grants.
	FlagCrossNamespaceReads = "cross-namespace-reads"
	// FlagCrossNamespaceWrites keeps tenant-tier definitions' writes to any
	// namespace and to other clusters.
	FlagCrossNamespaceWrites = "cross-namespace-writes"
)

var (
	// LegacyClusterScopedReads is --legacy-cluster-scoped-reads.
	LegacyClusterScopedReads = legacy.Audit
	// LegacyClusterScopedWrites is --legacy-cluster-scoped-writes.
	LegacyClusterScopedWrites = legacy.Audit
	// LegacyCrossNamespaceReads is --legacy-cross-namespace-reads.
	LegacyCrossNamespaceReads = legacy.Audit
	// LegacyCrossNamespaceWrites is --legacy-cross-namespace-writes.
	LegacyCrossNamespaceWrites = legacy.Audit

	// DefaultGrants reads grants with the client the CUE providers use.
	DefaultGrants = NewGrants(func() client.Reader { return singleton.KubeClient.Get() }, 10*time.Second)
)

// Target is an object a definition asks to read or write.
type Target struct {
	// Cluster is the cluster named by the call; empty or "local" is the hub.
	Cluster string
	// Namespace is the object's namespace, or for a list the namespace listed
	// (empty lists every namespace).
	Namespace string
	// Name is the object's name, for messages.
	Name string
	// GroupKind is the object's type.
	GroupKind schema.GroupKind
	// Namespaced is whether the type is namespaced.
	Namespaced bool
	// Unmapped is true when the client could not tell whether the type is
	// namespaced; Namespaced then says whether the call named a namespace.
	Unmapped bool
	// List is true for a list rather than a get.
	List bool
}

func (t Target) describe() string {
	what := describeGK(t.GroupKind)
	switch {
	case t.List && t.Namespace == "":
		what = "list " + what + " in every namespace"
	case t.List:
		what = "list " + what + " in namespace " + t.Namespace
	case !t.Namespaced || t.GroupKind == namespaceKind:
		// a Namespace read counts as one in the namespace it names; name it once
		what += " " + t.Name
	default:
		what += " " + t.Namespace + "/" + t.Name
	}
	if !multicluster.IsLocal(t.Cluster) {
		what += " on cluster " + t.Cluster
	}
	return what
}

// CheckRead decides a read by any definition, platform or tenant: it must be
// on the hub cluster, of a namespaced type, in the hub Application's
// namespace or a namespace whose read grant lists it. A read of one Namespace
// object is a read in the namespace it names. A read with no scope recorded is
// refused. --legacy-cross-namespace-reads can keep the old behaviour for other
// namespaces and clusters, --legacy-cluster-scoped-reads for cluster-scoped
// objects; one on another cluster needs both.
func CheckRead(ctx context.Context, t Target) error {
	return check(ctx, DefaultGrants, Read, t)
}

// CheckWrite decides a write by the definition in ctx. Platform-tier
// definitions are not confined here. A tenant-tier write must be on the hub
// cluster, of a namespaced type, in the hub Application's namespace or a
// namespace whose write grant lists it. A write with no scope recorded is
// treated as tenant tier. --legacy-cross-namespace-writes can keep the old
// behaviour for other namespaces and clusters, --legacy-cluster-scoped-writes
// for cluster-scoped objects; one on another cluster needs both.
func CheckWrite(ctx context.Context, t Target) error {
	if s, ok := From(ctx); ok && s.Tier == TierPlatform {
		return nil
	}
	return check(ctx, DefaultGrants, Write, t)
}

// CheckWriteFor decides a write of an object rendered by a definition of
// provenance p for the Application in appNamespace, the way CheckWrite does.
func CheckWriteFor(ctx context.Context, appNamespace string, p Provenance, t Target) error {
	if !p.Tenant() {
		return nil
	}
	ctx = With(ctx, Scope{AppNamespace: appNamespace, Definition: p.Definition, Tier: TierTenant})
	return check(ctx, DefaultGrants, Write, t)
}

// RestartAfterGrant ends a refusal that a grant can lift. The same refusal also
// covers a grant that could not be read and a Namespace or Secret that does not
// exist, so it speaks of the cause, not only the grant. The refusal fails the
// workflow step, and a failed workflow is terminal: fixing the cause alone
// changes nothing until the workflow runs again.
const RestartAfterGrant = "once it is granted (or whatever else refused it is fixed), run vela workflow restart if the workflow has already failed: a failed workflow does not retry on its own"

// check refuses the access unless the legacy flag for what it reaches keeps
// the old behaviour: cluster-scoped objects and other namespaces have a flag
// each, so lifting one never lifts the other. A cluster-scoped object on
// another cluster needs both.
func check(ctx context.Context, g *Grants, access Access, t Target) error {
	reason, clusterScoped, grantable := refusal(ctx, g, access, t)
	if reason == "" {
		return nil
	}
	type gate struct {
		mode legacy.Mode
		flag string
	}
	crossNamespace, clusterScopedGate := gate{LegacyCrossNamespaceReads, FlagCrossNamespaceReads}, gate{LegacyClusterScopedReads, FlagClusterScopedReads}
	if access == Write {
		crossNamespace, clusterScopedGate = gate{LegacyCrossNamespaceWrites, FlagCrossNamespaceWrites}, gate{LegacyClusterScopedWrites, FlagClusterScopedWrites}
	}
	gates := []gate{crossNamespace}
	if remote := namespaceObjectRead(access, t); clusterScoped {
		gates = []gate{clusterScopedGate}
	} else if !multicluster.IsLocal(remote.Cluster) && !remote.Namespaced {
		gates = []gate{clusterScopedGate, crossNamespace}
	}
	for _, g := range gates {
		if err := g.mode.Check(ctx, nil, nil, g.flag, reason); err != nil {
			if grantable {
				return fmt.Errorf("%w; %s", err, RestartAfterGrant)
			}
			return err
		}
	}
	return nil
}

// refusal is why the access is refused, or empty when it is allowed, whether
// it was refused for reaching a cluster-scoped object, and whether a grant
// would allow it.
func refusal(ctx context.Context, g *Grants, access Access, t Target) (string, bool, bool) {
	r, grantable := refusalReason(ctx, g, access, t)
	t = namespaceObjectRead(access, t)
	s, ok := From(ctx)
	scoped := ok && s.AppNamespace != ""
	return r, r != "" && scoped && multicluster.IsLocal(t.Cluster) && !t.Namespaced, grantable
}

// refusalReason is why the access is refused, or empty when it is allowed, and
// whether an annotation an administrator adds (a grant) would allow it.
func refusalReason(ctx context.Context, g *Grants, access Access, t Target) (string, bool) {
	t = namespaceObjectRead(access, t)
	s, ok := From(ctx)
	who := "a definition"
	if s.Definition.Name != "" {
		kind := s.Definition.Kind
		if kind == "" {
			kind = "definition"
		}
		who = fmt.Sprintf("%s %s", kind, s.Definition.Name)
		if s.Definition.Namespace != "" {
			who += " (namespace " + s.Definition.Namespace + ")"
		}
	}
	verb := string(access)
	switch {
	case !ok || s.AppNamespace == "":
		return fmt.Sprintf("%s may not %s %s: the render records no Application namespace", who, verb, t.describe()), false
	case !multicluster.IsLocal(t.Cluster) && !t.Namespaced:
		return fmt.Sprintf("%s may not %s %s: %s", who, verb, t.describe(), notNamespaced(t)), false
	case s.placedIn(t.Cluster, t.Namespace):
		// A namespace the Application's topology places it into on this
		// cluster is its own there, Secrets included.
		return "", false
	case !multicluster.IsLocal(t.Cluster) && reservedOnManagedCluster(s, t.Namespace):
		return fmt.Sprintf("%s may not %s %s: %s and kube-* namespaces are reserved, and on another cluster are reached only by an Application in that namespace on the hub, even when the topology places it there", who, verb, t.describe(), oam.SystemDefinitionNamespace), false
	case !multicluster.IsLocal(t.Cluster):
		return fmt.Sprintf("%s may not %s %s: definitions reach the hub cluster only, and on another cluster only the namespaces the Application's topology places it into there", who, verb, t.describe()), false
	case !t.Namespaced:
		return fmt.Sprintf("%s may not %s %s: %s", who, verb, t.describe(), notNamespaced(t)), false
	case t.Namespace == "":
		return fmt.Sprintf("%s may not %s %s: name the namespace", who, verb, t.describe()), false
	case t.Namespace == s.AppNamespace:
		return "", false
	case access == Read && !t.List && t.Name != "" && GroupKindKey(t.GroupKind.Group, t.GroupKind.Kind) == GroupKindKey("", secretKind.Kind):
		// A Secret is read across namespaces only with its own grant.
		if err := g.SecretAllowed(ctx, s.AppNamespace, t.Namespace, t.Name); err != nil {
			return fmt.Sprintf("%s for an Application in %s may not %s %s: %v; a Namespace grant never covers Secrets: "+
				"annotate the Secret itself with %s: %s", who, s.AppNamespace, verb, t.describe(), err, AnnotationReadableFrom, s.AppNamespace), true
		}
		return "", false
	case excludedBuiltin(access, t.GroupKind):
		return fmt.Sprintf("%s for an Application in %s may not %s %s: %s is never granted across namespaces", who, s.AppNamespace, verb, t.describe(),
			describeGK(t.GroupKind)), false
	}
	if err := g.Allowed(ctx, access, s.AppNamespace, t.Namespace, t.GroupKind); err != nil {
		return fmt.Sprintf("%s for an Application in %s may not %s %s: %v; %s", who, s.AppNamespace, verb, t.describe(), err,
			grantHint(access, s.AppNamespace, t.Namespace)), true
	}
	return "", false
}

// notNamespaced is why a target that is not namespaced is refused.
func notNamespaced(t Target) string {
	if t.Unmapped {
		return "cannot tell whether " + describeGK(t.GroupKind) + " is namespaced"
	}
	return "cluster-scoped objects are outside every namespace"
}

// namespaceKind is the core Namespace type.
var namespaceKind = schema.GroupKind{Kind: "Namespace"}

// namespaceObjectRead treats a read of one Namespace object as a read in the
// namespace it names, so a definition can read its Application's own
// Namespace (its labels and annotations, as the shipped vela-env source
// does), and another namespace's when that namespace grants read access. A
// list of Namespaces, and any write, stay cluster-scoped.
func namespaceObjectRead(access Access, t Target) Target {
	if access != Read || t.List || t.Name == "" || t.GroupKind != namespaceKind {
		return t
	}
	t.Namespace = t.Name
	t.Namespaced = true
	return t
}
