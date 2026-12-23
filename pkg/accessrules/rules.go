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

// Package accessrules reads access rules from Configs of three ConfigTemplates
// the chart ships, and answers whether they grant an Application's namespace
// access the 1.12 confinement would otherwise refuse:
//
//   - namespace-access, written by an administrator in the system definition
//     namespace: reads and writes into other namespaces, the reading of their
//     Configs, and the limits on what tenants may share;
//   - cluster-scoped-access, written by an administrator in the system
//     definition namespace: cluster-scoped kinds an Application may write,
//     read, or refer to from a ref-objects component;
//   - namespace-sharing, written in a tenant's own namespace: who may read or
//     write that namespace's objects, and read its Configs.
//
// Rules only grant, and grants add up with the Namespace annotations and the
// --legacy-* flags. The one exception is the AnnotationIsolated lock on a
// Namespace, which stops every grant into it.
package accessrules

import (
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"strings"
	"time"

	"github.com/pkg/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/oam/renderscope"
)

// The ConfigTemplates access rules are read from.
const (
	TemplateNamespaceAccess     = "namespace-access"
	TemplateClusterScopedAccess = "cluster-scoped-access"
	TemplateNamespaceSharing    = "namespace-sharing"
)

// AnnotationIsolated set to "true" on a Namespace stops every grant into it:
// rules, the namespace's own sharing, its readable-from and writable-from
// annotations, per-Secret grants and the --legacy-cross-namespace-* flags.
// Its own Applications keep what others grant them, and Applications in the
// system definition namespace still reach it. Namespaces are cluster-scoped,
// so only someone who can edit Namespace objects can set it.
const AnnotationIsolated = "app.oam.dev/isolated"

// IsTemplate reports whether name is one of the access-rule templates.
func IsTemplate(name string) bool {
	switch name {
	case TemplateNamespaceAccess, TemplateClusterScopedAccess, TemplateNamespaceSharing:
		return true
	}
	return false
}

// AdminTemplate reports whether name is a template whose Configs are honoured
// only in the system definition namespace.
func AdminTemplate(name string) bool {
	return name == TemplateNamespaceAccess || name == TemplateClusterScopedAccess
}

// Isolated reports whether a Namespace with annotations is locked against
// grants.
func Isolated(annotations map[string]string) bool {
	return renderscope.IsolatedValue(annotations[AnnotationIsolated])
}

// Selector picks namespaces. Both fields must match when both are set; at
// least one must be. The system definition namespace and kube-* namespaces
// are picked only when Names lists them exactly, never by labels or a glob
// alone.
type Selector struct {
	// MatchLabels are labels the namespace must carry, all of them.
	MatchLabels map[string]string `json:"matchLabels,omitempty"`
	// Names are namespace names or globs (team-*); the namespace must match
	// one. A glob with no literal character in it (*, ?*, [a-z]*) is
	// refused.
	Names []string `json:"names,omitempty"`
}

// Peers are the namespaces given access, and the kinds the access leaves out.
type Peers struct {
	Namespaces Selector `json:"namespaces"`
	// Except lists kinds not covered, as Kind.version[.group].
	Except []string `json:"except,omitempty"`
}

// Common are the fields every admin rule has.
type Common struct {
	// Name identifies the rule in logs, Events and the metric.
	Name string `json:"name"`
	// Namespaces are the namespaces the rule applies to.
	Namespaces Selector `json:"namespaces"`
	// Report logs, records an Event on the Config and counts every use.
	Report bool `json:"report,omitempty"`
	// Expires is a date (2027-03-01) or an RFC 3339 time after which the rule
	// is ignored.
	Expires string `json:"expires,omitempty"`
}

// NamespaceRule opens the namespaces it applies to.
type NamespaceRule struct {
	Common       `json:",inline"`
	ReadableFrom *Peers `json:"readableFrom,omitempty"`
	WritableFrom *Peers `json:"writableFrom,omitempty"`
}

// SharingLimit is what an administrator allows tenants to share.
type SharingLimit struct {
	// Enabled defaults to true.
	Enabled *bool `json:"enabled,omitempty"`
	// Within, when set, is the only namespaces tenants may share with.
	Within *Selector `json:"within,omitempty"`
}

// ConfigRule lets namespaces read the Configs of the namespaces it applies to.
type ConfigRule struct {
	Common       `json:",inline"`
	ReadableFrom Selector `json:"readableFrom"`
	ConfigFilter `json:",inline"`
}

// ConfigFilter picks Configs by template or by name. At least one is set; a
// Config matching either is covered.
type ConfigFilter struct {
	Templates []string `json:"templates,omitempty"`
	Configs   []string `json:"configs,omitempty"`
}

// Configs is the namespace-access section on Configs.
type Configs struct {
	Rules   []ConfigRule  `json:"rules,omitempty"`
	Sharing *SharingLimit `json:"sharing,omitempty"`
}

// NamespaceAccess is the properties of a namespace-access Config.
type NamespaceAccess struct {
	Rules   []NamespaceRule `json:"rules,omitempty"`
	Sharing *SharingLimit   `json:"sharing,omitempty"`
	Configs *Configs        `json:"configs,omitempty"`
}

// ClusterScopedRule lets the namespaces it applies to reach cluster-scoped
// kinds. Each entry is Kind.version[.group], or a group pattern *.<group>
// covering every kind in the groups under it (*.aws.upbound.io).
type ClusterScopedRule struct {
	Common     `json:",inline"`
	Write      []string `json:"write,omitempty"`
	Read       []string `json:"read,omitempty"`
	RefObjects []string `json:"refObjects,omitempty"`
}

// ClusterScopedAccess is the properties of a cluster-scoped-access Config.
type ClusterScopedAccess struct {
	Rules []ClusterScopedRule `json:"rules,omitempty"`
}

// ConfigShare lets namespaces read some of this namespace's Configs.
type ConfigShare struct {
	Namespaces   Selector `json:"namespaces"`
	ConfigFilter `json:",inline"`
}

// NamespaceSharing is the properties of a namespace-sharing Config: it opens
// its own namespace, and only that.
type NamespaceSharing struct {
	ReadableBy *Peers        `json:"readableBy,omitempty"`
	WritableBy *Peers        `json:"writableBy,omitempty"`
	Configs    []ConfigShare `json:"configs,omitempty"`
}

// strictUnmarshal decodes raw into out, refusing fields out does not have, so
// a misspelt field is an error rather than a rule that grants less than meant.
// Field names match without regard to case, so two that differ only in case
// are refused too, rather than the last one silently winning.
func strictUnmarshal(raw []byte, out interface{}) error {
	var generic interface{}
	if err := json.Unmarshal(raw, &generic); err != nil {
		return err
	}
	if err := noCaseClash(generic, ""); err != nil {
		return err
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	return dec.Decode(out)
}

// noCaseClash refuses an object in v holding two field names that differ only
// in case. matchLabels holds label keys, which are case-sensitive.
func noCaseClash(v interface{}, path string) error {
	switch v := v.(type) {
	case map[string]interface{}:
		seen := map[string]string{}
		for k, child := range v {
			l := strings.ToLower(k)
			if other, ok := seen[l]; ok {
				return errors.Errorf("%sfields %q and %q differ only in case: set one", path, other, k)
			}
			seen[l] = k
			if l == "matchlabels" {
				continue
			}
			if err := noCaseClash(child, path+k+"."); err != nil {
				return err
			}
		}
	case []interface{}:
		for i, child := range v {
			if err := noCaseClash(child, fmt.Sprintf("%s%d.", path, i)); err != nil {
				return err
			}
		}
	}
	return nil
}

// selector is a validated Selector.
type selector struct {
	labels map[string]string
	exact  map[string]bool
	globs  []string
	// all, when set, replaces the rest: every selector in it must match.
	all []*selector
}

func compileSelector(s Selector, field string) (selector, error) {
	out := selector{labels: s.MatchLabels, exact: map[string]bool{}}
	if len(s.MatchLabels) == 0 && len(s.Names) == 0 {
		return out, errors.Errorf("%s: set matchLabels, names or both", field)
	}
	for k, v := range s.MatchLabels {
		if errs := validation.IsQualifiedName(k); len(errs) > 0 {
			return out, errors.Errorf("%s.matchLabels: %q is not a label key: %s", field, k, strings.Join(errs, "; "))
		}
		if errs := validation.IsValidLabelValue(v); len(errs) > 0 {
			return out, errors.Errorf("%s.matchLabels: %q is not a label value: %s", field, v, strings.Join(errs, "; "))
		}
	}
	for _, n := range s.Names {
		if !strings.ContainsAny(n, "*?[") {
			if errs := validation.IsDNS1123Label(n); len(errs) > 0 {
				return out, errors.Errorf("%s.names: %q is not a namespace name: %s", field, n, strings.Join(errs, "; "))
			}
			out.exact[n] = true
			continue
		}
		if _, err := path.Match(n, ""); err != nil {
			return out, errors.Errorf("%s.names: %q is not a valid glob", field, n)
		}
		if !globHasLiteral(n) {
			return out, errors.Errorf("%s.names: %q matches every namespace; name them, or match on labels", field, n)
		}
		out.globs = append(out.globs, n)
	}
	return out, nil
}

// globHasLiteral reports whether glob, in path.Match syntax, holds a character
// it matches only as itself: outside every bracket expression, plain or
// escaped. Wildcards and bracket expressions, escapes inside them included,
// are not literals.
func globHasLiteral(glob string) bool {
	for i := 0; i < len(glob); i++ {
		switch glob[i] {
		case '*', '?':
		case '\\':
			return i+1 < len(glob)
		case '[':
			for i++; i < len(glob) && glob[i] != ']'; i++ {
				if glob[i] == '\\' {
					i++
				}
			}
		default:
			return true
		}
	}
	return false
}

// systemNamespace reports whether name is matched by its exact name only.
func systemNamespace(name string) bool {
	return name == oam.SystemDefinitionNamespace || strings.HasPrefix(name, "kube-")
}

// labelKeys adds the label keys s matches on to out.
func (s *selector) labelKeys(out map[string]bool) {
	for k := range s.labels {
		out[k] = true
	}
	for _, a := range s.all {
		a.labelKeys(out)
	}
}

// matches reports whether the namespace name with labels is selected.
func (s selector) matches(ns Namespace) bool {
	if len(s.all) > 0 {
		for _, a := range s.all {
			if !a.matches(ns) {
				return false
			}
		}
		return true
	}
	for k, v := range s.labels {
		if got, ok := ns.Labels[k]; !ok || got != v {
			return false
		}
	}
	if s.exact[ns.Name] {
		return true
	}
	if systemNamespace(ns.Name) {
		return false
	}
	if len(s.exact) == 0 && len(s.globs) == 0 {
		return true
	}
	for _, g := range s.globs {
		if ok, _ := path.Match(g, ns.Name); ok {
			return true
		}
	}
	return false
}

// kinds is a validated kind list.
type kinds struct {
	exact  map[schema.GroupKind]struct{}
	groups []string // suffixes, each starting with "."
}

// refusedKinds are never in a rule, each for the reason given: what it holds
// is never another namespace's to read.
var refusedKinds = map[schema.GroupKind]string{
	{Group: "core.oam.dev", Kind: "ResourceTracker"}:        "a ResourceTracker holds every Application's rendered objects, Secrets included",
	{Group: "cluster.core.oam.dev", Kind: "ClusterGateway"}: "a ClusterGateway holds a managed cluster's credentials",
}

// versionSegment is a Kubernetes API version, such as v1 or v2beta1.
var versionSegment = regexp.MustCompile(`^v[0-9]+((alpha|beta)[0-9]+)?$`)

// compileKinds validates a kind list. except is set for a list that only
// narrows a grant, which may name any group.
func compileKinds(list []string, field string, except bool) (kinds, error) {
	out := kinds{exact: map[schema.GroupKind]struct{}{}}
	for _, e := range list {
		e = strings.TrimSpace(e)
		if rest, ok := strings.CutPrefix(e, "*."); ok {
			if strings.Count(rest, ".") < 1 || len(validation.IsDNS1123Subdomain(strings.ToLower(rest))) > 0 {
				return out, errors.Errorf("%s: %q: a group pattern is *. followed by a group of at least two parts (*.aws.upbound.io)", field, e)
			}
			if first, _, _ := strings.Cut(rest, "."); versionSegment.MatchString(first) {
				return out, errors.Errorf("%s: %q: a group pattern names a group, not a version (*.aws.upbound.io)", field, e)
			}
			for _, owned := range ownedGroups {
				if l := strings.ToLower(rest); !except && (l == owned || strings.HasSuffix(l, "."+owned)) {
					return out, errors.Errorf("%s: %q: the groups under %s are Kubernetes' and KubeVela's own (RBAC, admission, core.oam.dev): list their kinds one by one", field, e, owned)
				}
			}
			out.groups = append(out.groups, "."+strings.ToLower(rest))
			continue
		}
		if strings.Contains(e, ",") {
			return out, errors.Errorf("%s: %q: one kind per entry", field, e)
		}
		parsed, err := renderscope.ParseGroupKinds(e)
		if err != nil {
			return out, errors.Wrap(err, field)
		}
		for gk := range parsed {
			if !except {
				for refused, why := range refusedKinds {
					if gk == renderscope.GroupKindKey(refused.Group, refused.Kind) {
						return out, errors.Errorf("%s: %q: %s, so no rule covers it", field, e, why)
					}
				}
			}
			out.exact[gk] = struct{}{}
		}
	}
	return out, nil
}

// ownedGroups are the groups a group pattern may not reach into.
var ownedGroups = []string{"k8s.io", "oam.dev", "kubevela.io"}

// holdsGroup reports whether k covers every group the pattern group (a
// suffix starting with ".") covers.
func (k kinds) holdsGroup(group string) bool {
	for _, g := range k.groups {
		if strings.HasSuffix(group, g) {
			return true
		}
	}
	return false
}

func (k kinds) has(gk schema.GroupKind) bool {
	key := renderscope.GroupKindKey(gk.Group, gk.Kind)
	if _, ok := k.exact[key]; ok {
		return true
	}
	for _, g := range k.groups {
		if strings.HasSuffix(key.Group, g) {
			return true
		}
	}
	return false
}

func (k kinds) empty() bool { return len(k.exact) == 0 && len(k.groups) == 0 }

// parseExpiry reads Expires: a date, which expires at the end of that day in
// UTC, or an RFC 3339 time.
func parseExpiry(s, field string) (time.Time, error) {
	if s == "" {
		return time.Time{}, nil
	}
	t, err := time.Parse(time.DateOnly, s)
	if err == nil {
		t = t.Add(24 * time.Hour)
	} else if t, err = time.Parse(time.RFC3339, s); err != nil {
		return t, errors.Errorf("%s: %q is neither a date (2027-03-01) nor an RFC 3339 time", field, s)
	}
	// The zero time is how a rule with no expiry reads.
	if !t.After(time.Time{}) {
		return t, errors.Errorf("%s: %q is at or before the start of year 1", field, s)
	}
	return t, nil
}

func checkRuleName(name, field string, seen map[string]bool) error {
	if name == "" {
		return errors.Errorf("%s: name is required", field)
	}
	if seen[name] {
		return errors.Errorf("%s: name %q is used twice", field, name)
	}
	seen[name] = true
	return nil
}

func compileFilter(f ConfigFilter, field string) error {
	if len(f.Templates) == 0 && len(f.Configs) == 0 {
		return errors.Errorf("%s: set templates, configs or both", field)
	}
	for _, n := range append(append([]string{}, f.Templates...), f.Configs...) {
		if errs := validation.IsDNS1123Subdomain(n); len(errs) > 0 {
			return errors.Errorf("%s: %q is not a name: %s", field, n, strings.Join(errs, "; "))
		}
	}
	return nil
}

func (f ConfigFilter) covers(template, name string) bool {
	for _, t := range f.Templates {
		if t == template {
			return true
		}
	}
	for _, c := range f.Configs {
		if c == name {
			return true
		}
	}
	return false
}

func fieldAt(base string, i int) string { return fmt.Sprintf("%s[%d]", base, i) }
