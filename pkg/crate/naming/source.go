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

package naming

import (
	"fmt"
	"sort"
	"strings"

	"github.com/Masterminds/semver/v3"
	"k8s.io/apimachinery/pkg/util/validation"
)

// AddressFields are the source fields that would name where to fetch from
// directly. They are refused wherever a source is written.
var AddressFields = []string{"oci", "git"}

// registryAddHint is the remedy every refused address names.
const registryAddHint = `vela-core fetches crates and modules only from configured registries; ` +
	`add the location with "vela crate registry add" and name it as registry`

// AddressFieldError refuses a source field that names an address, saying
// where it was written.
func AddressFieldError(field, where string) error {
	return fmt.Errorf("%s in %s names an address; %s", field, where, registryAddHint)
}

// CheckRegistryRef refuses a registry value that is an address rather than
// the name of a configured registry. Empty is the default registry.
func CheckRegistryRef(registry, where string) error {
	if strings.ContainsAny(registry, ":/") {
		return fmt.Errorf("registry %q in %s is an address, not a registry name; %s", registry, where, registryAddHint)
	}
	return nil
}

// CheckCrateName refuses a crate or module name that is not a lowercase DNS
// label, naming where it was written. Crates and modules are published under
// such a name, so no other name can resolve; refusing it here keeps free text
// away from the registry and its errors.
func CheckCrateName(name, where string) error {
	if problems := CrateNameProblems(name); problems != "" {
		return fmt.Errorf("name %q in %s must be a lowercase DNS label: %s", CapName(name), where, problems)
	}
	return nil
}

// CrateNameProblems says why name is not a lowercase DNS label, or "" when it is one.
func CrateNameProblems(name string) string {
	return strings.Join(validation.IsDNS1123Label(name), "; ")
}

// maxNameShown caps how much of a refused name an error repeats: a valid one is
// at most 63 characters.
const maxNameShown = 64

// CapName shortens a refused name to what an error repeats of it.
func CapName(name string) string {
	if len(name) <= maxNameShown {
		return name
	}
	return name[:maxNameShown] + "..."
}

// maxVersionsShown caps how many published versions a failed range names.
const maxVersionsShown = 20

// IsVersionRange reports whether v is a semver range, such as ~1.2.0 or
// ">=1.2.0 <2.0.0", rather than an exact version. A range carries an operator,
// a wildcard or a separator; a bare partial version such as 2.3 is neither,
// and an exact version whose prerelease or build holds an x is not a range.
func IsVersionRange(v string) bool {
	if _, err := semver.StrictNewVersion(v); err == nil {
		return false
	}
	if v == "" || !(strings.ContainsAny(v, "~^<>=*|, ") || strings.Contains(strings.ToLower(v), ".x")) {
		return false
	}
	_, err := semver.NewConstraint(v)
	return err == nil
}

// CheckVersion refuses a version that is neither empty, an exact semver
// version, nor a range, naming where it was written.
func CheckVersion(v, where string) error {
	if v == "" || IsVersionRange(v) {
		return nil
	}
	if _, err := semver.StrictNewVersion(v); err != nil {
		return fmt.Errorf("version %q in %s must be an exact version or a range (~1.2.0, \">=1.2.0 <2.0.0\")", v, where)
	}
	return nil
}

// ResolveRange returns the highest of tags that is an exact semver version
// within rng. With none, the error names the range and the versions seen.
func ResolveRange(rng string, tags []string) (string, error) {
	c, err := semver.NewConstraint(rng)
	if err != nil {
		return "", fmt.Errorf("version range %q: %w", rng, err)
	}
	var best *semver.Version
	bestTag := ""
	seen := map[string]*semver.Version{}
	for _, tag := range tags {
		v, err := semver.StrictNewVersion(tag)
		if err != nil {
			continue
		}
		seen[tag] = v
		if c.Check(v) && (best == nil || v.GreaterThan(best)) {
			best, bestTag = v, tag
		}
	}
	if best != nil {
		return bestTag, nil
	}
	if len(seen) == 0 {
		return "", fmt.Errorf("no published version matches range %q; no versions are published", rng)
	}
	versions := make([]string, 0, len(seen))
	for tag := range seen {
		versions = append(versions, tag)
	}
	sort.Slice(versions, func(i, j int) bool { return seen[versions[i]].LessThan(seen[versions[j]]) })
	shown := strings.Join(versions, ", ")
	if len(versions) > maxVersionsShown {
		shown = strings.Join(versions[len(versions)-maxVersionsShown:], ", ") +
			fmt.Sprintf(" (the highest %d of %d)", maxVersionsShown, len(versions))
	}
	return "", fmt.Errorf("no published version matches range %q; versions seen: %s", rng, shown)
}
