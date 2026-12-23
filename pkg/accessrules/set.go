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
	"time"

	"github.com/pkg/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/oam/renderscope"
)

// Namespace is what the rules see of a namespace.
type Namespace = renderscope.Namespace

// Source is the rule that granted an access.
type Source struct {
	// Config is the Config's namespace/name.
	Config string
	// Rule is the rule's name; empty for a namespace-sharing Config.
	Rule string
	// Report asks for every use to be logged, recorded and counted.
	Report bool
}

type peers struct {
	from   selector
	except kinds
}

func compilePeers(p *Peers, field string) (*peers, error) {
	if p == nil {
		return nil, nil
	}
	from, err := compileSelector(p.Namespaces, field+".namespaces")
	if err != nil {
		return nil, err
	}
	except, err := compileKinds(p.Except, field+".except", true)
	if err != nil {
		return nil, err
	}
	return &peers{from: from, except: except}, nil
}

func (p *peers) covers(consumer Namespace, gk schema.GroupKind) bool {
	return p != nil && p.from.matches(consumer) && !p.except.has(gk)
}

type limit struct {
	set     bool
	enabled bool
	within  *selector
}

func compileLimit(l *SharingLimit, field string) (limit, error) {
	if l == nil {
		return limit{}, nil
	}
	out := limit{set: true, enabled: l.Enabled == nil || *l.Enabled}
	if l.Within != nil {
		w, err := compileSelector(*l.Within, field+".within")
		if err != nil {
			return out, err
		}
		out.within = &w
	}
	return out, nil
}

type namespaceRule struct {
	src         Source
	namespaces  selector
	read, write *peers
	expires     time.Time
}

type configRule struct {
	src        Source
	namespaces selector
	from       selector
	filter     ConfigFilter
	expires    time.Time
}

type clusterRule struct {
	src               Source
	namespaces        selector
	write, read, refs kinds
	expires           time.Time
}

type configShare struct {
	from   selector
	filter ConfigFilter
}

type sharing struct {
	src         Source
	read, write *peers
	configs     []configShare
}

// Part is one Config's rules, parsed and checked.
type Part struct {
	namespaceRules []namespaceRule
	configRules    []configRule
	clusterRules   []clusterRule
	sharing        *sharing
	namespace      string
	limits         []limit
	configLimits   []limit
}

// Parse reads the properties of the Config namespace/name of template. It
// refuses what would grant other than its author meant: an unknown field, a
// selector matching every namespace, a kind it cannot read, an admin template
// outside the system definition namespace.
func Parse(namespace, name, template string, raw []byte) (*Part, error) {
	src := Source{Config: namespace + "/" + name}
	if AdminTemplate(template) && namespace != oam.SystemDefinitionNamespace {
		return nil, errors.Errorf("a %s Config is honoured only in namespace %s", template, oam.SystemDefinitionNamespace)
	}
	if len(raw) == 0 {
		raw = []byte("{}")
	}
	p := &Part{namespace: namespace}
	var err error
	switch template {
	case TemplateNamespaceAccess:
		err = p.parseNamespaceAccess(raw, src)
	case TemplateClusterScopedAccess:
		err = p.parseClusterScopedAccess(raw, src)
	case TemplateNamespaceSharing:
		err = p.parseNamespaceSharing(raw, src)
	default:
		err = errors.Errorf("%s is not an access-rule template", template)
	}
	if err != nil {
		return nil, err
	}
	return p, nil
}

func (p *Part) parseNamespaceAccess(raw []byte, src Source) error {
	var props NamespaceAccess
	if err := strictUnmarshal(raw, &props); err != nil {
		return errors.Wrap(err, "properties")
	}
	seen := map[string]bool{}
	for i, r := range props.Rules {
		field := fieldAt("rules", i)
		c, err := compileCommon(r.Common, field, seen, src)
		if err != nil {
			return err
		}
		if r.ReadableFrom == nil && r.WritableFrom == nil {
			return errors.Errorf("%s: set readableFrom, writableFrom or both", field)
		}
		nr := namespaceRule{src: c.src, namespaces: c.namespaces, expires: c.expires}
		if nr.read, err = compilePeers(r.ReadableFrom, field+".readableFrom"); err != nil {
			return err
		}
		if nr.write, err = compilePeers(r.WritableFrom, field+".writableFrom"); err != nil {
			return err
		}
		p.namespaceRules = append(p.namespaceRules, nr)
	}
	l, err := compileLimit(props.Sharing, "sharing")
	if err != nil {
		return err
	}
	p.limits = append(p.limits, l)
	if props.Configs == nil {
		return nil
	}
	for i, r := range props.Configs.Rules {
		field := fieldAt("configs.rules", i)
		c, err := compileCommon(r.Common, field, seen, src)
		if err != nil {
			return err
		}
		from, err := compileSelector(r.ReadableFrom, field+".readableFrom")
		if err != nil {
			return err
		}
		if err := compileFilter(r.ConfigFilter, field); err != nil {
			return err
		}
		p.configRules = append(p.configRules, configRule{src: c.src, namespaces: c.namespaces, from: from,
			filter: r.ConfigFilter, expires: c.expires})
	}
	l, err = compileLimit(props.Configs.Sharing, "configs.sharing")
	if err != nil {
		return err
	}
	p.configLimits = append(p.configLimits, l)
	return nil
}

func (p *Part) parseClusterScopedAccess(raw []byte, src Source) error {
	var props ClusterScopedAccess
	if err := strictUnmarshal(raw, &props); err != nil {
		return errors.Wrap(err, "properties")
	}
	seen := map[string]bool{}
	for i, r := range props.Rules {
		field := fieldAt("rules", i)
		c, err := compileCommon(r.Common, field, seen, src)
		if err != nil {
			return err
		}
		cr := clusterRule{src: c.src, namespaces: c.namespaces, expires: c.expires}
		if cr.write, err = compileKinds(r.Write, field+".write", false); err != nil {
			return err
		}
		if cr.read, err = compileKinds(r.Read, field+".read", false); err != nil {
			return err
		}
		if cr.refs, err = compileKinds(r.RefObjects, field+".refObjects", false); err != nil {
			return err
		}
		if cr.write.empty() && cr.read.empty() && cr.refs.empty() {
			return errors.Errorf("%s: set write, read, refObjects or several", field)
		}
		p.clusterRules = append(p.clusterRules, cr)
	}
	return nil
}

func (p *Part) parseNamespaceSharing(raw []byte, src Source) error {
	var props NamespaceSharing
	if err := strictUnmarshal(raw, &props); err != nil {
		return errors.Wrap(err, "properties")
	}
	s := &sharing{src: src}
	var err error
	if s.read, err = compilePeers(props.ReadableBy, "readableBy"); err != nil {
		return err
	}
	if s.write, err = compilePeers(props.WritableBy, "writableBy"); err != nil {
		return err
	}
	for i, c := range props.Configs {
		field := fieldAt("configs", i)
		from, err := compileSelector(c.Namespaces, field+".namespaces")
		if err != nil {
			return err
		}
		if err := compileFilter(c.ConfigFilter, field); err != nil {
			return err
		}
		s.configs = append(s.configs, configShare{from: from, filter: c.ConfigFilter})
	}
	p.sharing = s
	return nil
}

type common struct {
	src        Source
	namespaces selector
	expires    time.Time
}

func compileCommon(c Common, field string, seen map[string]bool, src Source) (common, error) {
	if err := checkRuleName(c.Name, field, seen); err != nil {
		return common{}, err
	}
	ns, err := compileSelector(c.Namespaces, field+".namespaces")
	if err != nil {
		return common{}, err
	}
	exp, err := parseExpiry(c.Expires, field+".expires")
	if err != nil {
		return common{}, err
	}
	src.Rule, src.Report = c.Name, c.Report
	return common{src: src, namespaces: ns, expires: exp}, nil
}

// Set is every Config's rules together.
type Set struct {
	namespaceRules []namespaceRule
	configRules    []configRule
	clusterRules   []clusterRule
	sharing        map[string][]*sharing
	limit          limit
	configLimit    limit
}

// NewSet combines parts. Where several namespace-access Configs limit
// sharing, the strictest applies: sharing is off if any turns it off, and a
// namespace must be within every within.
func NewSet(parts ...*Part) *Set {
	s := &Set{sharing: map[string][]*sharing{}, limit: limit{enabled: true}, configLimit: limit{enabled: true}}
	var withins, configWithins []*selector
	for _, p := range parts {
		if p == nil {
			continue
		}
		s.namespaceRules = append(s.namespaceRules, p.namespaceRules...)
		s.configRules = append(s.configRules, p.configRules...)
		s.clusterRules = append(s.clusterRules, p.clusterRules...)
		if p.sharing != nil {
			s.sharing[p.namespace] = append(s.sharing[p.namespace], p.sharing)
		}
		for _, l := range p.limits {
			if l.set && !l.enabled {
				s.limit.enabled = false
			}
			if l.within != nil {
				withins = append(withins, l.within)
			}
		}
		for _, l := range p.configLimits {
			if l.set && !l.enabled {
				s.configLimit.enabled = false
			}
			if l.within != nil {
				configWithins = append(configWithins, l.within)
			}
		}
	}
	s.limit.within = allOf(withins)
	s.configLimit.within = allOf(configWithins)
	return s
}

// SelectorLabels returns the label keys any rule, sharing or limit matches
// namespaces on.
func (s *Set) SelectorLabels() map[string]bool {
	out := map[string]bool{}
	if s == nil {
		return out
	}
	addPeers := func(p *peers) {
		if p != nil {
			p.from.labelKeys(out)
		}
	}
	for i := range s.namespaceRules {
		r := &s.namespaceRules[i]
		r.namespaces.labelKeys(out)
		addPeers(r.read)
		addPeers(r.write)
	}
	for i := range s.configRules {
		s.configRules[i].namespaces.labelKeys(out)
		s.configRules[i].from.labelKeys(out)
	}
	for i := range s.clusterRules {
		s.clusterRules[i].namespaces.labelKeys(out)
	}
	for _, list := range s.sharing {
		for _, sh := range list {
			addPeers(sh.read)
			addPeers(sh.write)
			for i := range sh.configs {
				sh.configs[i].from.labelKeys(out)
			}
		}
	}
	if s.limit.within != nil {
		s.limit.within.labelKeys(out)
	}
	if s.configLimit.within != nil {
		s.configLimit.within.labelKeys(out)
	}
	return out
}

// allOf is a selector matching what every one of sels matches, as a
// predicate wrapped in a selector-shaped value.
func allOf(sels []*selector) *selector {
	if len(sels) == 0 {
		return nil
	}
	if len(sels) == 1 {
		return sels[0]
	}
	return &selector{all: sels}
}

func (l limit) allows(consumer Namespace) bool {
	return l.enabled && (l.within == nil || l.within.matches(consumer))
}

func live(expires, now time.Time) bool { return expires.IsZero() || now.Before(expires) }

// CrossNamespace returns the rule that lets an Application in consumer read
// or write objects of gk in target, or nil. Built-in exclusions (Secrets, and
// for writes RBAC and the like) are the caller's to refuse first.
func (s *Set) CrossNamespace(now time.Time, access renderscope.Access, consumer, target Namespace, gk schema.GroupKind) *Source {
	if s == nil || consumer.Name == target.Name || Isolated(target.Annotations) {
		return nil
	}
	pick := func(read, write *peers) *peers {
		if access == renderscope.Write {
			return write
		}
		return read
	}
	for i := range s.namespaceRules {
		r := &s.namespaceRules[i]
		if live(r.expires, now) && r.namespaces.matches(target) && pick(r.read, r.write).covers(consumer, gk) {
			return &r.src
		}
	}
	if !s.limit.allows(consumer) {
		return nil
	}
	for _, sh := range s.sharing[target.Name] {
		if pick(sh.read, sh.write).covers(consumer, gk) {
			return &sh.src
		}
	}
	return nil
}

// ClusterScoped returns the rule that lets an Application in app read or
// write cluster-scoped objects of gk, or nil.
func (s *Set) ClusterScoped(now time.Time, access renderscope.Access, app Namespace, gk schema.GroupKind) *Source {
	if s == nil {
		return nil
	}
	for i := range s.clusterRules {
		r := &s.clusterRules[i]
		k := r.read
		if access == renderscope.Write {
			k = r.write
		}
		if live(r.expires, now) && r.namespaces.matches(app) && k.has(gk) {
			return &r.src
		}
	}
	return nil
}

// ClusterScopedGained returns a live rule that gives Applications in target
// a cluster-scoped kind, to write, read or refer to, that owner does not
// hold, or nil. ownerWrites are the kinds owner's Namespace annotation lets
// it write.
func (s *Set) ClusterScopedGained(now time.Time, owner, target Namespace, ownerWrites map[schema.GroupKind]struct{}) *Source {
	if s == nil {
		return nil
	}
	var held [3][]kinds // write, read, refs of the rules owner has
	for i := range s.clusterRules {
		r := &s.clusterRules[i]
		if live(r.expires, now) && r.namespaces.matches(owner) {
			held[0] = append(held[0], r.write)
			held[1] = append(held[1], r.read)
			held[2] = append(held[2], r.refs)
		}
	}
	holds := func(which int, gk schema.GroupKind) bool {
		if which == 0 {
			if _, ok := ownerWrites[gk]; ok {
				return true
			}
		}
		for _, k := range held[which] {
			if k.has(gk) {
				return true
			}
		}
		return false
	}
	holdsGroup := func(which int, group string) bool {
		for _, k := range held[which] {
			if k.holdsGroup(group) {
				return true
			}
		}
		return false
	}
	for i := range s.clusterRules {
		r := &s.clusterRules[i]
		if !live(r.expires, now) || !r.namespaces.matches(target) || r.namespaces.matches(owner) {
			continue
		}
		for which, k := range [3]kinds{r.write, r.read, r.refs} {
			for gk := range k.exact {
				if !holds(which, gk) {
					return &r.src
				}
			}
			for _, g := range k.groups {
				if !holdsGroup(which, g) {
					return &r.src
				}
			}
		}
	}
	return nil
}

// RefObjects returns the rule that lets a ref-objects component of an
// Application in app refer to cluster-scoped objects of gk, or nil.
func (s *Set) RefObjects(now time.Time, app Namespace, gk schema.GroupKind) *Source {
	if s == nil {
		return nil
	}
	for i := range s.clusterRules {
		r := &s.clusterRules[i]
		if live(r.expires, now) && r.namespaces.matches(app) && r.refs.has(gk) {
			return &r.src
		}
	}
	return nil
}

// ConfigRead returns the rule that lets an Application in consumer read the
// Config name, made from template, in target, or nil. name is empty for a
// list of template's Configs. Sensitive templates are the caller's to refuse
// first.
func (s *Set) ConfigRead(now time.Time, consumer, target Namespace, template, name string) *Source {
	if s == nil || consumer.Name == target.Name || Isolated(target.Annotations) {
		return nil
	}
	for i := range s.configRules {
		r := &s.configRules[i]
		if live(r.expires, now) && r.namespaces.matches(target) && r.from.matches(consumer) && r.filter.covers(template, name) {
			return &r.src
		}
	}
	if !s.configLimit.allows(consumer) {
		return nil
	}
	for _, sh := range s.sharing[target.Name] {
		for _, c := range sh.configs {
			if c.from.matches(consumer) && c.filter.covers(template, name) {
				return &sh.src
			}
		}
	}
	return nil
}

// Expired returns the rules that have expired by now.
func (s *Set) Expired(now time.Time) []Source {
	if s == nil {
		return nil
	}
	var out []Source
	for _, r := range s.namespaceRules {
		if !live(r.expires, now) {
			out = append(out, r.src)
		}
	}
	for _, r := range s.configRules {
		if !live(r.expires, now) {
			out = append(out, r.src)
		}
	}
	for _, r := range s.clusterRules {
		if !live(r.expires, now) {
			out = append(out, r.src)
		}
	}
	return out
}
