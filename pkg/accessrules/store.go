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

package accessrules

import (
	"context"
	"sync"
	"time"

	"github.com/kubevela/pkg/multicluster"
	"github.com/prometheus/client_golang/prometheus"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	ctrlmetrics "sigs.k8s.io/controller-runtime/pkg/metrics"

	configv1alpha1 "github.com/oam-dev/kubevela/apis/config.oam.dev/v1alpha1"
	apitypes "github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/oam/renderscope"
)

// grantsTotal counts the uses of rules that ask for a report.
var grantsTotal = prometheus.NewCounterVec(prometheus.CounterOpts{
	Name: "kubevela_access_rule_grants_total",
	Help: "Accesses allowed by an access rule that sets report: true, by Config, rule and access.",
}, []string{"config", "rule", "access"})

func init() {
	ctrlmetrics.Registry.MustRegister(grantsTotal)
}

// Default is the Store the controller installed, nil elsewhere (the CLI, most
// tests); a nil Store grants nothing.
var Default *Store

// Store reads the access-rule Configs and answers from them. The Configs are
// listed at most once per TTL, and only a Config whose resourceVersion changed
// is parsed again, so a check is a walk over rules held in memory.
type Store struct {
	reader   func() client.Reader
	ttl      time.Duration
	recorder record.EventRecorder
	now      func() time.Time

	mu       sync.Mutex
	set      *Set
	builtAt  time.Time
	listedAt time.Time
	parsed   map[types.NamespacedName]parsedConfig
	reported map[string]time.Time
	warned   map[string]bool
}

type parsedConfig struct {
	uid  types.UID
	rv   string
	part *Part
}

// NewStore returns a Store listing Configs with reader every ttl, and
// recording Events with recorder when it is not nil.
func NewStore(reader func() client.Reader, ttl time.Duration, recorder record.EventRecorder) *Store {
	return &Store{reader: reader, ttl: ttl, recorder: recorder, now: time.Now,
		parsed: map[types.NamespacedName]parsedConfig{}, reported: map[string]time.Time{}, warned: map[string]bool{}}
}

// templateOf returns the access-rule template cfg is made from, or "".
func templateOf(cfg *configv1alpha1.Config) string {
	ref := cfg.Spec.TemplateRef
	if ref == nil || !IsTemplate(ref.Name) {
		return ""
	}
	ns := ref.Namespace
	if ns == "" {
		ns = apitypes.DefaultKubeVelaNS
	}
	if ns != oam.SystemDefinitionNamespace {
		return ""
	}
	return ref.Name
}

// maxStale is how long the last rules stand while the Configs cannot be
// listed. Past it there are no rules, which grant nothing.
const maxStale = 5 * time.Minute

// Rules returns the current rules, listing the Configs again when the last
// list is older than the TTL. A list that fails keeps the last rules for up
// to maxStale.
func (s *Store) Rules(ctx context.Context) *Set {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.builtAt.IsZero() && s.now().Sub(s.builtAt) < s.ttl {
		return s.set
	}
	var r client.Reader
	if s.reader != nil {
		r = s.reader()
	}
	if r == nil {
		return s.set
	}
	list := &configv1alpha1.ConfigList{}
	// Rules are the hub's, whichever cluster the check is for: the client
	// follows a cluster named in the context.
	if err := r.List(multicluster.WithCluster(ctx, multicluster.Local), list); err != nil {
		if !meta.IsNoMatchError(err) {
			// Without the Config kind there are no rules to read.
			klog.ErrorS(err, "Cannot list Configs for access rules; keeping the last rules", "listedAt", s.listedAt)
		}
		s.builtAt = s.now()
		if s.set != nil && s.now().Sub(s.listedAt) >= maxStale {
			klog.ErrorS(err, "Access rules dropped: the Configs have not been listed since", "listedAt", s.listedAt)
			s.set, s.parsed = nil, map[types.NamespacedName]parsedConfig{}
		}
		return s.set
	}
	s.listedAt = s.now()
	seen := map[types.NamespacedName]bool{}
	var parts []*Part
	for i := range list.Items {
		cfg := &list.Items[i]
		template := templateOf(cfg)
		if template == "" || cfg.DeletionTimestamp != nil {
			continue
		}
		key := client.ObjectKeyFromObject(cfg)
		seen[key] = true
		p, ok := s.parsed[key]
		if !ok || p.uid != cfg.UID || p.rv != cfg.ResourceVersion {
			p = parsedConfig{uid: cfg.UID, rv: cfg.ResourceVersion, part: s.parse(ctx, cfg, template)}
			s.parsed[key] = p
		}
		parts = append(parts, p.part)
	}
	for key := range s.parsed {
		if !seen[key] {
			delete(s.parsed, key)
		}
	}
	// A use last reported reportEvery ago is due again, as one never reported is.
	for key, at := range s.reported {
		if s.now().Sub(at) >= reportEvery {
			delete(s.reported, key)
		}
	}
	s.set = NewSet(parts...)
	s.builtAt = s.now()
	s.warnExpired(ctx, list)
	return s.set
}

// parse reads one Config. One that does not parse grants nothing, with a
// Warning Event on it and a log line; admission refuses such a Config, so
// this is one written while the webhook was off, or with an older one. A
// namespace-access Config in vela-system may limit sharing, so one there that
// does not parse turns sharing off: a limit fails closed.
func (s *Store) parse(ctx context.Context, cfg *configv1alpha1.Config, template string) *Part {
	broken := func(msg string) *Part {
		if template != TemplateNamespaceAccess || cfg.Namespace != oam.SystemDefinitionNamespace {
			s.warn(ctx, cfg, msg)
			return nil
		}
		s.warn(ctx, cfg, msg+"; namespace-sharing is off until it is fixed")
		off := limit{set: true}
		return &Part{limits: []limit{off}, configLimits: []limit{off}}
	}
	if cfg.Spec.PropertiesFrom != nil {
		return broken("takes its rules from spec.properties only; spec.propertiesFrom is ignored, so it grants nothing")
	}
	var raw []byte
	if cfg.Spec.Properties != nil {
		raw = cfg.Spec.Properties.Raw
	}
	p, err := Parse(cfg.Namespace, cfg.Name, template, raw)
	if err != nil {
		return broken("grants nothing: " + err.Error())
	}
	return p
}

func (s *Store) warn(ctx context.Context, cfg *configv1alpha1.Config, msg string) {
	klog.FromContext(ctx).Info("Access-rule Config "+msg, "config", klog.KObj(cfg))
	if s.recorder != nil {
		s.recorder.Event(cfg, corev1.EventTypeWarning, "AccessRuleIgnored", msg)
	}
}

// warnExpired records a Warning Event on the Config of a rule that has
// expired, once each time it expires.
func (s *Store) warnExpired(ctx context.Context, list *configv1alpha1.ConfigList) {
	expired := map[string]bool{}
	for _, src := range s.set.Expired(s.now()) {
		expired[src.Config+"/"+src.Rule] = true
	}
	for key := range s.warned {
		if !expired[key] {
			delete(s.warned, key)
		}
	}
	for _, src := range s.set.Expired(s.now()) {
		key := src.Config + "/" + src.Rule
		if s.warned[key] {
			continue
		}
		s.warned[key] = true
		for i := range list.Items {
			cfg := &list.Items[i]
			if cfg.Namespace+"/"+cfg.Name == src.Config {
				s.warn(ctx, cfg, "rule "+src.Rule+" has expired and is ignored")
			}
		}
	}
}

// reportEvery is how often one rule's use is logged and recorded as an Event.
// Every use is counted.
const reportEvery = time.Minute

// used reports a use of src when it asks for that.
func (s *Store) used(ctx context.Context, src *Source, access, detail string) {
	if src == nil || !src.Report {
		return
	}
	grantsTotal.WithLabelValues(src.Config, src.Rule, access).Inc()
	key := src.Config + "/" + src.Rule + "/" + access
	s.mu.Lock()
	last, ok := s.reported[key]
	due := !ok || s.now().Sub(last) >= reportEvery
	if due {
		s.reported[key] = s.now()
	}
	s.mu.Unlock()
	if !due {
		return
	}
	klog.FromContext(ctx).Info("Access rule allowed an access", "config", src.Config, "rule", src.Rule, "access", access, "detail", detail)
	if s.recorder != nil {
		cfg := &configv1alpha1.Config{}
		cfg.Namespace, cfg.Name = splitKey(src.Config)
		cfg.SetGroupVersionKind(configv1alpha1.ConfigGroupVersionKind)
		s.recorder.Eventf(cfg, corev1.EventTypeNormal, "AccessRuleUsed", "rule %s allowed %s: %s", src.Rule, access, detail)
	}
}

func splitKey(key string) (string, string) {
	for i := 0; i < len(key); i++ {
		if key[i] == '/' {
			return key[:i], key[i+1:]
		}
	}
	return "", key
}

func describeGK(gk schema.GroupKind) string {
	if gk.Group == "" {
		return gk.Kind
	}
	return gk.Kind + "." + gk.Group
}

// SelectorLabels returns the label keys the current rules match namespaces on.
func (s *Store) SelectorLabels(ctx context.Context) map[string]bool {
	return s.Rules(ctx).SelectorLabels()
}

// CrossNamespace reports whether a rule lets an Application in consumer read
// or write objects of gk in target. It is renderscope.RuleGrants.
func (s *Store) CrossNamespace(ctx context.Context, access renderscope.Access, consumer, target renderscope.Namespace, gk schema.GroupKind) bool {
	src := s.Rules(ctx).CrossNamespace(s.clock(), access, consumer, target, gk)
	s.used(ctx, src, string(access), describeGK(gk)+" in "+target.Name+" for "+consumer.Name)
	return src != nil
}

// ClusterScoped reports whether a rule lets an Application in app read or
// write cluster-scoped objects of gk. It is renderscope.RuleGrants.
func (s *Store) ClusterScoped(ctx context.Context, access renderscope.Access, app renderscope.Namespace, gk schema.GroupKind) bool {
	src := s.Rules(ctx).ClusterScoped(s.clock(), access, app, gk)
	s.used(ctx, src, string(access), "cluster-scoped "+describeGK(gk)+" for "+app.Name)
	return src != nil
}

// RefObjects reports whether a rule lets a ref-objects component of an
// Application in app refer to cluster-scoped objects of gk.
func (s *Store) RefObjects(ctx context.Context, app renderscope.Namespace, gk schema.GroupKind) bool {
	src := s.Rules(ctx).RefObjects(s.clock(), app, gk)
	s.used(ctx, src, "refObjects", "cluster-scoped "+describeGK(gk)+" for "+app.Name)
	return src != nil
}

// ClusterScopedGained returns a rule that gives target a cluster-scoped kind
// owner does not hold, by a rule or by ownerWrites, its Namespace
// annotation's kinds, or nil: an Application in owner may not create an
// Application in target to gain it.
func (s *Store) ClusterScopedGained(ctx context.Context, owner, target renderscope.Namespace, ownerWrites map[schema.GroupKind]struct{}) *Source {
	return s.Rules(ctx).ClusterScopedGained(s.clock(), owner, target, ownerWrites)
}

// ConfigRead reports whether a rule lets an Application in consumer read the
// Config name, made from template, in target; name is empty for a list.
func (s *Store) ConfigRead(ctx context.Context, consumer, target renderscope.Namespace, template, name string) bool {
	src := s.Rules(ctx).ConfigRead(s.clock(), consumer, target, template, name)
	s.used(ctx, src, "config", "Configs of "+template+" "+name+" in "+target.Name+" for "+consumer.Name)
	return src != nil
}

func (s *Store) clock() time.Time {
	if s == nil || s.now == nil {
		return time.Now()
	}
	return s.now()
}
