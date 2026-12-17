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

package addon

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/Masterminds/semver/v3"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	k8stypes "k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	velatypes "github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/cue/condition"
	"github.com/oam-dev/kubevela/pkg/oam"
	addonutil "github.com/oam-dev/kubevela/pkg/utils/addon"
	"github.com/oam-dev/kubevela/pkg/utils/helm"
)

// MoveKind is the kind of version change an upgrade makes.
type MoveKind string

const (
	// MoveNone is no change of version.
	MoveNone MoveKind = ""
	// MovePatch is a higher patch in the same minor.
	MovePatch MoveKind = "patch"
	// MoveMinor is the next minor in the same major.
	MoveMinor MoveKind = "minor"
	// MoveSkipMinor is a minor more than one up in the same major.
	MoveSkipMinor MoveKind = "skipMinor"
	// MoveMajor is a higher major.
	MoveMajor MoveKind = "major"
	// MovePatchDowngrade is a lower patch in the same minor.
	MovePatchDowngrade MoveKind = "patchDowngrade"
	// MoveDowngrade is a lower minor or major.
	MoveDowngrade MoveKind = "downgrade"
)

var moveDescriptions = map[MoveKind]string{
	MovePatch:          "a patch upgrade",
	MoveMinor:          "one minor version up",
	MoveSkipMinor:      "an upgrade that skips a minor version",
	MoveMajor:          "a major version upgrade",
	MovePatchDowngrade: "a patch downgrade",
	MoveDowngrade:      "a downgrade",
}

const (
	ruleAllow = "allow"
	ruleDeny  = "deny"
)

// UpgradeRules are an addon's metadata.cue upgrades: which version changes
// an upgrade may make. Every kind of move is allowed unless the addon says
// otherwise.
type UpgradeRules struct {
	// Version is the parameter path compared, such as ["version"]; empty
	// compares the addon's own version.
	Version  []string            `json:"version,omitempty"`
	Defaults map[MoveKind]string `json:"defaults,omitempty"`
	Allow    []UpgradeRule       `json:"allow,omitempty"`
	Deny     []UpgradeRule       `json:"deny,omitempty"`
	Breaking []BreakingBoundary  `json:"breaking,omitempty"`
	// Chart is where the compared parameter's published versions are
	// listed: a Helm chart repository and chart name.
	Chart *UpgradeChart `json:"chart,omitempty"`
}

// UpgradeChart names a chart in a Helm chart repository.
type UpgradeChart struct {
	Repo string `json:"repo"`
	Name string `json:"name"`
}

// UpgradeRule permits or refuses a move from a version in From to one in
// To, both semver ranges.
type UpgradeRule struct {
	From   string `json:"from"`
	To     string `json:"to"`
	Reason string `json:"reason"`
}

// BreakingBoundary is an allowed move that still needs acknowledging by
// name.
type BreakingBoundary struct {
	Name    string `json:"name"`
	From    string `json:"from"`
	To      string `json:"to"`
	Message string `json:"message"`
}

// UpgradeDecision is what the rules say of one move.
type UpgradeDecision struct {
	Kind    MoveKind
	Allowed bool
	// Reason is the matching entry's reason, else the move's description.
	Reason string
	// Unacknowledged are the breaking boundaries the move crosses that were
	// not acknowledged.
	Unacknowledged []BreakingBoundary
}

func readUpgrades(data map[string]any, version []string, fail failFunc) (*UpgradeRules, error) {
	raw, ok := data["upgrades"]
	if !ok {
		if version != nil {
			return nil, fail("upgrades.version is set without upgrades")
		}
		return nil, nil
	}
	m, ok := raw.(map[string]any)
	if !ok {
		return nil, fail("upgrades must be a struct")
	}
	u := &UpgradeRules{Version: version, Defaults: map[MoveKind]string{}}
	for kind := range moveDescriptions {
		u.Defaults[kind] = ruleAllow
	}
	for _, k := range sortedKeys(m) {
		switch k {
		case "version":
			if version == nil {
				return nil, fail("upgrades.version names a parameter, such as parameter.version")
			}
		case "defaults":
			defaults, ok := m[k].(map[string]any)
			if !ok {
				return nil, fail("upgrades.defaults must be a struct")
			}
			for _, kind := range sortedKeys(defaults) {
				if _, known := moveDescriptions[MoveKind(kind)]; !known {
					return nil, fail("upgrades.defaults.%s is not a kind of move; they are downgrade, major, minor, patch, patchDowngrade, skipMinor", kind)
				}
				v, _ := defaults[kind].(string)
				if v != ruleAllow && v != ruleDeny {
					return nil, fail("upgrades.defaults.%s must be \"allow\" or \"deny\"", kind)
				}
				u.Defaults[MoveKind(kind)] = v
			}
		case "allow", "deny":
			rules, err := readUpgradeRules(k, m[k], fail)
			if err != nil {
				return nil, err
			}
			if k == "allow" {
				u.Allow = rules
			} else {
				u.Deny = rules
			}
		case "breaking":
			list, ok := m[k].([]any)
			if !ok {
				return nil, fail("upgrades.breaking must be a list")
			}
			seen := map[string]bool{}
			for i, e := range list {
				path := fmt.Sprintf("upgrades.breaking[%d]", i)
				f, err := stringFields(path, e, []string{"name", "from", "to", "message"}, fail)
				if err != nil {
					return nil, err
				}
				if errs := validation.IsDNS1123Label(f["name"]); len(errs) > 0 {
					return nil, fail("%s.name %q: %s", path, f["name"], strings.Join(errs, "; "))
				}
				if seen[f["name"]] {
					return nil, fail("%s.name %q is used twice", path, f["name"])
				}
				seen[f["name"]] = true
				if err := checkRanges(path, f["from"], f["to"], fail); err != nil {
					return nil, err
				}
				u.Breaking = append(u.Breaking, BreakingBoundary{Name: f["name"], From: f["from"], To: f["to"], Message: f["message"]})
			}
		case "chart":
			if version == nil {
				return nil, fail("upgrades.chart lists the versions of a parameter; set upgrades.version to it")
			}
			f, err := stringFields("upgrades.chart", m[k], []string{"repo", "name"}, fail)
			if err != nil {
				return nil, err
			}
			u.Chart = &UpgradeChart{Repo: f["repo"], Name: f["name"]}
		default:
			return nil, fail("upgrades.%s is not an upgrades field", k)
		}
	}
	return u, nil
}

func readUpgradeRules(key string, raw any, fail failFunc) ([]UpgradeRule, error) {
	list, ok := raw.([]any)
	if !ok {
		return nil, fail("upgrades.%s must be a list", key)
	}
	var out []UpgradeRule
	for i, e := range list {
		path := fmt.Sprintf("upgrades.%s[%d]", key, i)
		f, err := stringFields(path, e, []string{"from", "to", "reason"}, fail)
		if err != nil {
			return nil, err
		}
		if err := checkRanges(path, f["from"], f["to"], fail); err != nil {
			return nil, err
		}
		out = append(out, UpgradeRule{From: f["from"], To: f["to"], Reason: f["reason"]})
	}
	return out, nil
}

// stringFields reads a struct of exactly the named, non-empty strings.
func stringFields(path string, raw any, names []string, fail failFunc) (map[string]string, error) {
	m, ok := raw.(map[string]any)
	if !ok {
		return nil, fail("%s must be a struct", path)
	}
	out := map[string]string{}
	for _, n := range names {
		s, _ := m[n].(string)
		if s == "" {
			return nil, fail("%s.%s is required", path, n)
		}
		out[n] = s
	}
	for _, k := range sortedKeys(m) {
		if _, ok := out[k]; !ok {
			return nil, fail("%s.%s is not allowed; it takes %s", path, k, strings.Join(names, ", "))
		}
	}
	return out, nil
}

func checkRanges(path, from, to string, fail failFunc) error {
	for field, r := range map[string]string{"from": from, "to": to} {
		if _, err := semver.NewConstraint(r); err != nil {
			return fail("%s.%s %q is not a version range: %v", path, field, r, err)
		}
	}
	return nil
}

func inRange(r string, v *semver.Version) bool {
	c, err := semver.NewConstraint(r)
	return err == nil && c.Check(v)
}

// classify returns the kind of move from one version to another.
func classify(from, to *semver.Version) MoveKind {
	switch c := to.Compare(from); {
	case c == 0:
		return MoveNone
	case c > 0:
		switch {
		case to.Major() > from.Major():
			return MoveMajor
		case to.Minor() == from.Minor():
			return MovePatch
		case to.Minor() == from.Minor()+1:
			return MoveMinor
		default:
			return MoveSkipMinor
		}
	default:
		if to.Major() == from.Major() && to.Minor() == from.Minor() {
			return MovePatchDowngrade
		}
		return MoveDowngrade
	}
}

// Decide says whether a move from one concrete version to another is
// allowed: a matching deny entry refuses, else a matching allow entry
// permits, else the default for the kind of move. An allowed move lists the
// breaking boundaries it crosses that acks does not name. Nil rules allow
// everything.
func (u *UpgradeRules) Decide(from, to string, acks []string) (*UpgradeDecision, error) {
	f, err := semver.NewVersion(from)
	if err != nil {
		return nil, fmt.Errorf("installed version %q: %w", from, err)
	}
	t, err := semver.NewVersion(to)
	if err != nil {
		return nil, fmt.Errorf("target version %q: %w", to, err)
	}
	d := &UpgradeDecision{Kind: classify(f, t), Allowed: true}
	d.Reason = moveDescriptions[d.Kind]
	if u == nil || d.Kind == MoveNone {
		return d, nil
	}
	matched := false
	for _, r := range u.Deny {
		if inRange(r.From, f) && inRange(r.To, t) {
			d.Allowed, d.Reason, matched = false, r.Reason, true
			break
		}
	}
	if !matched {
		for _, r := range u.Allow {
			if inRange(r.From, f) && inRange(r.To, t) {
				d.Reason, matched = r.Reason, true
				break
			}
		}
	}
	if !matched && u.Defaults[d.Kind] == ruleDeny {
		d.Allowed = false
		d.Reason = moveDescriptions[d.Kind] + " is not allowed"
	}
	if !d.Allowed {
		return d, nil
	}
	acked := map[string]bool{}
	for _, a := range acks {
		acked[a] = true
	}
	for _, b := range u.Breaking {
		if !acked[b.Name] && inRange(b.From, f) && inRange(b.To, t) {
			d.Unacknowledged = append(d.Unacknowledged, b)
		}
	}
	return d, nil
}

// UpgradeHop is one step of a suggested route.
type UpgradeHop struct {
	From, To, Reason string
}

// UpgradeRefusedError is an upgrade the addon's rules refuse, with a route
// through the published versions when one exists.
type UpgradeRefusedError struct {
	Addon, From, To string
	Kind            MoveKind
	Reason          string
	Route           []UpgradeHop
}

func (e *UpgradeRefusedError) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "addon %s cannot upgrade from %s to %s: %s", e.Addon, e.From, e.To, e.Reason)
	if len(e.Route) > 0 {
		var minors []string
		for _, h := range e.Route {
			v := semver.MustParse(h.To)
			minors = append(minors, fmt.Sprintf("%d.%d.x", v.Major(), v.Minor()))
		}
		fmt.Fprintf(&b, "\nUpgrade through: %s", strings.Join(minors, ", then "))
		for _, h := range e.Route {
			fmt.Fprintf(&b, "\n  %s -> %s: %s", h.From, h.To, h.Reason)
		}
	}
	return b.String()
}

// RouteVersions are the versions the suggested route goes through, in order.
func (e *UpgradeRefusedError) RouteVersions() []string {
	var out []string
	for _, h := range e.Route {
		out = append(out, h.To)
	}
	return out
}

// UpgradeNeedsAcknowledgementError is an allowed upgrade that crosses
// breaking boundaries not acknowledged.
type UpgradeNeedsAcknowledgementError struct {
	Addon, From, To string
	Boundaries      []BreakingBoundary
	// Affected are the Applications using a definition the upgrade leaves
	// out.
	Affected []k8stypes.NamespacedName
	// Definitions are the definitions the upgrade leaves out that
	// Applications use, with the Applications using each.
	Definitions []DeprecatedDefinition
}

func (e *UpgradeNeedsAcknowledgementError) Error() string {
	var b strings.Builder
	var flags []string
	for i, bd := range e.Boundaries {
		if i == 0 {
			fmt.Fprintf(&b, "addon %s upgrade from %s to %s crosses %s: %s", e.Addon, e.From, e.To, bd.Name, bd.Message)
		} else {
			fmt.Fprintf(&b, "\nIt also crosses %s: %s", bd.Name, bd.Message)
		}
		flags = append(flags, "--acknowledge "+bd.Name)
	}
	if len(e.Definitions) > 0 {
		b.WriteString("\nIt leaves out definitions these Applications use:")
		for _, d := range e.Definitions {
			names := make([]string, 0, len(d.UsedBy))
			for _, a := range d.UsedBy {
				names = append(names, a.String())
			}
			fmt.Fprintf(&b, "\n  %s %s: used by %s", d.Kind, d.DisplayName(), strings.Join(names, ", "))
		}
	}
	pronoun := "it"
	if len(e.Boundaries) > 1 {
		pronoun = "them"
	}
	fmt.Fprintf(&b, "\nAcknowledge %s to go ahead: %s", pronoun, strings.Join(flags, " "))
	return b.String()
}

// Check refuses an upgrade the rules do not allow, or one that crosses a
// breaking boundary acks does not name. An empty from is a fresh install,
// which the rules do not apply to. published, the versions that can be
// installed, is only read for a route; nil suggests none.
func (u *UpgradeRules) Check(addon, from, to string, acks, published []string) error {
	if u == nil || from == "" {
		return nil
	}
	d, err := u.Decide(from, to, acks)
	if err != nil {
		return fmt.Errorf("addon %s: %w", addon, err)
	}
	if !d.Allowed {
		return &UpgradeRefusedError{Addon: addon, From: from, To: to, Kind: d.Kind, Reason: d.Reason, Route: u.route(from, to, published)}
	}
	if len(d.Unacknowledged) > 0 {
		return &UpgradeNeedsAcknowledgementError{Addon: addon, From: from, To: to, Boundaries: d.Unacknowledged}
	}
	return nil
}

// route is the shortest chain of allowed moves from one version to another
// through the latest patch of each published minor, or nil. Breaking
// boundaries along it are left to each hop's own upgrade.
func (u *UpgradeRules) route(from, to string, published []string) []UpgradeHop {
	f, ferr := semver.NewVersion(from)
	t, terr := semver.NewVersion(to)
	if ferr != nil || terr != nil || len(published) == 0 {
		return nil
	}
	latest := map[string]*semver.Version{}
	for _, p := range published {
		v, err := semver.NewVersion(p)
		if err != nil || v.Prerelease() != "" {
			continue
		}
		lo, hi := f, t
		if lo.GreaterThan(hi) {
			lo, hi = hi, lo
		}
		if v.LessThan(lo) || v.GreaterThan(hi) {
			continue
		}
		key := fmt.Sprintf("%d.%d", v.Major(), v.Minor())
		if cur, ok := latest[key]; !ok || v.GreaterThan(cur) {
			latest[key] = v
		}
	}
	nodes := []*semver.Version{t}
	for _, v := range latest {
		if !v.Equal(t) && !v.Equal(f) {
			nodes = append(nodes, v)
		}
	}
	sort.Slice(nodes, func(i, j int) bool { return nodes[i].LessThan(nodes[j]) })

	type step struct {
		at   *semver.Version
		hops []UpgradeHop
	}
	visited := map[string]bool{f.String(): true}
	queue := []step{{at: f}}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, n := range nodes {
			if visited[n.String()] {
				continue
			}
			d, err := u.Decide(cur.at.Original(), n.Original(), nil)
			if err != nil || !d.Allowed {
				continue
			}
			hops := append(append([]UpgradeHop{}, cur.hops...), UpgradeHop{From: cur.at.Original(), To: n.Original(), Reason: d.Reason})
			if n.Equal(t) {
				return hops
			}
			visited[n.String()] = true
			queue = append(queue, step{at: n, hops: hops})
		}
	}
	return nil
}

var concreteVersion = regexp.MustCompile(`^v?\d+\.\d+\.\d+(-[0-9A-Za-z.-]+)?(\+[0-9A-Za-z.-]+)?$`)

// ResolveVersion turns a version or a range into the version compared: a
// version as it is, a range as the highest published version it allows.
// With no published versions a range compares as its lower bound, and note
// says so.
func ResolveVersion(value string, published []string) (resolved, note string, err error) {
	if concreteVersion.MatchString(value) {
		return strings.TrimPrefix(value, "v"), "", nil
	}
	c, err := semver.NewConstraint(value)
	if err != nil {
		return "", "", fmt.Errorf("%q is not a version or a version range", value)
	}
	if len(published) > 0 {
		var best *semver.Version
		for _, p := range published {
			v, err := semver.NewVersion(p)
			if err == nil && c.Check(v) && (best == nil || v.GreaterThan(best)) {
				best = v
			}
		}
		if best != nil {
			return best.String(), "", nil
		}
		return "", "", fmt.Errorf("no published version is in %s", value)
	}
	lower, err := lowerBound(value)
	if err != nil {
		return "", "", err
	}
	return lower, fmt.Sprintf("%s compared as %s, its lower bound: the published versions could not be read", value, lower), nil
}

var rangeOperator = regexp.MustCompile(`^(\^|~|>=|=|v)+`)

// lowerBound is the least version a range of one lower-bounded term allows.
func lowerBound(r string) (string, error) {
	term := strings.TrimSpace(r)
	if strings.ContainsAny(term, " ,|<") || strings.HasPrefix(term, ">") && !strings.HasPrefix(term, ">=") {
		return "", fmt.Errorf("range %q has no single lower bound; the published versions are needed to resolve it", r)
	}
	term = rangeOperator.ReplaceAllString(term, "")
	parts := strings.Split(term, ".")
	for len(parts) < 3 {
		parts = append(parts, "0")
	}
	for i, p := range parts {
		if p == "x" || p == "X" || p == "*" {
			parts[i] = "0"
		}
	}
	v, err := semver.NewVersion(strings.Join(parts, "."))
	if err != nil {
		return "", fmt.Errorf("range %q has no single lower bound: %w", r, err)
	}
	return v.String(), nil
}

// UpgradeInputs are what an upgrade brings to the addon's rules.
type UpgradeInputs struct {
	// Acknowledged are the breaking boundaries the user accepts crossing.
	Acknowledged []string
	// AddonVersions lists the addon's versions in its registry, for rules
	// that compare the addon's own version; only read for a route.
	AddonVersions func() []string
	// ChartVersions lists a chart's published versions; nil reads the
	// repository's index.
	ChartVersions func(ctx context.Context, repo, chart string) ([]string, error)
	// RequireInstalledVersion makes an installed addon whose compared version
	// is not recorded an error instead of a note that the rules are skipped.
	RequireInstalledVersion bool
}

// CheckUpgrade applies pkg's upgrade rules to the move from the installed
// addon to pkg with args. It returns the version compared, for the plan to
// record, and a note when a range was compared by its lower bound. A fresh
// install, or an addon with no rules, is not checked.
func CheckUpgrade(ctx context.Context, cli client.Client, pkg *InstallPackage, args map[string]any, in UpgradeInputs) (compared, note string, err error) {
	if pkg.Conditions == nil || pkg.Conditions.Upgrades == nil {
		return "", "", nil
	}
	rules := pkg.Conditions.Upgrades
	published := publishedVersions(ctx, pkg, in)
	value := pkg.Version
	if len(rules.Version) > 0 {
		if value, err = parameterString(pkg, args, rules.Version); err != nil {
			return "", "", err
		}
	}
	if compared, note, err = ResolveVersion(value, published); err != nil {
		return "", "", fmt.Errorf("addon %s: %s: %w", pkg.Name, comparedName(rules), err)
	}
	app := &v1beta1.Application{}
	if err := cli.Get(ctx, client.ObjectKey{Namespace: velatypes.DefaultKubeVelaNS, Name: addonutil.Addon2AppName(pkg.Name)}, app); err != nil {
		if apierrors.IsNotFound(err) {
			return compared, note, nil
		}
		return "", "", fmt.Errorf("read the installed addon %s: %w", pkg.Name, err)
	}
	from := installedVersion(app, rules)
	if from == "" {
		skipped := fmt.Sprintf("the installed %s is not recorded, so the upgrade rules are not applied to this upgrade", comparedName(rules))
		if note != "" {
			skipped = note + "; " + skipped
		}
		if in.RequireInstalledVersion {
			return "", "", errors.New(skipped)
		}
		return compared, skipped, nil
	}
	err = rules.Check(pkg.Name, from, compared, in.Acknowledged, published)
	var refused *UpgradeRefusedError
	var unacked *UpgradeNeedsAcknowledgementError
	switch {
	case errors.As(err, &refused):
		if refused.Route == nil && len(rules.Version) == 0 && in.AddonVersions != nil {
			refused.Route = rules.route(from, compared, in.AddonVersions())
		}
	case errors.As(err, &unacked):
		if unacked.Definitions, err = affectedDefinitions(ctx, cli, pkg); err != nil {
			return "", "", err
		}
		unacked.Affected = affectedApplications(unacked.Definitions)
		return compared, note, unacked
	}
	return compared, note, err
}

// affectedDefinitions are the definitions the installed addon has that pkg's
// plan leaves out or pkg no longer ships, and Applications use: the addon's
// own, then the crate definitions kept while in use.
func affectedDefinitions(ctx context.Context, cli client.Client, pkg *InstallPackage) ([]DeprecatedDefinition, error) {
	if pkg.Plan == nil {
		return nil, nil
	}
	if err := KeepCrateLinesInUse(ctx, cli, pkg); err != nil {
		return nil, err
	}
	rendered, err := RenderDefinitions(pkg, nil)
	if err != nil {
		return nil, err
	}
	up, err := PlanUpgrade(ctx, cli, addonutil.Addon2AppName(pkg.Name), pkg.Plan, rendered)
	if err != nil {
		return nil, err
	}
	var out []DeprecatedDefinition
	for _, d := range append(up.Deprecate, up.CrateDeprecate...) {
		if len(d.UsedBy) > 0 {
			out = append(out, d)
		}
	}
	return out, nil
}

// affectedApplications are the Applications using any of defs, sorted.
func affectedApplications(defs []DeprecatedDefinition) []k8stypes.NamespacedName {
	seen := map[k8stypes.NamespacedName]bool{}
	var out []k8stypes.NamespacedName
	for _, d := range defs {
		for _, a := range d.UsedBy {
			if !seen[a] {
				seen[a] = true
				out = append(out, a)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].String() < out[j].String() })
	return out
}

func comparedName(rules *UpgradeRules) string {
	if len(rules.Version) == 0 {
		return "version"
	}
	return "parameter." + strings.Join(rules.Version, ".")
}

// publishedVersions are the published versions of the compared parameter,
// or nil when they cannot be read or the rules compare the addon's version.
func publishedVersions(ctx context.Context, pkg *InstallPackage, in UpgradeInputs) []string {
	rules := pkg.Conditions.Upgrades
	if len(rules.Version) == 0 {
		return nil
	}
	if rules.Chart == nil {
		return nil
	}
	list := in.ChartVersions
	if list == nil {
		list = chartVersions
	}
	versions, err := list(ctx, rules.Chart.Repo, rules.Chart.Name)
	if err != nil {
		klog.Warningf("addon %s: list the versions of chart %s in %s: %v", pkg.Name, rules.Chart.Name, rules.Chart.Repo, err)
		return nil
	}
	return versions
}

func chartVersions(ctx context.Context, repo, chart string) ([]string, error) {
	index, err := helm.LoadRepoIndex(ctx, repo, &helm.RepoCredential{})
	if err != nil {
		return nil, err
	}
	var out []string
	for _, v := range index.Entries[chart] {
		out = append(out, v.Version)
	}
	return out, nil
}

// installedVersion is the version the installed addon was compared at when
// its workflow last succeeded. Before any success is recorded, rules that
// compare the addon's version read its version label; rules that compare a
// parameter have nothing to read, and return empty.
func installedVersion(app *v1beta1.Application, rules *UpgradeRules) string {
	if v := app.GetAnnotations()[oam.AnnotationAddonInstalledVersion]; v != "" {
		return v
	}
	if len(rules.Version) == 0 {
		return app.GetLabels()[oam.LabelAddonVersion]
	}
	return ""
}

// parameterString is the parameter at path, with args over the defaults.
func parameterString(pkg *InstallPackage, args map[string]any, path []string) (string, error) {
	schema, err := parameterSchema(pkg.Parameters)
	if err != nil {
		return "", fmt.Errorf("addon %s: parameter.cue: %w", pkg.Name, err)
	}
	if args == nil {
		args = map[string]any{}
	}
	v := schema.Unify(condition.EncodeParameters(schema.Context(), args)).LookupPath(cueParameterPath(path))
	if d, ok := v.Default(); ok {
		v = d
	}
	s, err := v.String()
	if err != nil {
		return "", fmt.Errorf("addon %s: parameter.%s has no version: %w", pkg.Name, strings.Join(path, "."), err)
	}
	return s, nil
}

// InstalledParameterVersion resolves the version a parameter-comparing upgrade
// rule compares for an installed addon with args over parameter.cue's defaults,
// resolving a range through the same published versions CheckUpgrade reads.
// Returns "" when pkg has no parameter-comparing upgrade rules.
func InstalledParameterVersion(ctx context.Context, pkg *InstallPackage, args map[string]any, in UpgradeInputs) (string, error) {
	if pkg.Conditions == nil || pkg.Conditions.Upgrades == nil || len(pkg.Conditions.Upgrades.Version) == 0 {
		return "", nil
	}
	value, err := parameterString(pkg, args, pkg.Conditions.Upgrades.Version)
	if err != nil {
		return "", err
	}
	compared, _, err := ResolveVersion(value, publishedVersions(ctx, pkg, in))
	if err != nil {
		return "", fmt.Errorf("addon %s: %s: %w", pkg.Name, comparedName(pkg.Conditions.Upgrades), err)
	}
	return compared, nil
}

// AddonVersionsIn lists an addon's versions in a registry, or nil when the
// registry cannot list them.
func AddonVersionsIn(ctx context.Context, cli client.Client, registryName, addonName string) []string {
	reg, err := NewRegistryDataStore(cli).GetRegistry(ctx, registryName)
	if err != nil || !IsVersionRegistry(reg) {
		return nil
	}
	versioned, err := ToVersionedRegistry(reg)
	if err != nil {
		return nil
	}
	versions, err := versioned.GetAddonAvailableVersion(addonName)
	if err != nil {
		return nil
	}
	out := make([]string, 0, len(versions))
	for _, v := range versions {
		out = append(out, v.Version)
	}
	return out
}
