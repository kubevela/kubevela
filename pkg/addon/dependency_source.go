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
	"fmt"
	"sort"

	"github.com/Masterminds/semver/v3"
	"github.com/pkg/errors"
	"go.uber.org/multierr"
	"k8s.io/klog/v2"

	"github.com/oam-dev/kubevela/pkg/registry/component"
	"github.com/oam-dev/kubevela/pkg/utils"
)

// A dependency is installed from one registry, at a version that registry
// offers. The addon's own registry is that registry whenever it has the
// dependency. Only when it does not are the other registries considered, each
// with its own versions, so no registry's versions decide what another one
// serves.

// registryListing is what one registry offers.
type registryListing struct {
	reg    *Registry
	own    bool
	addons itemInfoMap
	// unread holds, for the own registry, the dependencies it could not be
	// asked about, with the reason: it may have them.
	unread map[string]error
}

// sourceCandidate is a registry a dependency can come from, at the version it
// would be installed with there.
type sourceCandidate struct {
	from    *registryListing
	version string
}

// listDependencySources lists the addon's own registry and the other
// registries one by one, with the same skip rules as listAvailableAddons. A
// dependency that is not installed and that the own listing lacks, or lists
// with no version that parses, is looked up by name when the own registry can
// list an addon's versions, since its listing may be stale or partial (an OCI
// catalog leaves out v-prefixed tags). Where the own registry could not answer, the
// dependency is recorded as unread rather than as absent.
func listDependencySources(own *Registry, others []Registry, deps []*Dependency, installed itemInfoMap) ([]*registryListing, error) {
	ownAddons, listErr := registryLister{own}.ListAddonInfo()
	if listErr != nil {
		if !isSkippableRegistryError(listErr) {
			return nil, errors.Wrapf(listErr, "failed to list addons in registry %s", own.Name)
		}
		klog.Warningf("skip registry %s: failed to list addons: %s", own.Name, utils.RedactURLUserinfo(listErr.Error()))
		ownAddons = itemInfoMap{}
		if errors.Is(listErr, ErrNotExist) || errors.Is(listErr, ErrOCICatalogAbsent) {
			// It answered: it has no addons, or no catalog to list them from.
			listErr = nil
		}
	}
	ownListing := &registryListing{reg: own, own: true, addons: ownAddons, unread: map[string]error{}}
	for _, dep := range deps {
		info, listed := ownAddons[dep.Name]
		if listed && len(sortVersionsDescending(info.AvailableVersions)) > 0 {
			continue
		}
		if _, ok := installed[dep.Name]; ok {
			continue
		}
		if !IsVersionRegistry(*own) {
			if !listed && listErr != nil {
				ownListing.unread[dep.Name] = listErr
			}
			continue
		}
		versions, err := versionsServedBy(own, dep.Name)
		switch {
		case len(versions) > 0:
			ownAddons[dep.Name] = ItemInfo{Name: dep.Name, Description: info.Description, AvailableVersions: versions}
		case listed:
			// It lists the name: it has the dependency, so it stays the only source.
		case err != nil && !errors.Is(err, ErrNotExist) && !component.IsOCIRepositoryAbsentError(err):
			ownListing.unread[dep.Name] = err
		}
	}
	listings := []*registryListing{ownListing}
	for i := range others {
		r := others[i]
		addons, err := listAvailableAddons([]ItemInfoLister{registryLister{&r}})
		if err != nil {
			return nil, err
		}
		listings = append(listings, &registryListing{reg: &r, addons: addons})
	}
	return listings, nil
}

// versionsServedBy asks a Helm or OCI registry for an addon's versions.
func versionsServedBy(r *Registry, name string) ([]string, error) {
	versioned, err := ToVersionedRegistry(*r)
	if err != nil {
		return nil, err
	}
	chartVersions, err := versioned.GetAddonAvailableVersion(name)
	if err != nil {
		klog.V(2).Infof("registry %s: cannot read the versions of %s: %s", r.Name, name, utils.RedactURLUserinfo(err.Error()))
		return nil, err
	}
	versions := make([]string, 0, len(chartVersions))
	for _, v := range chartVersions {
		versions = append(versions, v.Version)
	}
	return versions, nil
}

// dependencyView is the versions each dependency is checked against: the own
// registry's when it has the dependency, else every other registry's.
func dependencyView(deps []*Dependency, listings []*registryListing) itemInfoMap {
	view := itemInfoMap{}
	for _, dep := range deps {
		if info, ok := listings[0].addons[dep.Name]; ok {
			view[dep.Name] = info
			continue
		}
		merged := itemInfoMap{}
		for _, l := range listings[1:] {
			if info, ok := l.addons[dep.Name]; ok {
				merged = mergeAddonInfoMaps(merged, itemInfoMap{dep.Name: info})
			}
		}
		if info, ok := merged[dep.Name]; ok {
			view[dep.Name] = info
		}
	}
	return view
}

// otherRegistryHints says, for each dependency the own registry has with no
// matching version, which other registry has one and how to install it from
// there, since that is not done without being asked.
func otherRegistryHints(addon *InstallPackage, installed itemInfoMap, listings []*registryListing) error {
	var hints error
	for _, dep := range addon.Dependencies {
		if _, ok := installed[dep.Name]; ok {
			continue
		}
		info, ok := listings[0].addons[dep.Name]
		if !ok {
			continue
		}
		if _, err := calculateDependencyVersionToInstall(*dep, installed, itemInfoMap{dep.Name: info}); err == nil {
			continue
		}
		others := otherCandidates(*dep, installed, listings)
		if len(others) == 0 {
			continue
		}
		c := others[0]
		hints = multierr.Append(hints, fmt.Errorf("registry %s, which addon %s comes from, has no matching version of %s; registry %s has %s %s. To install it from there, run \"vela addon enable %s/%s --version %s\" first",
			listings[0].reg.Name, addon.Name, dep.Name, c.from.reg.Name, dep.Name, c.version, c.from.reg.Name, dep.Name, c.version))
	}
	return hints
}

// dependencyCandidates returns where a dependency can come from, in the order
// to try them. An installed dependency is re-installed at its version from the
// registry it came from (installedFrom). Otherwise it is only the own registry
// when that has the dependency, else the other registries that have a matching
// version, highest version first.
func dependencyCandidates(dep Dependency, installed itemInfoMap, installedFrom string, listings []*registryListing) ([]sourceCandidate, error) {
	if _, ok := installed[dep.Name]; ok {
		version, err := calculateDependencyVersionToInstall(dep, installed, nil)
		if err != nil {
			return nil, err
		}
		for _, l := range listings {
			if installedFrom != "" && l.reg.Name == installedFrom {
				return []sourceCandidate{{from: l, version: version}}, nil
			}
		}
		// Its registry is not known or no longer configured: try them all,
		// own first, as before.
		candidates := make([]sourceCandidate, 0, len(listings))
		for _, l := range listings {
			candidates = append(candidates, sourceCandidate{from: l, version: version})
		}
		return candidates, nil
	}
	own := listings[0]
	if info, ok := own.addons[dep.Name]; ok {
		version, err := calculateDependencyVersionToInstall(dep, installed, itemInfoMap{dep.Name: info})
		if err != nil {
			return nil, err
		}
		return []sourceCandidate{{from: own, version: spelledAs(version, info.AvailableVersions)}}, nil
	}
	if candidates := otherCandidates(dep, installed, listings); len(candidates) > 0 {
		return candidates, nil
	}
	_, err := calculateDependencyVersionToInstall(dep, installed, nil)
	return nil, err
}

// otherCandidates are the registries other than the own one that have a
// matching version of dep, each at its own highest match, highest first; ties
// keep the registry order.
func otherCandidates(dep Dependency, installed itemInfoMap, listings []*registryListing) []sourceCandidate {
	var candidates []sourceCandidate
	for _, l := range listings[1:] {
		info, ok := l.addons[dep.Name]
		if !ok {
			continue
		}
		version, err := calculateDependencyVersionToInstall(dep, installed, itemInfoMap{dep.Name: info})
		if err != nil {
			continue
		}
		candidates = append(candidates, sourceCandidate{from: l, version: spelledAs(version, info.AvailableVersions)})
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		vi, erri := semver.NewVersion(candidates[i].version)
		vj, errj := semver.NewVersion(candidates[j].version)
		if erri != nil || errj != nil {
			return erri == nil && errj != nil
		}
		return vi.GreaterThan(vj)
	})
	return candidates
}

// spelledAs returns version as the registry spells it: the version sort
// normalises v1.0.0 to 1.0.0, and a registry that pulls by tag only knows its
// own spelling.
func spelledAs(version string, available []string) string {
	want, err := semver.NewVersion(version)
	if err != nil {
		return version
	}
	for _, v := range available {
		if got, err := semver.NewVersion(v); err == nil && got.Equal(want) {
			return v
		}
	}
	return version
}

// alsoIn names the candidates other than source that list the dependency.
func alsoIn(name string, candidates []sourceCandidate, source sourceCandidate) []string {
	var names []string
	for _, c := range candidates {
		if _, ok := c.from.addons[name]; ok && c.from != source.from {
			names = append(names, c.from.reg.Name)
		}
	}
	return names
}

// withoutRegistry returns registries without the one named name.
func withoutRegistry(registries []Registry, name string) []Registry {
	res := make([]Registry, 0, len(registries))
	for _, r := range registries {
		if r.Name != name {
			res = append(res, r)
		}
	}
	return res
}
