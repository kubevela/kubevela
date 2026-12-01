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

package component

import (
	"context"
	"fmt"
	"sort"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// RegistryList names the list a registry was added to. Registries are stored
// in two lists, one per CLI, and read as one: each view reads its own list
// first, then the registries in the other list it can use.
type RegistryList string

const (
	// AddonRegistries is the list `vela addon registry` writes.
	AddonRegistries RegistryList = "addon"
	// CrateRegistries is the list `vela crate registry` writes.
	CrateRegistries RegistryList = "crate"
)

const (
	// CrateRegistryConfigMap is the ConfigMap in vela-system holding the crate
	// registry list.
	CrateRegistryConfigMap = "vela-crate-registry"
	// CrateRegistrySecretPrefix prefixes the Secret holding a crate registry's
	// token, named CrateRegistrySecretPrefix + the registry name.
	CrateRegistrySecretPrefix = "crate-registry-"
)

// listStore is the one-list store behind a view.
func listStore(cli client.Client, list RegistryList) registryImpl {
	if list == CrateRegistries {
		return registryImpl{client: cli, cmName: CrateRegistryConfigMap, secretNamePrefix: CrateRegistrySecretPrefix, list: CrateRegistries}
	}
	return registryImpl{client: cli, cmName: registryConfigMapName, secretNamePrefix: tokenSecretNamePrefix, list: AddonRegistries}
}

// NewRegistryDataStore returns the addon view: the addon list, then the crate
// registries addons can read. Writes go to the addon list.
func NewRegistryDataStore(cli client.Client) RegistryDataStore {
	return registryView{own: listStore(cli, AddonRegistries), other: listStore(cli, CrateRegistries)}
}

// NewCrateRegistryDataStore returns the crate view: the crate list, then every
// addon registry. Writes go to the crate list.
func NewCrateRegistryDataStore(cli client.Client) RegistryDataStore {
	return registryView{own: listStore(cli, CrateRegistries), other: listStore(cli, AddonRegistries)}
}

// AddedAs is the list the registry was read from, empty for one built in
// memory.
func (r Registry) AddedAs() RegistryList {
	return r.addedAs
}

// AddedTo returns a copy of the registry marked as read from list.
func (r Registry) AddedTo(list RegistryList) Registry {
	r.addedAs = list
	return r
}

// ReadableBy reports whether a consumer of list can read the registry. Crates
// read every kind. Addons cannot read a plain git crate registry, nor an OCI
// one spelled http:// or as a bare host, which the addon readers take for a
// chart repository.
func (r Registry) ReadableBy(list RegistryList) bool {
	if list == CrateRegistries || r.addedAs != CrateRegistries {
		return true
	}
	switch {
	case r.Git != nil:
		return false
	case r.Helm != nil:
		return r.OCISource() != nil || r.ChartRepositorySource() != nil
	}
	return true
}

// ListEveryRegistry lists both lists, first's registries first, including the
// ones first's consumers cannot read. Each list is sorted by name, and a name
// both hold is first's.
func ListEveryRegistry(ctx context.Context, cli client.Client, first RegistryList) ([]Registry, error) {
	other := AddonRegistries
	if first == AddonRegistries {
		other = CrateRegistries
	}
	return registryView{own: listStore(cli, first), other: listStore(cli, other), every: true}.ListRegistries(ctx)
}

// registryView reads two lists as one and writes only its own.
type registryView struct {
	own, other registryImpl
	// every lists the other list's registries whether or not own's
	// consumers can read them.
	every bool
}

func (v registryView) ListRegistries(ctx context.Context) ([]Registry, error) {
	own, err := v.own.ListRegistries(ctx)
	if err != nil {
		return nil, err
	}
	other, err := v.other.ListRegistries(ctx)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool, len(own))
	for _, reg := range own {
		seen[reg.Name] = true
	}
	for _, reg := range other {
		if !seen[reg.Name] && (v.every || reg.ReadableBy(v.own.list)) {
			own = append(own, reg)
		}
	}
	return own, nil
}

func (v registryView) GetRegistry(ctx context.Context, name string) (Registry, error) {
	reg, err := v.own.GetRegistry(ctx, name)
	if err == nil || !apierrors.IsNotFound(err) {
		return reg, err
	}
	notFound := err
	reg, err = v.other.GetRegistry(ctx, name)
	if err != nil {
		if apierrors.IsNotFound(err) {
			return Registry{}, notFound
		}
		return Registry{}, err
	}
	if !reg.ReadableBy(v.own.list) {
		return Registry{}, notFound
	}
	return reg, nil
}

func (v registryView) AddRegistry(ctx context.Context, registry Registry) error {
	if held, err := v.other.holds(ctx, registry.Name); err != nil || held {
		if err != nil {
			return err
		}
		return fmt.Errorf("registry %q is already %s registry", registry.Name, article(v.other.list))
	}
	return v.own.AddRegistry(ctx, registry)
}

func (v registryView) UpdateRegistry(ctx context.Context, registry Registry) error {
	if err := v.refuseOther(ctx, registry.Name); err != nil {
		return err
	}
	return v.own.UpdateRegistry(ctx, registry)
}

func (v registryView) DeleteRegistry(ctx context.Context, name string) error {
	if err := v.refuseOther(ctx, name); err != nil {
		return err
	}
	return v.own.DeleteRegistry(ctx, name)
}

// refuseOther refuses a write to a name only the other list holds.
func (v registryView) refuseOther(ctx context.Context, name string) error {
	if held, err := v.own.holds(ctx, name); err != nil || held {
		return err
	}
	held, err := v.other.holds(ctx, name)
	if err != nil || !held {
		return err
	}
	return fmt.Errorf("registry %q is %s registry; change it with \"vela %s registry\"", name, article(v.other.list), v.other.list)
}

// holds reports whether the list has a registry of that name, without
// reading its token.
func (r registryImpl) holds(ctx context.Context, name string) (bool, error) {
	records, err := listRegistryRecordsFrom(ctx, r.client, r.cmName)
	if err != nil {
		return false, err
	}
	_, ok := records[name]
	return ok, nil
}

func article(list RegistryList) string {
	if list == AddonRegistries {
		return "an addon"
	}
	return "a crate"
}

// viewRecords reads both lists' records for the view of list, as the view's
// ListRegistries would, without reading any token Secret.
func viewRecords(ctx context.Context, cli client.Client, list RegistryList) (map[string]Registry, error) {
	other := AddonRegistries
	if list == AddonRegistries {
		other = CrateRegistries
	}
	ownStore, otherStore := listStore(cli, list), listStore(cli, other)
	own, err := listRegistryRecordsFrom(ctx, cli, ownStore.cmName)
	if err != nil {
		return nil, err
	}
	rest, err := listRegistryRecordsFrom(ctx, cli, otherStore.cmName)
	if err != nil {
		return nil, err
	}
	out := make(map[string]Registry, len(own)+len(rest))
	for name, reg := range rest {
		if reg = reg.AddedTo(other); reg.ReadableBy(list) {
			out[name] = reg
		}
	}
	for name, reg := range own {
		out[name] = reg.AddedTo(list)
	}
	return out, nil
}

// ListRegistryNames is every registry name the view of list holds, sorted,
// read from the ConfigMaps alone.
func ListRegistryNames(ctx context.Context, cli client.Client, list RegistryList) ([]string, error) {
	records, err := viewRecords(ctx, cli, list)
	if err != nil {
		return nil, err
	}
	return sortedNames(records), nil
}

func sortedNames(records map[string]Registry) []string {
	names := make([]string, 0, len(records))
	for name := range records {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}
