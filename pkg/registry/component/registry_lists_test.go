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
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// bothLists is a cluster holding an addon list and a crate list, with every
// source kind on each side and one name on both.
func bothLists(t *testing.T) client.Client {
	t.Helper()
	addons := registryConfigMap(t, registryConfigMapName, map[string]Registry{
		"KubeVela": {Name: "KubeVela", Helm: &HelmSource{URL: "https://kubevela.github.io/catalog/official"}},
		"gh":       {Name: "gh", Git: &GitAddonSource{URL: "https://github.com/o/r/tree/master/addons"}},
		"local":    {Name: "local", Helm: &HelmSource{URL: "http://127.0.0.1:8080"}},
		"shared":   {Name: "shared", OSS: &OSSAddonSource{Endpoint: "oss.example.com", Bucket: "b"}},
	})
	crates := registryConfigMap(t, CrateRegistryConfigMap, map[string]Registry{
		"catalog": {Name: "catalog", Helm: &HelmSource{URL: "oci://ghcr.io/org/crates"}},
		"plain":   {Name: "plain", Helm: &HelmSource{URL: "http://127.0.0.1:5000/crates"}},
		"ecr":     {Name: "ecr", Helm: &HelmSource{URL: "123.dkr.ecr.us-west-2.amazonaws.com/crates"}},
		"museum":  {Name: "museum", Helm: &HelmSource{URL: "https://charts.example.com"}},
		"team":    {Name: "team", Git: &GitAddonSource{URL: "https://git.example.com/team.git"}},
		"lab":     {Name: "lab", Gitlab: &GitlabAddonSource{URL: "https://gitlab.com", Repo: "o/r"}},
		"shared":  {Name: "shared", Helm: &HelmSource{URL: "oci://ghcr.io/org/shared"}},
	})
	return fakeRegistryClient(t, addons, crates)
}

func names(regs []Registry) []string {
	out := make([]string, 0, len(regs))
	for _, r := range regs {
		out = append(out, r.Name+"/"+string(r.AddedAs()))
	}
	return out
}

func TestCrateViewListsBothLists(t *testing.T) {
	regs, err := NewCrateRegistryDataStore(bothLists(t)).ListRegistries(context.Background())
	require.NoError(t, err)
	assert.Equal(t, []string{
		"catalog/crate", "ecr/crate", "lab/crate", "museum/crate", "plain/crate", "shared/crate", "team/crate",
		"KubeVela/addon", "gh/addon", "local/addon",
	}, names(regs), "crate registries first, then every addon registry; a crate registry hides an addon one of its name")
}

func TestAddonViewListsWhatAddonsRead(t *testing.T) {
	regs, err := NewRegistryDataStore(bothLists(t)).ListRegistries(context.Background())
	require.NoError(t, err)
	assert.Equal(t, []string{
		"KubeVela/addon", "gh/addon", "local/addon", "shared/addon",
		"catalog/crate", "lab/crate", "museum/crate",
	}, names(regs), "a plain git, http:// OCI or bare-host OCI crate registry is one addons cannot read")
}

func TestListEveryRegistry(t *testing.T) {
	regs, err := ListEveryRegistry(context.Background(), bothLists(t), AddonRegistries)
	require.NoError(t, err)
	assert.Equal(t, []string{
		"KubeVela/addon", "gh/addon", "local/addon", "shared/addon",
		"catalog/crate", "ecr/crate", "lab/crate", "museum/crate", "plain/crate", "team/crate",
	}, names(regs), "every registry, the addon list first")
}

func TestViewGetFallsBackToTheOtherList(t *testing.T) {
	ctx := context.Background()
	cli := bothLists(t)

	reg, err := NewCrateRegistryDataStore(cli).GetRegistry(ctx, "local")
	require.NoError(t, err)
	assert.Equal(t, AddonRegistries, reg.AddedAs())
	assert.Nil(t, reg.OCIChartSource(), "http:// in the addon list is a chart repository, not OCI")
	assert.NotNil(t, reg.ChartRepositorySource())

	reg, err = NewCrateRegistryDataStore(cli).GetRegistry(ctx, "plain")
	require.NoError(t, err)
	assert.NotNil(t, reg.OCIChartSource(), "http:// in the crate list is OCI without TLS")
	assert.Nil(t, reg.ChartRepositorySource())

	reg, err = NewRegistryDataStore(cli).GetRegistry(ctx, "museum")
	require.NoError(t, err)
	assert.Equal(t, CrateRegistries, reg.AddedAs())

	_, err = NewRegistryDataStore(cli).GetRegistry(ctx, "team")
	assert.True(t, apierrors.IsNotFound(err), "addons cannot read a plain git crate registry, so the addon view has none")

	reg, err = NewRegistryDataStore(cli).GetRegistry(ctx, "shared")
	require.NoError(t, err)
	assert.NotNil(t, reg.OSS, "each view reads its own list first")
}

func TestViewWritesStayInTheirOwnList(t *testing.T) {
	ctx := context.Background()
	cli := bothLists(t)

	err := NewRegistryDataStore(cli).AddRegistry(ctx, Registry{Name: "catalog", Helm: &HelmSource{URL: "https://x.example.com"}})
	require.Error(t, err)
	assert.Equal(t, `registry "catalog" is already a crate registry`, err.Error())

	err = NewCrateRegistryDataStore(cli).AddRegistry(ctx, Registry{Name: "gh", Helm: &HelmSource{URL: "oci://x.example.com/c"}})
	require.Error(t, err)
	assert.Equal(t, `registry "gh" is already an addon registry`, err.Error())

	err = NewRegistryDataStore(cli).UpdateRegistry(ctx, Registry{Name: "museum", Helm: &HelmSource{URL: "https://y.example.com"}})
	require.Error(t, err)
	assert.Equal(t, `registry "museum" is a crate registry; change it with "vela crate registry"`, err.Error())

	err = NewCrateRegistryDataStore(cli).DeleteRegistry(ctx, "KubeVela")
	require.Error(t, err)
	assert.Equal(t, `registry "KubeVela" is an addon registry; change it with "vela addon registry"`, err.Error())

	require.NoError(t, NewCrateRegistryDataStore(cli).AddRegistry(ctx, Registry{Name: "fresh", Helm: &HelmSource{URL: "oci://x.example.com/c"}}))
	addonOnly, err := (registryImpl{client: cli, cmName: registryConfigMapName, list: AddonRegistries}).ListRegistries(ctx)
	require.NoError(t, err)
	assert.NotContains(t, names(addonOnly), "fresh/addon")

	require.NoError(t, NewCrateRegistryDataStore(cli).DeleteRegistry(ctx, "nothing-by-this-name"),
		"deleting a name neither list holds stays a no-op")
}

func TestListRegistrySourcesSeesBothLists(t *testing.T) {
	ctx := context.Background()
	cli := bothLists(t)

	names, kinds, err := ListRegistrySources(ctx, cli)
	require.NoError(t, err)
	assert.Equal(t, []string{"KubeVela", "catalog", "gh", "lab", "local", "museum", "shared"}, names)
	assert.Equal(t, map[string]string{"gh": "git", "lab": "gitlab"}, kinds)

	crateNames, err := ListRegistryNames(ctx, cli, CrateRegistries)
	require.NoError(t, err)
	assert.Equal(t, []string{"KubeVela", "catalog", "ecr", "gh", "lab", "local", "museum", "plain", "shared", "team"}, crateNames)
}
