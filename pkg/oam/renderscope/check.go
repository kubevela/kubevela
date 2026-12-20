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
	"errors"
	"fmt"
	"sync/atomic"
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
	LegacyClusterScopedReads = legacy.Off
	// LegacyClusterScopedWrites is --legacy-cluster-scoped-writes.
	LegacyClusterScopedWrites = legacy.Off
	// LegacyCrossNamespaceReads is --legacy-cross-namespace-reads.
	LegacyCrossNamespaceReads = legacy.Off
	// LegacyCrossNamespaceWrites is --legacy-cross-namespace-writes.
	LegacyCrossNamespaceWrites = legacy.Off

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
	// namespaced, so Namespaced was guessed from whether a namespace is named.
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
		// A Namespace read is checked as a read in the namespace it names,
		// but it is still one object with one name.
		what += " " + t.Name
	default:
		what += " " + t.Namespace + "/" + t.Name
	}
	if !multicluster.IsLocal(t.Cluster) {
		what += " on cluster " + t.Cluster
	}
	return what
}

// CheckRead decides a read by any definition, platform or tenant. A render for
// an Application in the system definition namespace reads anything, as it may
// already write anything. Any other read must be on the hub cluster, of a
// namespaced type, in the hub Application's namespace or a namespace whose
// read grant lists it. A read with no scope recorded is refused. A read of one
// Namespace object is a read in the namespace it names.
// --legacy-cross-namespace-reads can keep the old behaviour.
func CheckRead(ctx context.Context, t Target) error {
	if s, ok := From(ctx); ok && s.AppNamespace == oam.SystemDefinitionNamespace {
		return nil
	}
	return check(ctx, DefaultGrants, Read, t)
}

// CheckWrite decides a write by the definition in ctx. Platform-tier
// definitions are not confined here. A tenant-tier write must be on the hub
// cluster, of a namespaced type, in the hub Application's namespace or a
// namespace whose write grant lists it. A write with no scope recorded is
// treated as tenant tier. --legacy-cross-namespace-writes can keep the old
// behaviour.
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
// each, so lifting one never lifts the other.
func check(ctx context.Context, g *Grants, access Access, t Target) error {
	err := decide(ctx, g, access, t)
	if refused, ok := ctx.Value(refusalRecordKey{}).(*atomic.Bool); ok && err != nil {
		refused.Store(true)
	}
	return err
}

type refusalRecordKey struct{}

// WithRefusalRecord returns ctx with a record that any check refusing an
// access made with it sets.
func WithRefusalRecord(ctx context.Context) (context.Context, *atomic.Bool) {
	refused := &atomic.Bool{}
	return context.WithValue(ctx, refusalRecordKey{}, refused), refused
}

func decide(ctx context.Context, g *Grants, access Access, t Target) error {
	reason, clusterScoped, grantable, locked := refusal(ctx, g, access, t)
	if reason == "" {
		return nil
	}
	if locked {
		// An isolated namespace is closed to every grant, the legacy flags included.
		return errors.New(reason)
	}
	mode, flag := LegacyCrossNamespaceReads, FlagCrossNamespaceReads
	switch {
	case clusterScoped && access == Read:
		mode, flag = LegacyClusterScopedReads, FlagClusterScopedReads
	case clusterScoped:
		mode, flag = LegacyClusterScopedWrites, FlagClusterScopedWrites
	case access == Write:
		mode, flag = LegacyCrossNamespaceWrites, FlagCrossNamespaceWrites
	}
	if err := mode.Check(ctx, nil, nil, flag, reason); err != nil {
		if grantable {
			return fmt.Errorf("%w; %s", err, RestartAfterGrant)
		}
		return err
	}
	return nil
}

// refusal is why the access is refused, or empty when it is allowed, whether
// it was refused for reaching a cluster-scoped object, whether a grant would
// allow it, and whether the target is locked against grants.
func refusal(ctx context.Context, g *Grants, access Access, t Target) (string, bool, bool, bool) {
	r, grantable, locked := refusalReason(ctx, g, access, t)
	t = namespaceObjectRead(access, t)
	s, ok := From(ctx)
	scoped := ok && s.AppNamespace != ""
	return r, r != "" && scoped && !t.Namespaced, grantable, locked
}

// refusalReason is why the access is refused, or empty when it is allowed,
// whether a grant (an annotation or an access rule) would allow it, and
// whether the target namespace is isolated, which no grant or flag lifts.
func refusalReason(ctx context.Context, g *Grants, access Access, t Target) (string, bool, bool) {
	t = namespaceObjectRead(access, t)
	s, ok := From(ctx)
	who := "a definition"
	if s.Definition.Name != "" {
		who = s.Definition.describe()
	}
	if s.Reader.Name != "" {
		if s.Definition.Name != "" {
			who = fmt.Sprintf("%s, resolved for %s,", s.Reader.describe(), who)
		} else {
			who = s.Reader.describe()
		}
	}
	verb := string(access)
	outside := "cluster-scoped objects are outside every namespace"
	if t.Unmapped {
		// Calling an unknown type cluster-scoped would send its author after
		// the wrong fix.
		outside = "cannot tell whether " + describeGK(t.GroupKind) + " is namespaced"
	}
	switch {
	case !ok || s.AppNamespace == "":
		return fmt.Sprintf("%s may not %s %s: the render records no Application namespace", who, verb, t.describe()), false, false
	case !multicluster.IsLocal(t.Cluster) && !t.Namespaced:
		return fmt.Sprintf("%s may not %s %s: %s", who, verb, t.describe(), outside), false, false
	case s.placedIn(t.Cluster, t.Namespace):
		// A namespace the Application's topology places it into on this
		// cluster is its own there, Secrets included.
		return "", false, false
	case !multicluster.IsLocal(t.Cluster):
		return fmt.Sprintf("%s may not %s %s: definitions reach the hub cluster only, and on another cluster only the namespaces the Application's topology places it into there", who, verb, t.describe()), false, false
	case !t.Namespaced && access == Read:
		// A rule names cluster-scoped kinds, so a kind the cluster cannot place is not one.
		if !t.Unmapped && g.ClusterScoped(ctx, Read, s.AppNamespace, t.GroupKind) == nil {
			return "", false, false
		}
		return fmt.Sprintf("%s may not %s %s: %s; an administrator can allow reads of the kind for namespace %s with a cluster-scoped-access rule",
			who, verb, t.describe(), outside, s.AppNamespace), true, false
	case !t.Namespaced:
		return fmt.Sprintf("%s may not %s %s: %s", who, verb, t.describe(), outside), false, false
	case t.Namespace == "":
		return fmt.Sprintf("%s may not %s %s: name the namespace", who, verb, t.describe()), false, false
	case t.Namespace == s.AppNamespace:
		return "", false, false
	}
	if s.AppNamespace != oam.SystemDefinitionNamespace {
		if err := g.Isolation(ctx, t.Namespace); err != nil {
			return fmt.Sprintf("%s for an Application in %s may not %s %s: %v", who, s.AppNamespace, verb, t.describe(), err), false, true
		}
	}
	switch {
	case access == Read && !t.List && t.Name != "" && GroupKindKey(t.GroupKind.Group, t.GroupKind.Kind) == GroupKindKey("", secretKind.Kind):
		// A Secret is read across namespaces only with its own grant.
		if err := g.SecretAllowed(ctx, s.AppNamespace, t.Namespace, t.Name); err != nil {
			return fmt.Sprintf("%s for an Application in %s may not %s %s: %v; a Namespace grant never covers Secrets: "+
				"annotate the Secret itself with %s: %s", who, s.AppNamespace, verb, t.describe(), err, AnnotationReadableFrom, s.AppNamespace), true, false
		}
		return "", false, false
	case excludedBuiltin(access, t.GroupKind):
		return fmt.Sprintf("%s for an Application in %s may not %s %s: %s is never granted across namespaces", who, s.AppNamespace, verb, t.describe(),
			describeGK(t.GroupKind)), false, false
	}
	if err := g.Allowed(ctx, access, s.AppNamespace, t.Namespace, t.GroupKind); err != nil {
		return fmt.Sprintf("%s for an Application in %s may not %s %s: %v; %s", who, s.AppNamespace, verb, t.describe(), err,
			grantHint(access, s.AppNamespace, t.Namespace)), true, false
	}
	return "", false, false
}

// describe names d as a refusal does: its kind, name and, when known, the
// namespace it is installed in.
func (d DefinitionRef) describe() string {
	kind := d.Kind
	if kind == "" {
		kind = "definition"
	}
	out := fmt.Sprintf("%s %s", kind, d.Name)
	if d.Namespace != "" {
		out += " (namespace " + d.Namespace + ")"
	}
	return out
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
