/*
Copyright 2021 The KubeVela Authors.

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

package crate

import (
	"context"
	"fmt"
	"sort"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/oam-dev/kubevela/pkg/registry/component"
)

const (
	// CrateRegistryConfigMap is the ConfigMap in vela-system holding crate
	// registries. It is separate from the addon registry ConfigMap so crates
	// are configured, listed, and removed independently of addons.
	CrateRegistryConfigMap = "vela-crate-registry"

	// CrateRegistrySecretPrefix prefixes the secret holding a crate registry's
	// token. Each registry entry gets its own secret, named
	// CrateRegistrySecretPrefix + the registry name.
	CrateRegistrySecretPrefix = "crate-registry-"

	// DefaultRegistryName is the registry seeded by the chart at install time.
	// It is the default when a caller does not name a registry and more than one
	// is configured.
	DefaultRegistryName = "catalog"
)

// NewStore returns the crate registry store: the shared addon registry
// implementation pointed at the crate ConfigMap and secret prefix.
func NewStore(cli client.Client) component.RegistryDataStore {
	return component.NewRegistryDataStoreFor(cli, CrateRegistryConfigMap, CrateRegistrySecretPrefix)
}

// ResolveRegistry returns the crate registry to use for an operation. A non-empty
// name selects that registry; an empty name selects a default. The returned
// Registry is an OCI source or a git repository, with its token loaded from its
// secret.
//
// The crate ConfigMap shares its format with the addon one, so an entry
// configured as helm, OSS, gitee, or gitlab can be present, hand-edited or
// written by `vela addon registry` pointed at this ConfigMap. Such an entry is
// rejected here, naming the entry and its actual type, rather than handed to a
// consumer that cannot read it. A gitee or gitlab entry is told to add its
// repository as a git registry.
//
// With an empty name the rules apply in order: the sole configured registry wins;
// otherwise a registry named DefaultRegistryName wins; otherwise the choice is
// ambiguous and an error names the alternatives. Both rules are needed. The sole
// registry rule alone would start failing as soon as a user adds a second registry
// alongside the seeded one, and the DefaultRegistryName rule alone would fail for
// an operator who removed the seeded entry.
func ResolveRegistry(ctx context.Context, store component.RegistryDataStore, name string) (component.Registry, error) {
	reg, err := resolveRegistryByName(ctx, store, name)
	if err != nil {
		return component.Registry{}, err
	}
	if reg.Git != nil {
		if err := component.CheckGitRegistryURL(reg.Git.URL, reg.Git.Token != "" || reg.Git.TokenSecretRef != ""); err != nil {
			return component.Registry{}, fmt.Errorf("crate registry %q: %w", reg.Name, err)
		}
		if !component.ValidGitTagFormat(reg.Git.TagFormat) {
			return component.Registry{}, fmt.Errorf("crate registry %q: tag format %q must be %q or %q",
				reg.Name, reg.Git.TagFormat, component.GitTagNameVersion, component.GitTagVersion)
		}
		return reg, nil
	}
	if kind := component.GitFamilySource(reg); kind != "" {
		return component.Registry{}, component.GitSourceUnsupportedError(
			reg.Name, kind, component.CrateGitRemedy)
	}
	if reg.OCIChartSource() == nil {
		return component.Registry{}, fmt.Errorf(
			"crate registry %q is a %s source; crates support OCI and git registries only",
			reg.Name, SourceTypeName(reg))
	}
	if oci := reg.OCIChartSource(); oci != nil && strings.HasPrefix(strings.ToLower(oci.URL), "http://") {
		if oci.Username != "" || oci.Token != "" || oci.TokenSecretRef != "" {
			return component.Registry{}, fmt.Errorf(
				"crate registry %q uses http:// and carries credentials; use oci:// for authenticated registries",
				reg.Name)
		}
	}
	return reg, nil
}

// resolveRegistryByName implements ResolveRegistry's name-selection rules,
// without enforcing the source kind. ResolveRegistry applies that check
// uniformly to every return path below.
func resolveRegistryByName(ctx context.Context, store component.RegistryDataStore, name string) (component.Registry, error) {
	if name != "" {
		reg, err := store.GetRegistry(ctx, name)
		if err == nil {
			return reg, nil
		}
		if !apierrors.IsNotFound(err) {
			return component.Registry{}, err
		}
		return component.Registry{}, notFoundError(ctx, store, name)
	}

	registries, err := store.ListRegistries(ctx)
	if err != nil {
		return component.Registry{}, err
	}
	switch len(registries) {
	case 0:
		return component.Registry{}, fmt.Errorf(
			"no crate registry is configured; add one with \"vela crate registry add\"")
	case 1:
		return registries[0], nil
	}
	for _, reg := range registries {
		if reg.Name == DefaultRegistryName {
			return reg, nil
		}
	}
	return component.Registry{}, fmt.Errorf(
		"several crate registries are configured and none is named %q; pass --registry with one of: %s",
		DefaultRegistryName, strings.Join(sortedRegistryNames(registries), ", "))
}

// SourceTypeName names the kind of source configured on a registry entry, or
// "unknown" if none is set. It covers every source the shared addon ConfigMap
// format can hold, not just the OCI and git ones crates resolve, so a caller
// such as list can name an entry ResolveRegistry would reject instead of
// leaving its type blank.
func SourceTypeName(reg component.Registry) string {
	if kind := component.GitFamilySource(reg); kind != "" {
		return kind
	}
	switch {
	case reg.OCIChartSource() != nil:
		// An OCI registry is a Helm source with an oci:// URL, so this has to be
		// tested before the plain helm case or every OCI entry reads as "helm".
		return "oci"
	case reg.Helm != nil:
		return "helm"
	case reg.OSS != nil:
		return "oss"
	default:
		return "unknown"
	}
}

// NotFoundError builds the same "not found" error ResolveRegistry returns for
// an unknown name. It is exported for commands such as delete, which look up
// a registry directly with store.GetRegistry rather than through
// ResolveRegistry -- so an entry ResolveRegistry would reject as unsupported
// can still be found and removed -- but should report an unknown name the
// same way.
func NotFoundError(ctx context.Context, store component.RegistryDataStore, name string) error {
	return notFoundError(ctx, store, name)
}

// notFoundError reports an unknown registry name. It lists the configured
// names when there are any, says none are configured when the store is
// genuinely empty, and reports the read failure plainly when the store could
// not be listed at all -- rather than telling the operator to add a registry
// that could not be read, e.g. under an RBAC denial or a corrupted ConfigMap.
func notFoundError(ctx context.Context, store component.RegistryDataStore, name string) error {
	names, err := registryNames(ctx, store)
	if err != nil {
		return fmt.Errorf("crate registry %q not found: failed to list the configured registries: %w", name, err)
	}
	if len(names) == 0 {
		return fmt.Errorf(
			"crate registry %q not found; no crate registry is configured, add one with \"vela crate registry add\": %w", name, ErrRegistryNotFound)
	}
	return fmt.Errorf("crate registry %q not found; configured registries: %s (%w)", name, strings.Join(names, ", "), ErrRegistryNotFound)
}

// sortedRegistryNames returns the registry names in sorted order.
func sortedRegistryNames(registries []component.Registry) []string {
	names := make([]string, 0, len(registries))
	for _, reg := range registries {
		names = append(names, reg.Name)
	}
	sort.Strings(names)
	return names
}

// registryNames returns the sorted names of the configured crate registries,
// or an error if the store could not be read. Distinguishing a read failure
// from a genuinely empty store is what lets notFoundError avoid masquerading
// one as the other.
func registryNames(ctx context.Context, store component.RegistryDataStore) ([]string, error) {
	registries, err := store.ListRegistries(ctx)
	if err != nil {
		return nil, err
	}
	return sortedRegistryNames(registries), nil
}
