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
	"net/url"
	"sort"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/oam-dev/kubevela/pkg/registry/component"
	"github.com/oam-dev/kubevela/pkg/utils"
)

const (
	// CrateRegistryConfigMap is the ConfigMap in vela-system holding the crate
	// registry list. It is separate from the addon registry list so crate
	// registries are added and removed independently of addon ones.
	CrateRegistryConfigMap = component.CrateRegistryConfigMap

	// CrateRegistrySecretPrefix prefixes the secret holding a crate registry's
	// token. Each registry entry gets its own secret, named
	// CrateRegistrySecretPrefix + the registry name.
	CrateRegistrySecretPrefix = component.CrateRegistrySecretPrefix

	// DefaultRegistryName is the registry chosen when a caller names none and
	// more than one is configured. Nothing creates it; an operator adds it.
	DefaultRegistryName = "catalog"
)

// NewStore returns the crate registry store: the crate registry list, then
// every addon registry. A name both lists hold is the crate registry. Writes go
// to the crate list.
func NewStore(cli client.Client) component.RegistryDataStore {
	return component.NewCrateRegistryDataStore(cli)
}

// ResolveRegistry returns the registry to use for a crate operation, with its
// token loaded from its secret. A non-empty name selects that registry from
// the crate registries, then the addon registries. Every source kind is a
// crate registry: an OCI registry, a Helm chart repository, a git repository,
// a GitHub, Gitee or GitLab repository read through its API, or an OSS bucket.
//
// An empty name selects a default from the crate registries alone, so adding
// an addon registry never makes it ambiguous. The rules apply in order: the
// sole crate registry wins; otherwise one named DefaultRegistryName wins;
// otherwise the choice is ambiguous and an error names the alternatives.
func ResolveRegistry(ctx context.Context, store component.RegistryDataStore, name string) (component.Registry, error) {
	reg, err := resolveRegistryByName(ctx, store, name)
	if err != nil {
		return component.Registry{}, err
	}
	if registryURLCarriesUserinfo(reg) {
		update := "vela crate registry update"
		if reg.AddedAs() == component.AddonRegistries {
			update = "vela addon registry update"
		}
		return component.Registry{}, fmt.Errorf(
			"crate registry %q carries credentials in its URL; set the URL without them with %q and pass them with --username and --password, or --token",
			reg.Name, update)
	}
	if reg.Git != nil && reg.AddedAs() != component.AddonRegistries {
		if err := component.CheckGitRegistryURL(reg.Git.URL, reg.Git.Token != "" || reg.Git.TokenSecretRef != ""); err != nil {
			return component.Registry{}, fmt.Errorf("crate registry %q: %w", reg.Name, err)
		}
		if !component.ValidGitTagFormat(reg.Git.TagFormat) {
			return component.Registry{}, fmt.Errorf("crate registry %q: tag format %q must be %q or %q",
				reg.Name, reg.Git.TagFormat, component.GitTagNameVersion, component.GitTagVersion)
		}
		return reg, nil
	}
	if oci := reg.OCIChartSource(); oci != nil && strings.HasPrefix(strings.ToLower(oci.URL), "http://") {
		if oci.Username != "" || oci.Token != "" || oci.TokenSecretRef != "" {
			return component.Registry{}, fmt.Errorf(
				"crate registry %q uses http:// and carries credentials; use oci:// for authenticated registries",
				reg.Name)
		}
	}
	if SourceTypeName(reg) == "unknown" {
		return component.Registry{}, fmt.Errorf("registry %q has no source", reg.Name)
	}
	return reg, nil
}

// registryURLCarriesUserinfo reports whether any of the registry's source URLs
// holds a username or password, since a record written by hand can hold more
// than one source. The registry record is a ConfigMap and its URL reaches
// error messages and Application status, so a credential belongs in a Secret.
func registryURLCarriesUserinfo(reg component.Registry) bool {
	var urls []string
	if reg.Helm != nil {
		urls = append(urls, reg.Helm.URL)
	}
	if reg.Git != nil {
		urls = append(urls, reg.Git.URL)
	}
	if reg.Gitee != nil {
		urls = append(urls, reg.Gitee.URL)
	}
	if reg.Gitlab != nil {
		urls = append(urls, reg.Gitlab.URL)
	}
	if reg.OSS != nil {
		urls = append(urls, reg.OSS.Endpoint)
	}
	for _, raw := range urls {
		if URLCarriesUserinfo(raw) {
			return true
		}
	}
	return false
}

// URLCarriesUserinfo reports whether a registry URL holds a username or
// password. A URL with no scheme is an OCI reference, whose userinfo runs to
// the last "@" that does not start a digest; it counts only with a password,
// since git@host:path is SSH syntax, naming no secret. A URL with a scheme
// counts by its userinfo, or, when an unescaped "/", "?" or "#" in a password
// stops the parsing, by its "@".
func URLCarriesUserinfo(raw string) bool {
	if raw == "" {
		return false
	}
	scheme := utils.URLScheme(raw)
	if scheme == "" {
		userinfo, _, ok := utils.CutRegistryUserinfo(raw)
		return ok && strings.Contains(userinfo, ":")
	}
	u, err := url.Parse(raw)
	if err != nil {
		_, _, ok := utils.CutRegistryUserinfo(raw[len(scheme):])
		return ok
	}
	return u.User != nil
}

// FindRegistry selects a registry by ResolveRegistry's name rules, without
// its checks on the entry, for a caller that only shows it.
func FindRegistry(ctx context.Context, store component.RegistryDataStore, name string) (component.Registry, error) {
	return resolveRegistryByName(ctx, store, name)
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

	all, err := store.ListRegistries(ctx)
	if err != nil {
		return component.Registry{}, err
	}
	registries := make([]component.Registry, 0, len(all))
	for _, reg := range all {
		if reg.AddedAs() != component.AddonRegistries {
			registries = append(registries, reg)
		}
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
// "unknown" if none is set.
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
// ResolveRegistry, but should report an unknown name the same way.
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
