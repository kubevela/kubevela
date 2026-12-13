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

// Package scopecatalog records, for the hub and every managed cluster,
// which resource kinds are namespaced and which are cluster-scoped.
//
// A rendered object names its kind but not its scope, and the hub's own
// RESTMapper cannot answer for a kind that exists only on a managed cluster.
// The catalogue asks each cluster through cluster-gateway, keeps the answer
// in memory for the checks that need it, and writes it to one ConfigMap per
// cluster in the system namespace, where the pre-upgrade script and
// operators can read it. A detached cluster's ConfigMap is removed.
//
// A kind's scope cannot change while its CustomResourceDefinition exists, so
// an entry is kept once seen and replaced only when discovery reports it
// under a different CRD uid. A kind the catalogue does not know is reported
// as unknown: the caller decides, and dispatch treats it as cluster-scoped.
package scopecatalog

import (
	"context"
	"encoding/json"
	"maps"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubevela/pkg/multicluster"
)

const (
	// ConfigMapPrefix starts the name of every catalogue ConfigMap; the
	// cluster's name follows.
	ConfigMapPrefix = "scope-catalogue-"
	// LabelCatalogue marks a catalogue ConfigMap.
	LabelCatalogue = "app.oam.dev/scope-catalogue"
	// KeyCluster holds the cluster's name.
	KeyCluster = "cluster"
	// KeyKinds holds the kinds as JSON: "Kind.group" (or "Kind" for the core
	// group) to Entry.
	KeyKinds = "kinds.json"
	// KeyUpdated holds when the kinds were last discovered (RFC 3339).
	KeyUpdated = "updated"
)

// Entry is the scope of one kind on one cluster.
type Entry struct {
	Namespaced bool `json:"namespaced"`
	// CRDUID is the uid of the kind's CustomResourceDefinition, empty for a
	// built-in or aggregated kind.
	CRDUID string `json:"crdUID,omitempty"`
}

// Discoverer returns the kinds a cluster serves.
type Discoverer func(ctx context.Context, cluster string) (map[schema.GroupKind]Entry, error)

type clusterKinds struct {
	kinds map[schema.GroupKind]Entry
	// at is when kinds were last discovered; zero when never.
	at time.Time
	// tried is when discovery was last attempted.
	tried time.Time
	// missed is when a lookup of an unknown kind last caused a discovery.
	missed time.Time
}

// Store holds the catalogue of every cluster it has been asked about.
type Store struct {
	discover Discoverer
	// writer writes the ConfigMaps on the hub; nil keeps the catalogue in
	// memory only.
	writer    client.Client
	namespace string

	// Interval is how old a cluster's catalogue may get before a lookup
	// refreshes it, and how often Run refreshes every cluster.
	Interval time.Duration
	// MissInterval is the least time between two refreshes of one cluster
	// caused by a lookup of a kind it does not know.
	MissInterval time.Duration

	mu       sync.Mutex
	clusters map[string]*clusterKinds
	// refreshing serialises the refreshes of one cluster.
	refreshing map[string]*sync.Mutex
	now        func() time.Time
}

// NewStore returns a Store that discovers with discover and writes its
// ConfigMaps with writer into namespace.
func NewStore(discover Discoverer, writer client.Client, namespace string) *Store {
	return &Store{
		discover:     discover,
		writer:       writer,
		namespace:    namespace,
		Interval:     DefaultInterval,
		MissInterval: 30 * time.Second,
		clusters:     map[string]*clusterKinds{},
		refreshing:   map[string]*sync.Mutex{},
		now:          time.Now,
	}
}

// clusterName is the name the catalogue keeps a cluster under: the hub is
// always "local".
func clusterName(cluster string) string {
	if multicluster.IsLocal(cluster) {
		return multicluster.Local
	}
	return cluster
}

// ConfigMapName is the name of cluster's catalogue ConfigMap.
func ConfigMapName(cluster string) string {
	return ConfigMapPrefix + clusterName(cluster)
}

// DefaultInterval is how old a cluster's catalogue may get before it is discovered again.
const DefaultInterval = 10 * time.Minute

// Lookup reports whether gk is namespaced on cluster (empty for the hub),
// and whether the catalogue knows it at all. A cluster seen for the first
// time, or one whose catalogue is older than Interval, is discovered first;
// a kind it does not know causes one more discovery, at most once per
// MissInterval.
func (s *Store) Lookup(ctx context.Context, cluster string, gk schema.GroupKind) (namespaced, known bool) {
	if ns, ok := builtinScope(gk); ok {
		return ns, true
	}
	cluster = clusterName(cluster)
	now := s.now()

	s.mu.Lock()
	ck := s.clusters[cluster]
	stale := ck == nil || ck.at.IsZero() || now.Sub(ck.at) >= s.interval()
	retry := ck == nil || now.Sub(ck.tried) >= s.MissInterval
	s.mu.Unlock()

	// A discovery that failed is tried again below, as a miss is.
	refreshed := false
	if stale && retry {
		refreshed = s.refresh(ctx, cluster, false) == nil
	}
	if e, ok := s.get(cluster, gk); ok {
		return e.Namespaced, true
	}
	s.mu.Lock()
	ck = s.clusters[cluster]
	retry = ck == nil || ck.missed.IsZero() || s.now().Sub(ck.missed) >= s.MissInterval
	if retry && ck != nil {
		ck.missed = s.now()
	}
	s.mu.Unlock()
	if retry && !refreshed {
		_ = s.refresh(ctx, cluster, false)
		if e, ok := s.get(cluster, gk); ok {
			return e.Namespaced, true
		}
	}
	return false, false
}

// interval is Interval, or DefaultInterval when none is set.
func (s *Store) interval() time.Duration {
	if s.Interval <= 0 {
		return DefaultInterval
	}
	return s.Interval
}

func (s *Store) get(cluster string, gk schema.GroupKind) (Entry, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ck := s.clusters[cluster]
	if ck == nil {
		return Entry{}, false
	}
	e, ok := ck.kinds[gk]
	return e, ok
}

// Refresh discovers cluster's kinds now and writes its ConfigMap. A refresh
// caused by a lookup only updates memory, so replicas that are not the
// leader never write.
func (s *Store) Refresh(ctx context.Context, cluster string) error {
	return s.refresh(ctx, clusterName(cluster), true)
}

func (s *Store) refresh(ctx context.Context, cluster string, write bool) error {
	s.mu.Lock()
	lock := s.refreshing[cluster]
	if lock == nil {
		lock = &sync.Mutex{}
		s.refreshing[cluster] = lock
	}
	ck := s.clusters[cluster]
	if ck == nil {
		ck = &clusterKinds{kinds: map[schema.GroupKind]Entry{}}
		s.clusters[cluster] = ck
	}
	ck.tried = s.now()
	s.mu.Unlock()

	lock.Lock()
	defer lock.Unlock()
	found, err := s.discover(ctx, cluster)
	if err != nil {
		klog.V(4).InfoS("scope catalogue: cannot discover cluster, keeping what was known", "cluster", cluster, "err", err)
		return err
	}

	s.mu.Lock()
	merged := make(map[schema.GroupKind]Entry, len(ck.kinds)+len(found))
	maps.Copy(merged, ck.kinds)
	// A kind's scope is fixed for the life of its CRD: a new entry, one whose
	// CRD was recreated, or one with no CRD uid to compare replaces what was
	// known; the same CRD keeps its scope whatever one discovery reports.
	for gk, e := range found {
		if old, ok := merged[gk]; ok && old.CRDUID != "" && old.CRDUID == e.CRDUID {
			continue
		}
		merged[gk] = e
	}
	ck.kinds = merged
	ck.at = s.now()
	snapshot := make(map[string]Entry, len(merged))
	for gk, e := range merged {
		snapshot[gk.String()] = e
	}
	at := ck.at
	s.mu.Unlock()

	if !write {
		return nil
	}
	return s.write(ctx, cluster, snapshot, at)
}

func (s *Store) write(ctx context.Context, cluster string, kinds map[string]Entry, at time.Time) error {
	if s.writer == nil {
		return nil
	}
	raw, err := json.Marshal(kinds)
	if err != nil {
		return err
	}
	cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{
		Name:      ConfigMapName(cluster),
		Namespace: s.namespace,
		Labels:    map[string]string{LabelCatalogue: "true"},
	}}
	data := map[string]string{KeyCluster: cluster, KeyKinds: string(raw), KeyUpdated: at.UTC().Format(time.RFC3339)}
	hub := multicluster.WithCluster(ctx, multicluster.Local)
	existing := &corev1.ConfigMap{}
	switch err := s.writer.Get(hub, client.ObjectKeyFromObject(cm), existing); {
	case apierrors.IsNotFound(err):
		cm.Data = data
		return s.writer.Create(hub, cm)
	case err != nil:
		return err
	}
	if existing.Labels == nil {
		existing.Labels = map[string]string{}
	}
	existing.Labels[LabelCatalogue] = "true"
	existing.Data = data
	return s.writer.Update(hub, existing)
}

// Run refreshes every cluster list returns, every Interval, until ctx is done,
// and removes the catalogue of a cluster list no longer returns.
func (s *Store) Run(ctx context.Context, list func(context.Context) ([]string, error)) {
	tick := time.NewTicker(s.interval())
	defer tick.Stop()
	for {
		clusters, err := list(ctx)
		if err != nil {
			klog.ErrorS(err, "scope catalogue: cannot list clusters")
		}
		s.forgetUnlisted(ctx, clusters, err)
		for _, cluster := range clusters {
			if ctx.Err() != nil {
				return
			}
			if err := s.Refresh(ctx, cluster); err != nil {
				klog.ErrorS(err, "scope catalogue: cannot refresh cluster", "cluster", cluster)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// forgetUnlisted removes the catalogue, in memory and its ConfigMap, of every
// managed cluster not in clusters: one that has been detached. listErr is the
// error the list returned; a list that failed removes nothing. The hub's
// catalogue is always kept.
func (s *Store) forgetUnlisted(ctx context.Context, clusters []string, listErr error) {
	if listErr != nil {
		return
	}
	keep := map[string]bool{multicluster.Local: true}
	for _, c := range clusters {
		keep[clusterName(c)] = true
	}
	s.mu.Lock()
	for c := range s.clusters {
		if !keep[c] {
			delete(s.clusters, c)
		}
	}
	// A lock a refresh still holds stays, so a later refresh of the cluster waits for it.
	for c, lock := range s.refreshing {
		if !keep[c] && lock.TryLock() {
			delete(s.refreshing, c)
			lock.Unlock()
		}
	}
	s.mu.Unlock()
	if s.writer == nil {
		return
	}
	hub := multicluster.WithCluster(ctx, multicluster.Local)
	cms := &corev1.ConfigMapList{}
	if err := s.writer.List(hub, cms, client.InNamespace(s.namespace), client.MatchingLabels{LabelCatalogue: "true"}); err != nil {
		klog.ErrorS(err, "scope catalogue: cannot list catalogue ConfigMaps to remove detached clusters")
		return
	}
	for i := range cms.Items {
		cm := &cms.Items[i]
		cluster := cm.Data[KeyCluster]
		if cluster == "" || keep[cluster] || cm.Name != ConfigMapName(cluster) {
			continue
		}
		if err := s.writer.Delete(hub, cm); client.IgnoreNotFound(err) != nil {
			klog.ErrorS(err, "scope catalogue: cannot remove the catalogue of a detached cluster", "cluster", cluster)
		}
	}
}

// builtinScope is the scope of the kinds every Kubernetes cluster serves,
// answered without asking the cluster.
func builtinScope(gk schema.GroupKind) (namespaced, known bool) {
	if ns, ok := builtins[schema.GroupKind{Group: strings.ToLower(gk.Group), Kind: gk.Kind}]; ok {
		return ns, true
	}
	return false, false
}

var builtins = map[schema.GroupKind]bool{
	// cluster-scoped
	{Kind: "Namespace"}:        false,
	{Kind: "Node"}:             false,
	{Kind: "PersistentVolume"}: false,
	{Kind: "ComponentStatus"}:  false,
	{Group: "rbac.authorization.k8s.io", Kind: "ClusterRole"}:                         false,
	{Group: "rbac.authorization.k8s.io", Kind: "ClusterRoleBinding"}:                  false,
	{Group: "apiextensions.k8s.io", Kind: "CustomResourceDefinition"}:                 false,
	{Group: "apiregistration.k8s.io", Kind: "APIService"}:                             false,
	{Group: "admissionregistration.k8s.io", Kind: "MutatingWebhookConfiguration"}:     false,
	{Group: "admissionregistration.k8s.io", Kind: "ValidatingWebhookConfiguration"}:   false,
	{Group: "admissionregistration.k8s.io", Kind: "ValidatingAdmissionPolicy"}:        false,
	{Group: "admissionregistration.k8s.io", Kind: "ValidatingAdmissionPolicyBinding"}: false,
	{Group: "storage.k8s.io", Kind: "StorageClass"}:                                   false,
	{Group: "storage.k8s.io", Kind: "CSIDriver"}:                                      false,
	{Group: "storage.k8s.io", Kind: "CSINode"}:                                        false,
	{Group: "storage.k8s.io", Kind: "VolumeAttachment"}:                               false,
	{Group: "scheduling.k8s.io", Kind: "PriorityClass"}:                               false,
	{Group: "node.k8s.io", Kind: "RuntimeClass"}:                                      false,
	{Group: "networking.k8s.io", Kind: "IngressClass"}:                                false,
	{Group: "certificates.k8s.io", Kind: "CertificateSigningRequest"}:                 false,
	{Group: "flowcontrol.apiserver.k8s.io", Kind: "FlowSchema"}:                       false,
	{Group: "flowcontrol.apiserver.k8s.io", Kind: "PriorityLevelConfiguration"}:       false,
	{Group: "core.oam.dev", Kind: "ResourceTracker"}:                                  false,
	// namespaced
	{Kind: "ConfigMap"}:                                       true,
	{Kind: "Secret"}:                                          true,
	{Kind: "Service"}:                                         true,
	{Kind: "ServiceAccount"}:                                  true,
	{Kind: "Pod"}:                                             true,
	{Kind: "PersistentVolumeClaim"}:                           true,
	{Kind: "Endpoints"}:                                       true,
	{Kind: "Event"}:                                           true,
	{Kind: "LimitRange"}:                                      true,
	{Kind: "ResourceQuota"}:                                   true,
	{Kind: "ReplicationController"}:                           true,
	{Group: "apps", Kind: "Deployment"}:                       true,
	{Group: "apps", Kind: "StatefulSet"}:                      true,
	{Group: "apps", Kind: "DaemonSet"}:                        true,
	{Group: "apps", Kind: "ReplicaSet"}:                       true,
	{Group: "apps", Kind: "ControllerRevision"}:               true,
	{Group: "batch", Kind: "Job"}:                             true,
	{Group: "batch", Kind: "CronJob"}:                         true,
	{Group: "autoscaling", Kind: "HorizontalPodAutoscaler"}:   true,
	{Group: "policy", Kind: "PodDisruptionBudget"}:            true,
	{Group: "networking.k8s.io", Kind: "Ingress"}:             true,
	{Group: "networking.k8s.io", Kind: "NetworkPolicy"}:       true,
	{Group: "discovery.k8s.io", Kind: "EndpointSlice"}:        true,
	{Group: "coordination.k8s.io", Kind: "Lease"}:             true,
	{Group: "rbac.authorization.k8s.io", Kind: "Role"}:        true,
	{Group: "rbac.authorization.k8s.io", Kind: "RoleBinding"}: true,
	{Group: "core.oam.dev", Kind: "Application"}:              true,
	{Group: "core.oam.dev", Kind: "ApplicationRevision"}:      true,
}

// Default is the catalogue vela-core's checks consult. It is nil until the
// controller sets it up, and callers treat nil as "nothing known".
var Default *Store

// Runnable refreshes every cluster on the leader, writing the ConfigMaps.
type Runnable struct {
	Store *Store
	// List returns the clusters to refresh, the hub included.
	List func(context.Context) ([]string, error)
}

// Start runs the refreshes until ctx is done.
func (r Runnable) Start(ctx context.Context) error {
	r.Store.Run(ctx, r.List)
	return nil
}

// NeedLeaderElection makes only the leader write the ConfigMaps.
func (r Runnable) NeedLeaderElection() bool { return true }
