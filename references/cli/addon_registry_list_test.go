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

package cli

import (
	"bytes"
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	pkgaddon "github.com/oam-dev/kubevela/pkg/addon"
)

func TestListAddonRegistryShowsEveryRegistry(t *testing.T) {
	ctx := context.Background()
	c := crateArgs(t)
	cli, err := c.GetClient()
	require.NoError(t, err)
	require.NoError(t, pkgaddon.NewRegistryDataStore(cli).AddRegistry(ctx, pkgaddon.Registry{
		Name: "KubeVela", Helm: &pkgaddon.HelmSource{URL: "https://kubevela.github.io/catalog/official"},
	}))
	crates := pkgaddon.NewCrateRegistryDataStore(cli)
	require.NoError(t, crates.AddRegistry(ctx, pkgaddon.Registry{Name: "catalog", Helm: &pkgaddon.HelmSource{URL: "oci://ghcr.io/kubevela/crates"}}))
	require.NoError(t, crates.AddRegistry(ctx, pkgaddon.Registry{Name: "local", Helm: &pkgaddon.HelmSource{URL: "http://127.0.0.1:30500/crates"}}))
	require.NoError(t, crates.AddRegistry(ctx, pkgaddon.Registry{Name: "team", Git: &pkgaddon.GitAddonSource{URL: "https://git.example.com/team.git", Path: "crates"}}))

	var out bytes.Buffer
	require.NoError(t, listAddonRegistry(ctx, c, &out))
	assert.Equal(t, []string{
		"Name    \tType\tURL                                        \tAdded As",
		"KubeVela\thelm\thttps://kubevela.github.io/catalog/official\taddon   ",
		"catalog \toci \toci://ghcr.io/kubevela/crates              \tcrate   ",
		"local   \toci \thttp://127.0.0.1:30500/crates              \tcrate   ",
		"team    \tgit \thttps://git.example.com/team.git           \tcrate   ",
	}, tableRows(out.String()))

	require.NoError(t, crates.AddRegistry(ctx, pkgaddon.Registry{Name: "private", Git: &pkgaddon.GitAddonSource{URL: "https://git:s3cret@git.example.com/private.git"}}))
	out.Reset()
	require.NoError(t, listAddonRegistry(ctx, c, &out))
	assert.Contains(t, out.String(), "https://git.example.com/private.git")
	assert.NotContains(t, out.String(), "s3cret")
	out.Reset()
	require.NoError(t, listCrateRegistry(ctx, c, &out))
	assert.Contains(t, out.String(), "https://git.example.com/private.git")
	assert.NotContains(t, out.String(), "s3cret")
	out.Reset()
	require.NoError(t, getCrateRegistry(ctx, c, "private", &out))
	assert.Contains(t, out.String(), "https://git.example.com/private.git")
	assert.NotContains(t, out.String(), "s3cret")

	// An OCI reference written with no scheme.
	require.NoError(t, crates.AddRegistry(ctx, pkgaddon.Registry{Name: "bare", Helm: &pkgaddon.HelmSource{URL: "kituser:s3cret@oci.example.com/crates"}}))
	out.Reset()
	require.NoError(t, getCrateRegistry(ctx, c, "bare", &out))
	assert.Contains(t, out.String(), "oci.example.com/crates")
	assert.NotContains(t, out.String(), "s3cret")
	assert.NotContains(t, out.String(), "kituser")
	out.Reset()
	require.NoError(t, listCrateRegistry(ctx, c, &out))
	assert.NotContains(t, out.String(), "s3cret")

	err = addAddonRegistry(ctx, c, pkgaddon.Registry{Name: "team", Helm: &pkgaddon.HelmSource{URL: "https://x.example.com"}})
	require.Error(t, err)
	assert.Equal(t, `registry "team" is already a crate registry`, err.Error())
}
