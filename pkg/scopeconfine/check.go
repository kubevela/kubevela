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

// Package scopeconfine decides, when vela-core dispatches or deletes an
// Application's objects, whether the Application may write where they go.
// It applies to every definition, platform or tenant, and to placement by
// topology and override policies, because it runs on the final objects.
//
// For an Application outside the system namespace (vela-system):
//
//   - the system namespace is never a target;
//   - a cluster-scoped object, or one of a kind no cluster reports, is
//     written only when the Application's Namespace lists its kind in
//     app.oam.dev/allowed-cluster-scoped-types, a cluster-scoped-access rule
//     allows it (pkg/accessrules), or a system definition granted it (Mark);
//   - a hub Namespace it writes keeps its grant and isolation annotations as
//     they are, though it may isolate its own and one it creates, whatever
//     grant let it write Namespaces and whatever the legacy flags say.
//
// Applications in the system namespace, which install addons, are not
// confined. --legacy-cross-namespace-writes and
// --legacy-cluster-scoped-writes keep the old behaviour for now.
package scopeconfine

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/kubevela/pkg/multicluster"
	"github.com/pkg/errors"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/oam-dev/kubevela/pkg/accessrules"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/oam/renderscope"
)

const (
	// AnnotationAllowedClusterScopedTypes on a Namespace lists the
	// cluster-scoped kinds its Applications may write, comma separated, in
	// the --allow-resource-types format (Kind.version[.group]), matched on
	// group and kind in any version. There is no wildcard. Namespaces are
	// cluster-scoped, so only someone who can edit Namespace objects can
	// grant this.
	AnnotationAllowedClusterScopedTypes = "app.oam.dev/allowed-cluster-scoped-types"
)

// AnnotationDefinitionAllowedClusterScopedTypes on a ComponentDefinition or
// TraitDefinition in the system namespace lists the cluster-scoped kinds it
// may render for Applications in any namespace, in the format of
// AnnotationAllowedClusterScopedTypes. It is honoured only with
// --enable-definition-cluster-scoped-types.
const AnnotationDefinitionAllowedClusterScopedTypes = "definition.oam.dev/allowed-cluster-scoped-types"

var (
	// EnableDefinitionGrants is --enable-definition-cluster-scoped-types.
	EnableDefinitionGrants = false
	// Default is the Checker the controller installed, nil elsewhere (the CLI,
	// most tests); a nil Default leaves the check to dispatch.
	Default *Checker
)

// AnnotationDefinitionAllowedSystemNamespaceTypes on a ComponentDefinition or
// TraitDefinition in the system namespace lists the kinds it may write into
// the system namespace for Applications in any namespace, in the format of
// AnnotationAllowedClusterScopedTypes. The crate and addon definitions list
// Application: the Application they install always lives there.
const AnnotationDefinitionAllowedSystemNamespaceTypes = "definition.oam.dev/allowed-system-namespace-types"

// DefinitionGrantsSystemNamespace reports whether a system definition with
// annotations may write gk into the system namespace.
func DefinitionGrantsSystemNamespace(annotations map[string]string, gk schema.GroupKind) bool {
	e := parseGrant(annotations[AnnotationDefinitionAllowedSystemNamespaceTypes])
	if e.err != nil {
		return false
	}
	_, ok := e.kinds[renderscope.GroupKindKey(gk.Group, gk.Kind)]
	return ok
}

// DefinitionGrants reports whether a system definition with annotations
// grants gk: only with --enable-definition-cluster-scoped-types.
func DefinitionGrants(annotations map[string]string, gk schema.GroupKind) bool {
	if !EnableDefinitionGrants {
		return false
	}
	e := parseGrant(annotations[AnnotationDefinitionAllowedClusterScopedTypes])
	if e.err != nil {
		return false
	}
	_, ok := e.kinds[renderscope.GroupKindKey(gk.Group, gk.Kind)]
	return ok
}

// ScopeFunc reports whether gk is namespaced on cluster, and whether that is
// known at all.
type ScopeFunc func(ctx context.Context, cluster string, gk schema.GroupKind) (namespaced, known bool)

// Checker applies the rules. Build it with NewChecker.
type Checker struct {
	// Rules, when set, allows cluster-scoped kinds beside the Namespace
	// annotation.
	Rules *accessrules.Store

	// LiveReader, when set, reads a Namespace an Application writes uncached,
	// for the grant guard; the cached reader serves it otherwise.
	LiveReader func() client.Reader

	scope  ScopeFunc
	reader func() client.Reader
	ttl    time.Duration

	mu     sync.Mutex
	grants map[string]grantEntry
	now    func() time.Time
}

type grantEntry struct {
	kinds map[schema.GroupKind]struct{}
	err   error
	// unread is set when the Namespace could not be read (no client, or any
	// error but its absence), as opposed to a grant that does not parse,
	// which grants nothing.
	unread bool
	// ns is the Namespace as read, when found is true.
	ns    renderscope.Namespace
	found bool
	at    time.Time
}

// NewChecker returns a Checker that tells namespaced kinds with scope and
// reads Namespace grants with reader, caching each for ttl.
func NewChecker(scope ScopeFunc, reader func() client.Reader, ttl time.Duration) *Checker {
	return &Checker{scope: scope, reader: reader, ttl: ttl, grants: map[string]grantEntry{}, now: time.Now}
}

// Check is a resourcekeeper.AdmissionCheckFunc. It removes any grant mark
// from the manifests, so none reaches the cluster.
func (c *Checker) Check(ctx context.Context, ownerNamespace string, manifests []*unstructured.Unstructured) error {
	marked := make([]marks, len(manifests))
	for i, m := range manifests {
		if m != nil {
			marked[i] = takeMark(ownerNamespace, m)
		}
	}
	if ownerNamespace == "" || ownerNamespace == oam.SystemDefinitionNamespace {
		return nil
	}
	batch := batchScopes(manifests)
	for gk, namespaced := range definedKinds(ctx) {
		if _, ok := batch[gk]; !ok {
			batch[gk] = namespaced
		}
	}
	for i, m := range manifests {
		if m == nil {
			continue
		}
		if err := c.checkOne(ctx, ownerNamespace, m, marked[i], batch, false); err != nil {
			return err
		}
	}
	return nil
}

// CheckRendered applies the same rules to objects as a definition rendered
// them, before placement, so a refusal shows when the Application is
// admitted. Marks are kept for dispatch, and a kind the catalogue does not
// know is left to dispatch, which may know it by then.
func (c *Checker) CheckRendered(ctx context.Context, ownerNamespace string, objs []*unstructured.Unstructured) error {
	if ownerNamespace == "" || ownerNamespace == oam.SystemDefinitionNamespace {
		return nil
	}
	batch := batchScopes(objs)
	for _, m := range objs {
		if m == nil {
			continue
		}
		if err := c.checkOne(ctx, ownerNamespace, m, hasMark(ownerNamespace, m), batch, true); err != nil {
			return err
		}
	}
	return nil
}

// Namespaced reports whether gk is namespaced on cluster, and whether that is known.
func (c *Checker) Namespaced(ctx context.Context, cluster string, gk schema.GroupKind) (namespaced, known bool) {
	if c == nil || c.scope == nil {
		return false, false
	}
	return c.scope(ctx, cluster, gk)
}

// NamespacedAmong is Namespaced for an object rendered beside objs: a kind the
// catalogue does not know takes the scope a CustomResourceDefinition in objs
// gives it, as CheckRendered judges it.
func (c *Checker) NamespacedAmong(ctx context.Context, cluster string, gk schema.GroupKind, objs []*unstructured.Unstructured) (namespaced, known bool) {
	if c == nil {
		return false, false
	}
	return c.scopeOf(ctx, cluster, gk, batchScopes(objs))
}

// scopeOf is gk's scope on cluster from the catalogue, or else from a
// CustomResourceDefinition in batch.
func (c *Checker) scopeOf(ctx context.Context, cluster string, gk schema.GroupKind, batch map[schema.GroupKind]bool) (namespaced, known bool) {
	if c.scope != nil {
		namespaced, known = c.scope(ctx, cluster, gk)
	}
	if !known {
		namespaced, known = batch[gk]
	}
	return namespaced, known
}

func (c *Checker) checkOne(ctx context.Context, owner string, m *unstructured.Unstructured, marked marks, batch map[schema.GroupKind]bool, skipUnknown bool) error {
	gk := m.GroupVersionKind().GroupKind()
	cluster := oam.GetCluster(m)
	if cluster == "" {
		cluster, _ = multicluster.ClusterFrom(ctx)
	}
	namespaced, known := c.scopeOf(ctx, cluster, gk, batch)
	if !known && skipUnknown {
		return nil
	}
	where := ""
	if !multicluster.IsLocal(cluster) {
		where = " on cluster " + cluster
	}

	if known && namespaced {
		if ns := m.GetNamespace(); multicluster.IsLocal(cluster) && ns != "" && ns != owner && ns != oam.SystemDefinitionNamespace {
			if err := c.notIsolated(ctx, owner, m, gk); err != nil {
				return err
			}
			if gk == applicationKind {
				return c.noGrantGained(ctx, owner, m)
			}
		}
		if m.GetNamespace() != oam.SystemDefinitionNamespace || marked.systemNamespace {
			return nil
		}
		detail := fmt.Sprintf("an Application in namespace %s may not write %s %s/%s%s: the %s namespace is reserved for the system",
			owner, describe(gk), m.GetNamespace(), m.GetName(), where, oam.SystemDefinitionNamespace)
		return renderscope.LegacyCrossNamespaceWrites.Check(ctx, nil, nil, renderscope.FlagCrossNamespaceWrites, detail)
	}

	if gk == namespaceKind && multicluster.IsLocal(cluster) {
		if err := c.noGrantChanged(ctx, owner, m); err != nil {
			return err
		}
	}
	if marked.clusterScoped {
		return nil
	}
	reason := "it is cluster-scoped"
	if !known {
		reason = "its kind is unknown on the cluster, so it is treated as cluster-scoped"
	}
	err := c.granted(ctx, owner, gk)
	if err == nil {
		return nil
	}
	detail := fmt.Sprintf("an Application in namespace %s may not write %s %s%s: %s, and %v; an administrator can allow the kind with the annotation %s on Namespace %s or a cluster-scoped-access rule",
		owner, describe(gk), m.GetName(), where, reason, err, AnnotationAllowedClusterScopedTypes, owner)
	if err := renderscope.LegacyClusterScopedWrites.Check(ctx, nil, nil, renderscope.FlagClusterScopedWrites, detail); err != nil {
		// A dispatch or a Helm release refused here fails the workflow, which the
		// grant alone does not run again.
		return fmt.Errorf("%w; %s", err, renderscope.RestartAfterGrant)
	}
	return nil
}

var applicationKind = schema.GroupKind{Group: "core.oam.dev", Kind: "Application"}

var namespaceKind = schema.GroupKind{Kind: "Namespace"}

// grantAnnotations on a hub Namespace say what other namespaces may do in it
// or as it: its cluster-scoped grant, its cross-namespace grants and its
// isolation.
var grantAnnotations = []string{
	AnnotationAllowedClusterScopedTypes,
	renderscope.AnnotationReadableFrom, renderscope.AnnotationReadableExcept,
	renderscope.AnnotationWritableFrom, renderscope.AnnotationWritableExcept,
	renderscope.AnnotationIsolated,
}

// notIsolated refuses m, an object an Application in owner writes into another
// hub namespace, when that namespace is isolated: isolation closes it to every
// other namespace's Applications, however their objects were placed there.
func (c *Checker) notIsolated(ctx context.Context, owner string, m *unstructured.Unstructured, gk schema.GroupKind) error {
	e := c.lookup(ctx, m.GetNamespace())
	switch {
	case e.unread:
		return fmt.Errorf("an Application in namespace %s may not write %s %s/%s: %w, so whether it is isolated is unknown",
			owner, describe(gk), m.GetNamespace(), m.GetName(), e.err)
	case e.found && renderscope.IsolatedValue(e.ns.Annotations[renderscope.AnnotationIsolated]):
		return fmt.Errorf("an Application in namespace %s may not write %s %s/%s: namespace %s is isolated (%s), closed to every other namespace's Applications",
			owner, describe(gk), m.GetNamespace(), m.GetName(), m.GetNamespace(), renderscope.AnnotationIsolated)
	}
	return nil
}

// noGrantChanged refuses ns, a hub Namespace an Application in owner writes,
// when the write sets, changes or drops one of its grantAnnotations: only an
// administrator, or an Application in the system namespace, grants. owner may
// isolate its own Namespace and one it creates; lifting isolation is an
// administrator's. Whatever grant let owner write Namespaces, and the legacy
// flags, do not lift this. Nor may it set a label an access rule selects
// namespaces on. The Namespace is read live where LiveReader is set, and the
// grants and rule labels owner leaves unrendered are written back as they are.
func (c *Checker) noGrantChanged(ctx context.Context, owner string, ns *unstructured.Unstructured) error {
	var live grantEntry
	if c.LiveReader != nil {
		live = readGrant(ctx, c.LiveReader(), ns.GetName())
	} else {
		live = c.lookup(ctx, ns.GetName())
	}
	if live.unread {
		return fmt.Errorf("an Application in namespace %s may not write Namespace %s: %w, so whether it changes the Namespace's grants is unknown",
			owner, ns.GetName(), live.err)
	}
	have, want := live.ns.Annotations, ns.GetAnnotations()
	applied, readable := lastAppliedAnnotations(have)
	for _, key := range grantAnnotations {
		v, set := want[key]
		old, had := have[key]
		_, wasApplied := applied[key]
		wasApplied = wasApplied || !readable
		changed := false
		switch {
		case set && key == renderscope.AnnotationIsolated && renderscope.IsolatedValue(v) && (ns.GetName() == owner || !live.found):
		case set:
			changed = v != old || (!had && v != "")
		default:
			// The apply removes an annotation it applied before and no longer renders.
			changed = had && wasApplied
		}
		if changed {
			return fmt.Errorf("an Application in namespace %s may not change annotation %s on Namespace %s: it says what other namespaces may do there, which only an administrator or an Application in %s may change",
				owner, key, ns.GetName(), oam.SystemDefinitionNamespace)
		}
	}
	if c.Rules != nil {
		liveLabels := live.ns.Labels
		labels := ns.GetLabels()
		for key := range c.Rules.SelectorLabels(ctx) {
			v, set := labels[key]
			old, had := liveLabels[key]
			switch {
			case set && (!had || v != old):
				return fmt.Errorf("an Application in namespace %s may not set label %s on Namespace %s: an access rule selects namespaces on it, so only an administrator or an Application in %s may set it",
					owner, key, ns.GetName(), oam.SystemDefinitionNamespace)
			case had && !set:
				if labels == nil {
					labels = map[string]string{}
				}
				labels[key] = old
			}
		}
		if len(labels) > 0 {
			ns.SetLabels(labels)
		}
	}
	// A grant left unrendered is carried into the write, so a full update (a
	// replace strategy) keeps it as a patch does. Rule labels are carried above.
	for _, key := range grantAnnotations {
		old, had := have[key]
		if _, set := want[key]; had && !set {
			if want == nil {
				want = map[string]string{}
			}
			want[key] = old
		}
	}
	if len(want) > 0 {
		ns.SetAnnotations(want)
	}
	return nil
}

// lastAppliedAnnotations returns the annotations of the last-applied record
// in annotations, nil when there is none, and readable false when the record
// does not parse.
func lastAppliedAnnotations(annotations map[string]string) (applied map[string]string, readable bool) {
	raw := annotations[oam.AnnotationLastAppliedConfig]
	if raw == "" || oam.IsSkipLastAppliedConfig(raw) {
		return nil, true
	}
	var record struct {
		Metadata struct {
			Annotations map[string]string `json:"annotations"`
		} `json:"metadata"`
	}
	if err := json.Unmarshal([]byte(raw), &record); err != nil {
		return nil, false
	}
	return record.Metadata.Annotations, true
}

// noGrantGained refuses app, an Application an Application in owner writes
// into another namespace, when that namespace allows a cluster-scoped kind
// owner's does not: app is judged by the grant of the namespace it is in.
func (c *Checker) noGrantGained(ctx context.Context, owner string, app *unstructured.Unstructured) error {
	target := c.lookup(ctx, app.GetNamespace())
	if target.unread {
		return target.err
	}
	own := c.lookup(ctx, owner)
	if c.Rules != nil && target.found && own.found {
		ownWrites := own.kinds
		if own.err != nil {
			ownWrites = nil
		}
		if src := c.Rules.ClusterScopedGained(ctx, own.ns, target.ns, ownWrites); src != nil {
			detail := fmt.Sprintf("an Application in namespace %s may not write Application %s/%s: access rule %s in Config %s allows Namespace %s cluster-scoped kinds it does not allow Namespace %s",
				owner, app.GetNamespace(), app.GetName(), src.Rule, src.Config, app.GetNamespace(), owner)
			if err := renderscope.LegacyCrossNamespaceWrites.Check(ctx, nil, nil, renderscope.FlagCrossNamespaceWrites, detail); err != nil {
				return fmt.Errorf("%w; %s", err, renderscope.RestartAfterGrant)
			}
			return nil
		}
	}
	if len(target.kinds) == 0 {
		// a Namespace that does not exist yet, or whose grant does not parse, grants nothing
		return nil
	}
	for gk := range target.kinds {
		if _, ok := own.kinds[gk]; ok && own.err == nil {
			continue
		}
		if c.Rules != nil && own.found && c.Rules.ClusterScoped(ctx, renderscope.Write, own.ns, gk) {
			continue
		}
		detail := fmt.Sprintf("an Application in namespace %s may not write Application %s/%s: Namespace %s allows %s, which Namespace %s does not",
			owner, app.GetNamespace(), app.GetName(), app.GetNamespace(), describe(gk), owner)
		if err := renderscope.LegacyCrossNamespaceWrites.Check(ctx, nil, nil, renderscope.FlagCrossNamespaceWrites, detail); err != nil {
			return fmt.Errorf("%w; %s", err, renderscope.RestartAfterGrant)
		}
		return nil
	}
	return nil
}

// granted returns nil when owner's Namespace lists gk, or an access rule
// allows it for owner.
func (c *Checker) granted(ctx context.Context, owner string, gk schema.GroupKind) error {
	e := c.lookup(ctx, owner)
	if e.err == nil {
		if _, ok := e.kinds[renderscope.GroupKindKey(gk.Group, gk.Kind)]; ok {
			return nil
		}
	}
	if c.Rules != nil && e.found && c.Rules.ClusterScoped(ctx, renderscope.Write, e.ns, gk) {
		return nil
	}
	if e.err != nil {
		return e.err
	}
	return errors.New("neither its Namespace nor an access rule allows the kind")
}

// readGrant reads the hub Namespace namespace through r and parses its grant.
func readGrant(ctx context.Context, r client.Reader, namespace string) grantEntry {
	if r == nil {
		return grantEntry{err: errors.New("there is no client to read its Namespace's grant with"), unread: true}
	}
	ns := &corev1.Namespace{}
	if err := r.Get(multicluster.WithCluster(ctx, multicluster.Local), client.ObjectKey{Name: namespace}, ns); err != nil {
		return grantEntry{err: errors.Wrap(err, "its Namespace's grant cannot be read"), unread: !apierrors.IsNotFound(err)}
	}
	e := parseGrant(ns.GetAnnotations()[AnnotationAllowedClusterScopedTypes])
	e.ns = renderscope.Namespace{Name: namespace, Labels: ns.GetLabels(), Annotations: ns.GetAnnotations()}
	e.found = true
	return e
}

func (c *Checker) lookup(ctx context.Context, namespace string) grantEntry {
	c.mu.Lock()
	if e, ok := c.grants[namespace]; ok && c.now().Sub(e.at) < c.ttl {
		c.mu.Unlock()
		return e
	}
	c.mu.Unlock()

	var r client.Reader
	if c.reader != nil {
		r = c.reader()
	}
	e := readGrant(ctx, r, namespace)
	if !e.found {
		// not cached, so a transient error does not stick
		return e
	}
	e.at = c.now()
	c.mu.Lock()
	if len(c.grants) > 10000 {
		c.grants = map[string]grantEntry{}
	}
	c.grants[namespace] = e
	c.mu.Unlock()
	return e
}

func parseGrant(value string) grantEntry {
	if strings.TrimSpace(value) == "" {
		return grantEntry{kinds: map[schema.GroupKind]struct{}{}}
	}
	kinds, err := renderscope.ParseGroupKinds(value)
	if err != nil {
		// A grant that cannot be read would grant more or less than its
		// author meant, so it grants nothing.
		return grantEntry{err: errors.Wrapf(err, "its Namespace's %s annotation is invalid", AnnotationAllowedClusterScopedTypes)}
	}
	return grantEntry{kinds: kinds}
}

// batchScopes is the scope each CustomResourceDefinition in manifests gives
// its kind, so a CRD and its resources can be dispatched together.
func batchScopes(manifests []*unstructured.Unstructured) map[schema.GroupKind]bool {
	out := map[schema.GroupKind]bool{}
	for _, m := range manifests {
		if m == nil || m.GroupVersionKind().GroupKind() != (schema.GroupKind{Group: "apiextensions.k8s.io", Kind: "CustomResourceDefinition"}) {
			continue
		}
		group, _, _ := unstructured.NestedString(m.Object, "spec", "group")
		kind, _, _ := unstructured.NestedString(m.Object, "spec", "names", "kind")
		scope, _, _ := unstructured.NestedString(m.Object, "spec", "scope")
		if kind == "" {
			continue
		}
		out[schema.GroupKind{Group: group, Kind: kind}] = scope == "Namespaced"
	}
	return out
}

func describe(gk schema.GroupKind) string {
	if gk.Group == "" {
		return gk.Kind
	}
	return gk.Kind + "." + gk.Group
}

type definedKindsKey struct{}

// WithDefinedKinds records in ctx the CustomResourceDefinitions a caller creates before the
// objects it asks Check about (Helm installs a chart's crds/ first): the kinds they define are
// judged by them, as a CRD in the same batch is. The CRDs themselves are not checked by this.
func WithDefinedKinds(ctx context.Context, crds []*unstructured.Unstructured) context.Context {
	return context.WithValue(ctx, definedKindsKey{}, batchScopes(crds))
}

func definedKinds(ctx context.Context) map[schema.GroupKind]bool {
	m, _ := ctx.Value(definedKindsKey{}).(map[schema.GroupKind]bool)
	return m
}
