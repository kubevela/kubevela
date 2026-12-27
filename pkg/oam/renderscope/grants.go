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
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/kubevela/pkg/multicluster"
	"github.com/pkg/errors"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/oam-dev/kubevela/pkg/oam"
)

// The annotations a Namespace carries to open itself to Applications in other
// namespaces. Namespaces are cluster-scoped, so only someone who can edit
// Namespace objects (normally a cluster administrator) can set them; a
// consumer can never grant itself access.
//
// The *-from annotations list the Application namespaces granted access,
// comma separated, or "*" for every namespace. The *-except annotations list
// resource types the grant does not cover, in the --allow-resource-types
// format (Kind.version[.group]), matched on group and kind in any version.
const (
	AnnotationReadableFrom   = "definition.oam.dev/readable-from"
	AnnotationReadableExcept = "definition.oam.dev/readable-except"
	AnnotationWritableFrom   = "definition.oam.dev/writable-from"
	AnnotationWritableExcept = "definition.oam.dev/writable-except"
)

// Namespace is what grants see of a namespace.
type Namespace struct {
	Name        string
	Labels      map[string]string
	Annotations map[string]string
}

// RuleGrants are grants from access rules (pkg/accessrules), beside the
// Namespace annotations. Rules only grant.
type RuleGrants interface {
	// CrossNamespace reports whether a rule lets an Application in consumer
	// read or write objects of gk in target.
	CrossNamespace(ctx context.Context, access Access, consumer, target Namespace, gk schema.GroupKind) bool
	// ClusterScoped reports whether a rule lets an Application in app read or
	// write cluster-scoped objects of gk.
	ClusterScoped(ctx context.Context, access Access, app Namespace, gk schema.GroupKind) bool
}

// Access is what a definition asks to do in a namespace.
type Access string

const (
	// Read is a get or a list.
	Read Access = "read"
	// Write is an apply, a patch or a delete.
	Write Access = "write"
)

// PodLogs is the type a read of a pod's logs is checked as. Logs carry
// whatever a workload prints, credentials included, so like Secrets they are
// never read across namespaces.
var PodLogs = schema.GroupKind{Kind: "pods/log"}

// builtinExclusions are the types no grant covers. Cross-namespace
// credentials go through Configs, or are distributed into the consumer's
// namespace. Reading another namespace's Configs is Config sharing, its own
// permission, so an object read grant never covers Config CRs. A write grant
// covering RBAC, ServiceAccounts, NetworkPolicies, quotas or Secrets would
// make its holder an administrator of the namespace.
//
// Kinds that create pods (Pods, Deployments, Jobs and the like) are not
// excluded, but a write grant for them lets those pods run as the target
// namespace's ServiceAccounts and mount its Secrets, so granting such kinds
// is equivalent to granting that access. An administrator who does not mean
// to should list them in the writable-except annotation.
var builtinExclusions = map[Access]map[schema.GroupKind]bool{
	Read: {
		{Kind: "Secret"}: true,
		PodLogs:          true,
		{Group: "config.oam.dev", Kind: "Config"}: true,
	},
	Write: {
		{Group: "rbac.authorization.k8s.io", Kind: "Role"}:        true,
		{Group: "rbac.authorization.k8s.io", Kind: "RoleBinding"}: true,
		{Kind: "ServiceAccount"}:                                  true,
		{Group: "networking.k8s.io", Kind: "NetworkPolicy"}:       true,
		{Kind: "ResourceQuota"}:                                   true,
		{Kind: "LimitRange"}:                                      true,
		{Kind: "Secret"}:                                          true,
	},
}

// excludedBuiltin reports whether gk is one of access's built-in exclusions.
func excludedBuiltin(access Access, gk schema.GroupKind) bool {
	return builtinExclusions[access][schema.GroupKind{Group: strings.ToLower(gk.Group), Kind: gk.Kind}]
}

// ParseGroupKinds parses a comma separated list of Kind.version[.group], the
// --allow-resource-types entry format, into the group and kind each entry
// names; the version is checked for shape and otherwise ignored. A group of
// "core" means the core group. Keys are lower-cased: compare with
// GroupKindKey.
//
// It accepts exactly what the blacklist form of --allow-resource-types
// accepts (pkg/resourcekeeper/admission.go). The two are kept apart because
// pkg/resourcekeeper may only import its own library and the API packages.
func ParseGroupKinds(list string) (map[schema.GroupKind]struct{}, error) {
	out := map[schema.GroupKind]struct{}{}
	for t := range strings.SplitSeq(list, ",") {
		t = strings.TrimSpace(t)
		if t == "" {
			continue
		}
		// An entry that matches nothing would leave its type allowed, so kind
		// and group are checked as the API server checks a CRD's kind and
		// group. An empty group (Deployment.v1.) would otherwise mean the core
		// group.
		parts := strings.SplitN(t, ".", 3)
		invalid := errors.Errorf("entry %q must be Kind.version[.group]", t)
		if len(parts) < 2 || len(validation.IsDNS1035Label(strings.ToLower(parts[0]))) > 0 || !isVersion(parts[1]) {
			return nil, invalid
		}
		var group string
		if len(parts) == 3 && !strings.EqualFold(parts[2], "core") {
			group = parts[2]
			if len(validation.IsDNS1123Subdomain(strings.ToLower(group))) > 0 {
				return nil, invalid
			}
		}
		out[GroupKindKey(group, parts[0])] = struct{}{}
	}
	return out, nil
}

// GroupKindKey is the key ParseGroupKinds returns for group and kind: matched
// whatever the version or the case.
func GroupKindKey(group, kind string) schema.GroupKind {
	return schema.GroupKind{Group: strings.ToLower(group), Kind: strings.ToLower(kind)}
}

// isVersion reports whether v looks like an API version, such as v1 or v2beta1.
func isVersion(v string) bool {
	if len(v) < 2 || v[0] != 'v' || v[1] < '0' || v[1] > '9' {
		return false
	}
	for _, c := range v {
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') {
			return false
		}
	}
	return true
}

// grant is one Namespace's parsed grant for one access.
type grant struct {
	all    bool
	from   map[string]bool
	except map[schema.GroupKind]struct{}
	// err is why the grant could not be read or parsed; it denies.
	err error
}

func (g grant) covers(consumer string, gk schema.GroupKind) error {
	if g.err != nil {
		return g.err
	}
	if !g.all && !g.from[consumer] {
		return errors.New("the namespace grants no access to it")
	}
	if _, ok := g.except[GroupKindKey(gk.Group, gk.Kind)]; ok {
		return errors.New("the namespace's grant excludes this type")
	}
	return nil
}

func parseGrant(ann map[string]string, fromKey, exceptKey string) grant {
	g := grant{from: map[string]bool{}}
	for ns := range strings.SplitSeq(ann[fromKey], ",") {
		switch ns = strings.TrimSpace(ns); ns {
		case "":
		case "*":
			g.all = true
		default:
			g.from[ns] = true
		}
	}
	except, err := ParseGroupKinds(ann[exceptKey])
	if err != nil {
		// A grant whose exceptions cannot be read would grant more than its
		// author meant, so it grants nothing.
		return grant{err: errors.Wrapf(err, "the namespace's %s annotation is invalid", exceptKey)}
	}
	g.except = except
	return g
}

type grantEntry struct {
	read, write grant
	// ns is the Namespace as read, when found is true.
	ns    Namespace
	found bool
	at    time.Time
}

// isolated reports whether the Namespace is locked against grants
// (app.oam.dev/isolated, see IsolatedValue).
func (e grantEntry) isolated() bool {
	return e.found && IsolatedValue(e.ns.Annotations[AnnotationIsolated])
}

// IsolatedValue reports whether v, an app.oam.dev/isolated value, isolates:
// every value but empty or one strconv.ParseBool reads as false, so a typo
// locks the namespace rather than leaving it open.
func IsolatedValue(v string) bool {
	if v == "" {
		return false
	}
	b, err := strconv.ParseBool(v)
	return err != nil || b
}

// AnnotationIsolated set to "true" on a Namespace stops every grant into it:
// access rules, its readable-from and writable-from annotations, per-Secret
// grants and the --legacy-cross-namespace-* flags. Its own Applications keep
// what others grant them, and Applications in the system definition namespace
// still reach it.
const AnnotationIsolated = "app.oam.dev/isolated"

// Grants decides cross-namespace access from Namespace annotations and, when
// Rules is set, access rules. Lookups are cached for TTL, so a grant or a
// revocation takes up to TTL to apply.
type Grants struct {
	// Reader returns the client Namespaces are read with.
	Reader func() client.Reader
	// TTL is how long a Namespace's grants are cached.
	TTL time.Duration
	// Rules, when set, grants beside the annotations.
	Rules RuleGrants

	mu      sync.Mutex
	cache   map[string]grantEntry
	secrets map[string]secretGrantEntry
	now     func() time.Time
}

// NewGrants returns Grants reading Namespaces with reader.
func NewGrants(reader func() client.Reader, ttl time.Duration) *Grants {
	return &Grants{Reader: reader, TTL: ttl, cache: map[string]grantEntry{}, secrets: map[string]secretGrantEntry{}, now: time.Now}
}

// Invalidate forgets the cached grants of namespace, or of every namespace
// when namespace is empty.
func (g *Grants) Invalidate(namespace string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if namespace == "" {
		g.cache = map[string]grantEntry{}
		g.secrets = map[string]secretGrantEntry{}
		return
	}
	delete(g.cache, namespace)
	for key := range g.secrets {
		if strings.HasPrefix(key, namespace+"/") {
			delete(g.secrets, key)
		}
	}
}

func (g *Grants) lookup(ctx context.Context, namespace string) grantEntry {
	g.mu.Lock()
	if e, ok := g.cache[namespace]; ok && g.now().Sub(e.at) < g.TTL {
		g.mu.Unlock()
		return e
	}
	g.mu.Unlock()

	var e grantEntry
	ns := &corev1.Namespace{}
	var r client.Reader
	if g.Reader != nil {
		r = g.Reader()
	}
	if r == nil {
		err := errors.New("no client to read the namespace's grants with")
		e = grantEntry{read: grant{err: err}, write: grant{err: err}}
	} else if err := r.Get(multicluster.WithCluster(ctx, multicluster.Local), client.ObjectKey{Name: namespace}, ns); err != nil {
		// Not found, forbidden or unreachable: no grant can be shown, so none
		// applies. Not cached, so a transient error does not stick.
		err = errors.Wrap(err, "cannot read the namespace's grants")
		return grantEntry{read: grant{err: err}, write: grant{err: err}}
	} else {
		ann := ns.GetAnnotations()
		e = grantEntry{
			read:  parseGrant(ann, AnnotationReadableFrom, AnnotationReadableExcept),
			write: parseGrant(ann, AnnotationWritableFrom, AnnotationWritableExcept),
			ns:    Namespace{Name: namespace, Labels: ns.GetLabels(), Annotations: ann},
			found: true,
		}
	}
	e.at = g.now()
	g.mu.Lock()
	if len(g.cache) > 10000 {
		g.cache = map[string]grantEntry{}
	}
	g.cache[namespace] = e
	g.mu.Unlock()
	return e
}

// Namespace returns what grants see of the Namespace name, read through the
// same cache.
func (g *Grants) Namespace(ctx context.Context, name string) (Namespace, error) {
	e := g.lookup(ctx, name)
	if !e.found {
		return Namespace{Name: name}, e.read.err
	}
	return e.ns, nil
}

// Isolation returns an error when the Namespace name is locked against grants,
// or when it cannot be read to tell; a Namespace that does not exist is not
// locked. Isolation is the one refusal the legacy flags never lift.
func (g *Grants) Isolation(ctx context.Context, name string) error {
	e := g.lookup(ctx, name)
	switch {
	case !e.found && apierrors.IsNotFound(e.read.err):
		return nil
	case !e.found:
		return e.read.err
	case e.isolated():
		return errIsolated(name)
	}
	return nil
}

// Allowed returns nil when target grants consumer access of kind access to
// objects of gk, by its annotations or by an access rule, and an error saying
// why not otherwise. A namespace always has access to itself.
func (g *Grants) Allowed(ctx context.Context, access Access, consumer, target string, gk schema.GroupKind) error {
	if consumer != "" && consumer == target {
		return nil
	}
	if excludedBuiltin(access, gk) {
		return errors.Errorf("%s is never granted across namespaces", describeGK(gk))
	}
	e := g.lookup(ctx, target)
	if e.isolated() && consumer != oam.SystemDefinitionNamespace {
		return errIsolated(target)
	}
	gr := e.read
	if access == Write {
		gr = e.write
	}
	err := gr.covers(consumer, gk)
	if err == nil || g.Rules == nil || !e.found {
		return err
	}
	if c := g.lookup(ctx, consumer); c.found && g.Rules.CrossNamespace(ctx, access, c.ns, e.ns, gk) {
		return nil
	}
	return err
}

// ClusterScoped returns nil when an access rule lets an Application in app
// read or write cluster-scoped objects of gk.
func (g *Grants) ClusterScoped(ctx context.Context, access Access, app string, gk schema.GroupKind) error {
	if g.Rules == nil {
		return errors.New("no access rule allows the kind")
	}
	e := g.lookup(ctx, app)
	if !e.found {
		return e.read.err
	}
	if !g.Rules.ClusterScoped(ctx, access, e.ns, gk) {
		return errors.New("no access rule allows the kind")
	}
	return nil
}

func errIsolated(namespace string) error {
	return errors.Errorf("Namespace %s is isolated (%s), so nothing is granted into it", namespace, AnnotationIsolated)
}

// secretKind is the core Secret type.
var secretKind = schema.GroupKind{Kind: "Secret"}

type secretGrantEntry struct {
	from map[string]bool
	at   time.Time
}

// SecretAllowed returns nil when the Secret namespace/name itself lists
// consumer in its definition.oam.dev/readable-from annotation, and an error
// saying why not otherwise. A Namespace grant never covers Secrets; only the
// Secret's own annotation does, so its owner consents to each Secret shared.
// The annotation lists namespaces, comma separated; "*" grants nothing.
// Only the Secret's metadata is read, with the grants' client on the hub,
// and cached for TTL; an error reading it, or its Namespace, denies. A
// missing Secret is refused with the same message as one that does not list
// consumer.
func (g *Grants) SecretAllowed(ctx context.Context, consumer, namespace, name string) error {
	if consumer != namespace && consumer != oam.SystemDefinitionNamespace {
		// The Namespace says whether it is isolated, so it must be read.
		e := g.lookup(ctx, namespace)
		switch {
		case !e.found && apierrors.IsNotFound(e.read.err):
			return secretNotGranted(consumer)
		case !e.found:
			return e.read.err
		case e.isolated():
			return errIsolated(namespace)
		}
	}
	key := namespace + "/" + name
	g.mu.Lock()
	e, ok := g.secrets[key]
	if ok && g.now().Sub(e.at) >= g.TTL {
		ok = false
	}
	g.mu.Unlock()
	if !ok {
		var r client.Reader
		if g.Reader != nil {
			r = g.Reader()
		}
		if r == nil {
			return errors.New("no client to read the Secret's grant with")
		}
		meta := &metav1.PartialObjectMetadata{}
		meta.SetGroupVersionKind(corev1.SchemeGroupVersion.WithKind("Secret"))
		if err := r.Get(multicluster.WithCluster(ctx, multicluster.Local), client.ObjectKey{Namespace: namespace, Name: name}, meta); err != nil {
			// Not cached, so a transient error does not stick, and a Secret
			// created later is seen.
			if apierrors.IsNotFound(err) {
				klog.V(4).InfoS("Secret grant denied: the Secret does not exist", "secret", key, "consumer", consumer)
				return secretNotGranted(consumer)
			}
			return errors.Wrap(err, "cannot read the Secret's grant")
		}
		e = secretGrantEntry{from: map[string]bool{}, at: g.now()}
		for ns := range strings.SplitSeq(meta.GetAnnotations()[AnnotationReadableFrom], ",") {
			if ns = strings.TrimSpace(ns); ns != "" && ns != "*" {
				e.from[ns] = true
			}
		}
		g.mu.Lock()
		if g.secrets == nil || len(g.secrets) > 10000 {
			g.secrets = map[string]secretGrantEntry{}
		}
		g.secrets[key] = e
		g.mu.Unlock()
	}
	if !e.from[consumer] {
		klog.V(4).InfoS("Secret grant denied: its annotation does not list the namespace", "secret", key, "consumer", consumer,
			"annotation", AnnotationReadableFrom)
		return secretNotGranted(consumer)
	}
	return nil
}

// secretNotGranted is the refusal of a Secret that is missing or does not
// list consumer. The two read the same, so a refusal does not tell which
// Secrets exist in a namespace that granted nothing; the log at V(4) says
// which it was.
func secretNotGranted(consumer string) error {
	return errors.Errorf("the Secret does not exist or its %s annotation does not list namespace %s", AnnotationReadableFrom, consumer)
}

func describeGK(gk schema.GroupKind) string {
	if gk.Group == "" {
		return gk.Kind
	}
	return gk.Kind + "." + gk.Group
}

// grantHint is how what was refused can be granted.
func grantHint(access Access, consumer, target string) string {
	key, field := AnnotationReadableFrom, "readableBy"
	if access == Write {
		key, field = AnnotationWritableFrom, "writableBy"
	}
	return fmt.Sprintf("an administrator can grant it with the annotation %s: %q on Namespace %s or a namespace-access rule, "+
		"or Namespace %s can share it with a namespace-sharing Config (%s)", key, consumer, target, target, field)
}
