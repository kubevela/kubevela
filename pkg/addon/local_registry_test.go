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
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestListAddonInfoHelmRegistryNamedLocal(t *testing.T) {
	repo := newDepHelmRepo(t, depChart{name: "base", version: "2.0.0"}, depChart{name: "top", version: "1.0.0"})
	reg := depHelmRegistry(LocalAddonRegistryName, repo.URL)

	addons, err := ListAddonInfo(&reg)
	require.NoError(t, err)
	require.Contains(t, addons, "base")
	require.Contains(t, addons, "top")
	assert.Equal(t, []string{"2.0.0"}, addons["base"].AvailableVersions)
	assert.Equal(t, []string{"1.0.0"}, addons["top"].AvailableVersions)
}

func TestListAddonInfoDirectoryRegistryStaysEmpty(t *testing.T) {
	addons, err := ListAddonInfo(&Registry{Name: LocalAddonRegistryName})
	require.NoError(t, err)
	assert.Empty(t, addons)
}

// Enabling from a Helm registry named local resolves a dependency that
// registry serves.
func TestEnableFromHelmRegistryNamedLocalResolvesOwnDependency(t *testing.T) {
	repo := newDepHelmRepo(t,
		depChart{name: "base", version: "2.0.0"},
		depChart{name: "top", version: "1.0.0", deps: []string{"base"}},
	)
	own := depHelmRegistry(LocalAddonRegistryName, repo.URL)
	h, cli := depInstaller(t, &own, nil)

	err := h.installDependency(context.Background(), depParent(&Dependency{Name: "base", Version: ">=2.0.0"}))
	require.NoError(t, err)
	registry, version := depInstalledFrom(t, cli, "base")
	assert.Equal(t, LocalAddonRegistryName, registry)
	assert.Equal(t, "2.0.0", version)
}

// A dependency that only a registry named local can satisfy must be listed
// from that registry when the dependent comes from somewhere else.
func TestDependencyOnlyOnOtherRegistryNamedLocal(t *testing.T) {
	ownReg := depHelmRegistry("own", newDepHelmRepo(t, depChart{name: "unrelated", version: "1.0.0"}).URL)
	local := newDepHelmRepo(t, depChart{name: "base", version: "2.0.0"})
	h, cli := depInstaller(t, &ownReg, []Registry{depHelmRegistry(LocalAddonRegistryName, local.URL)})

	err := h.installDependency(context.Background(), depParent(&Dependency{Name: "base", Version: ">=2.0.0"}))
	require.NoError(t, err)
	registry, version := depInstalledFrom(t, cli, "base")
	assert.Equal(t, LocalAddonRegistryName, registry)
	assert.Equal(t, "2.0.0", version)
}
