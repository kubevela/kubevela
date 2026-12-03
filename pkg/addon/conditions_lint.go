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
	"strings"

	"github.com/Masterminds/semver/v3"

	"github.com/oam-dev/kubevela/pkg/cue/condition"
)

// LintSeverity says whether a lint finding fails the addon's checks.
type LintSeverity string

const (
	// LintError fails addon checks and packaging.
	LintError LintSeverity = "error"
	// LintWarning is reported and passes.
	LintWarning LintSeverity = "warning"
)

// LintFinding is one thing an addon author should fix or look at in
// metadata.cue.
type LintFinding struct {
	Severity LintSeverity `json:"severity"`
	Path     string       `json:"path"`
	Message  string       `json:"message"`
}

// LintConditions checks what loading metadata.cue does not, because an
// enable never needs it: every scenario has an example under which it holds,
// and every scenario is named by an entry.
func LintConditions(ctx context.Context, c *Conditions) []LintFinding {
	if c == nil {
		return nil
	}
	named := map[string]bool{}
	for _, cond := range c.conditionals() {
		for _, s := range cond.Scenarios {
			named[s] = true
		}
	}
	var out []LintFinding
	for _, name := range sortedKeys(c.Scenarios) {
		s := c.Scenarios[name]
		path := "scenarios." + name
		if f, ok := lintExample(ctx, s, path); ok {
			out = append(out, f)
		}
		if s.Hidden && s.Qualifier == "" {
			out = append(out, LintFinding{Severity: LintWarning, Path: path + ".qualifier",
				Message: "a hidden scenario's qualifier says what it adds to its entries, e.g. \"with a Gateway the addon installs\""})
		}
		if !named[name] {
			out = append(out, LintFinding{Severity: LintWarning, Path: path, Message: "no entry names it; if only the template uses it, this is expected"})
		}
	}
	return out
}

func lintExample(ctx context.Context, s Scenario, path string) (LintFinding, bool) {
	if s.Example == nil {
		return LintFinding{Severity: LintError, Path: path, Message: "example is required: a parameter set under which the scenario holds"}, true
	}
	if s.cond == nil {
		return LintFinding{Severity: LintError, Path: path, Message: "the scenario was not parsed from " + MetadataCUEFileName}, true
	}
	holds, err := s.cond.Eval(ctx, condition.Inputs{Parameter: s.Example.Parameter})
	if err != nil {
		var ce *condition.Error
		msg := err.Error()
		if errors.As(err, &ce) {
			msg = ce.Err.Error()
		}
		return LintFinding{Severity: LintError, Path: path + ".example", Message: msg}, true
	}
	if !holds {
		return LintFinding{Severity: LintError, Path: path + ".example", Message: "the scenario does not hold under its example"}, true
	}
	return LintFinding{}, false
}

// conditionals are every entry's scenario reference, in file order.
func (c *Conditions) conditionals() []Conditional {
	var out []Conditional
	for _, d := range c.Dependencies {
		out = append(out, d.Conditional)
	}
	for _, r := range c.Requirements {
		out = append(out, r.Conditional)
	}
	for _, d := range c.Definitions {
		out = append(out, d.Conditional)
	}
	for _, name := range sortedKeys(c.Crates) {
		for _, l := range c.Crates[name].Lines {
			out = append(out, l.Conditional)
		}
	}
	return out
}

// LintAddon lints an addon against itself: the feature gates metadata.yaml
// and requirements declare, metadata.cue's scenarios, as
// LintConditions does, and its definitions entries.
func LintAddon(ctx context.Context, pkg *InstallPackage) ([]LintFinding, error) {
	out := append(lintVersion(pkg), lintFeatureGates(pkg)...)
	c := pkg.Conditions
	if c == nil {
		return out, nil
	}
	if problem := metadataCUEFloor(pkg); problem != "" {
		out = append(out, LintFinding{Severity: LintError, Path: MetadataFileName + ": system.vela", Message: problem})
	}
	out = append(out, LintConditions(ctx, c)...)
	if len(c.Definitions) == 0 {
		return out, nil
	}
	s, err := shippedDefinitions(pkg)
	if err != nil {
		return nil, err
	}
	named := map[string]bool{}
	for _, d := range c.Definitions {
		named[d.Name] = true
	}
	for _, d := range c.Definitions {
		parts := strings.Split(d.Name, "/")
		if len(parts) != 3 || parts[1] == "*" {
			continue
		}
		for _, other := range sortedKeys(s.names) {
			p := strings.Split(other, "/")
			if len(p) != 3 || p[0] != parts[0] || p[2] != parts[2] || other == d.Name || named[other] || named[p[0]+"/"+p[1]+"/*"] {
				continue
			}
			out = append(out, LintFinding{Severity: LintWarning, Path: d.Path, Message: fmt.Sprintf(
				"%s has no entry, so it is always installed, while %s is not; give it an entry, or name %s/*/%s",
				other, d.Name, parts[0], parts[2])})
		}
	}
	return out, nil
}

// newestWithoutMetadataCUE are the newest KubeVela releases that skip
// metadata.cue: the last 1.11, and the last 1.12 pre-release before it.
var newestWithoutMetadataCUE = []*semver.Version{semver.MustParse("1.11.999"), semver.MustParse("1.12.0-alpha.3")}

// firstMetadataCUEPrerelease is the first 1.12.0 pre-release that reads
// metadata.cue.
var firstMetadataCUEPrerelease = semver.MustParse("1.12.0-alpha.4")

// metadataCUEFloor is what is wrong with the system.vela floor of an addon
// with a metadata.cue, empty when it refuses every KubeVela that skips the
// file and installs every entry.
func metadataCUEFloor(pkg *InstallPackage) string {
	if pkg.Conditions == nil {
		return ""
	}
	found := "none"
	if pkg.SystemRequirements != nil && pkg.SystemRequirements.VelaVersion != "" {
		found = pkg.SystemRequirements.VelaVersion
		floor, err := semver.NewConstraint(strings.ReplaceAll(found, "v", " "))
		if err == nil && !floor.Check(newestWithoutMetadataCUE[0]) && !floor.Check(newestWithoutMetadataCUE[1]) {
			return ""
		}
	}
	return fmt.Sprintf("an addon with %s needs vela >=1.12.0, since older KubeVela skips %s; found %s", MetadataCUEFileName, MetadataCUEFileName, found)
}
