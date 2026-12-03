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

package cli

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	velatypes "github.com/oam-dev/kubevela/apis/types"
	pkgaddon "github.com/oam-dev/kubevela/pkg/addon"
	pkgcrate "github.com/oam-dev/kubevela/pkg/crate"
	"github.com/oam-dev/kubevela/pkg/utils/common"
)

// parseCrateRegistry builds a registry from positional args and flags, the way
// the add command does, without needing a cluster.
func parseCrateRegistry(args []string, flags ...string) (*pkgaddon.Registry, error) {
	cmd := &cobra.Command{}
	addCrateRegistryFlags(cmd)
	if err := cmd.Flags().Parse(flags); err != nil {
		return nil, err
	}
	return crateRegistryFromArgs(cmd, args)
}

// crateArgs returns common.Args backed by a fake client, so the command helpers
// can run without a kubeconfig.
func crateArgs(t *testing.T) common.Args {
	t.Helper()
	scheme := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(scheme))
	c := common.Args{}
	c.SetClient(fake.NewClientBuilder().WithScheme(scheme).Build())
	return c
}

func TestCrateRegistryFromArgs(t *testing.T) {
	t.Run("git is refused", func(t *testing.T) {
		_, err := parseCrateRegistry(
			[]string{"catalog", "oci://ghcr.io/kubevela/catalog"}, "--type=git")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "git")
	})

	t.Run("oci registry carries username and password", func(t *testing.T) {
		reg, err := parseCrateRegistry(
			[]string{"ghcr", "oci://ghcr.io/org/crates"},
			"--type=oci", "--username=robot", "--password=secret")
		require.NoError(t, err)
		oci := reg.OCIChartSource()
		require.NotNil(t, oci)
		assert.Nil(t, reg.Git)
		assert.Equal(t, "oci://ghcr.io/org/crates", oci.URL)
		assert.Equal(t, "robot", oci.Username)
		assert.Equal(t, "secret", oci.Token)
	})

	t.Run("OCI is inferred from the URL", func(t *testing.T) {
		// oci:// is explicit; http:// is a registry served without TLS. The
		// last one is a repository whose name ends in .git, which mirroring a
		// repository tends to produce: the scheme decides, not the suffix.
		for _, url := range []string{
			"oci://ghcr.io/org/crates",
			"http://registry.internal:5000/crates",
			"oci://ghcr.io/org/mirrors/catalog.git",
		} {
			reg, err := parseCrateRegistry([]string{"catalog", url})
			require.NoError(t, err, url)
			assert.NotNil(t, reg.OCIChartSource(), url)
		}
	})

	t.Run("credentials in the URL are refused, naming the flags", func(t *testing.T) {
		for _, args := range [][]string{
			{"r", "http://user:pass@registry.internal:5000/crates"},
			{"r", "oci://user:pass@ghcr.io/org/crates"},
			{"r", "https://user:pass@charts.example.com", "--type=helm"},
			{"r", "kituser:s3cret@registry.internal:5000/crates"},
			{"r", "oci://kituser:s3cret/pass@ghcr.io/org/crates"},
		} {
			_, err := parseCrateRegistry(args[:2], args[2:]...)
			require.Error(t, err, args[1])
			assert.Contains(t, err.Error(), "--username", args[1])
			assert.NotContains(t, err.Error(), "pass@", args[1])
			assert.NotContains(t, err.Error(), "s3cret", args[1])
		}
		_, err := parseCrateRegistry([]string{"r"}, "--git=https://user:tok@github.com/org/crates.git")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "--token")
		assert.NotContains(t, err.Error(), "tok@")
	})

	t.Run("a schemeless URL asks for a scheme", func(t *testing.T) {
		_, err := parseCrateRegistry(
			[]string{"catalog", "123456789012.dkr.ecr.us-west-2.amazonaws.com/crates"})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "oci://")
	})

	t.Run("a git or helm URL is named with how to add it", func(t *testing.T) {
		for url, want := range map[string]string{
			"git@github.com:org/catalog.git": "--git",
			"https://charts.example.com":     "--type helm",
		} {
			_, err := parseCrateRegistry([]string{"catalog", url})
			require.Error(t, err, url)
			assert.Contains(t, err.Error(), want, url)
		}
	})

	t.Run("invalid name is rejected", func(t *testing.T) {
		_, err := parseCrateRegistry(
			[]string{"MyCatalog", "oci://ghcr.io/org/crates"}, "--type=oci")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "MyCatalog")
		assert.Contains(t, err.Error(), "DNS subdomain")
	})

	t.Run("unknown type is rejected", func(t *testing.T) {
		_, err := parseCrateRegistry(
			[]string{"catalog", "oci://ghcr.io/org/crates"}, "--type=oss")
		require.Error(t, err)
		assert.Equal(t, `unsupported registry type "oss", must be "oci", "helm" or "git"`, err.Error())
	})

	t.Run("a Helm chart repository is added over https", func(t *testing.T) {
		reg, err := parseCrateRegistry(
			[]string{"museum", "https://charts.example.com/crates"}, "--type=helm", "--username=robot", "--password=secret")
		require.NoError(t, err)
		require.NotNil(t, reg.ChartRepositorySource())
		assert.Equal(t, "robot", reg.Helm.Username)
		assert.Equal(t, "secret", reg.Helm.Password)
		assert.Empty(t, reg.Helm.Token, "a chart repository authenticates with its password")
	})

	t.Run("a Helm chart repository over http is refused", func(t *testing.T) {
		_, err := parseCrateRegistry([]string{"museum", "http://charts.example.com"}, "--type=helm")
		require.Error(t, err)
		assert.Equal(t, `a crate registry at http:// is an OCI registry; add an http:// chart repository with "vela addon registry add --type helm"`, err.Error())
	})

	t.Run("wrong argument count is rejected", func(t *testing.T) {
		_, err := parseCrateRegistry([]string{"catalog"}, "--type=git")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "name and URL")
	})

	t.Run("empty name is rejected", func(t *testing.T) {
		_, err := parseCrateRegistry(
			[]string{"", "https://github.com/org/catalog"}, "--type=git")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "DNS subdomain")
	})

	t.Run("a name too long for its token secret is rejected", func(t *testing.T) {
		// crate-registry- (16 chars) + a 250-char name = 266, over the
		// Secret's 253-char DNS subdomain limit, even though the name alone
		// is short enough to pass on its own.
		name := strings.Repeat("a", 250)
		_, err := parseCrateRegistry(
			[]string{name, "https://github.com/org/catalog"}, "--type=git")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "too long")
		assert.Contains(t, err.Error(), pkgcrate.CrateRegistrySecretPrefix+name)
	})

	t.Run("oci username without password is rejected", func(t *testing.T) {
		_, err := parseCrateRegistry(
			[]string{"ghcr", "oci://ghcr.io/org/crates"}, "--type=oci", "--username=robot")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "username and password must be supplied together")
	})

	t.Run("oci password without username is rejected", func(t *testing.T) {
		_, err := parseCrateRegistry(
			[]string{"ghcr", "oci://ghcr.io/org/crates"}, "--type=oci", "--password=secret")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "username and password must be supplied together")
	})
}

func TestRequireCrateRegistryName(t *testing.T) {
	t.Run("a single name is accepted", func(t *testing.T) {
		name, err := requireCrateRegistryName([]string{"catalog"})
		require.NoError(t, err)
		assert.Equal(t, "catalog", name)
	})

	t.Run("wrong argument count is rejected", func(t *testing.T) {
		_, err := requireCrateRegistryName([]string{})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "must specify the registry name")
	})

	t.Run("an empty name is rejected", func(t *testing.T) {
		_, err := requireCrateRegistryName([]string{""})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "must not be empty")
	})

	t.Run("a whitespace-only name is rejected", func(t *testing.T) {
		// The trigger this guards against is ordinary scripting, e.g.
		// `vela crate registry delete "$REG"` with REG unset, which leaves
		// args[0] empty (or, via some shells, whitespace).
		_, err := requireCrateRegistryName([]string{"   "})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "must not be empty")
	})
}

func TestAddCrateRegistry(t *testing.T) {
	ctx := context.Background()
	reg := pkgaddon.Registry{
		Name: "catalog",
		Helm: &pkgaddon.HelmSource{URL: "oci://ghcr.io/kubevela/catalog"},
	}

	t.Run("adds a new registry", func(t *testing.T) {
		c := crateArgs(t)
		var out bytes.Buffer
		require.NoError(t, addCrateRegistry(ctx, c, reg, &out))
		assert.Contains(t, out.String(), "catalog")

		k8sClient, err := c.GetClient()
		require.NoError(t, err)
		got, err := pkgcrate.NewStore(k8sClient).GetRegistry(ctx, "catalog")
		require.NoError(t, err)
		assert.Equal(t, "oci://ghcr.io/kubevela/catalog", got.Helm.URL)
	})

	// Matches vela addon registry add: re-adding an existing name overwrites
	// it in place, with no --force flag required (the store's AddRegistry
	// already upserts; see component/registry.go).
	t.Run("duplicate name overwrites in place without needing force", func(t *testing.T) {
		c := crateArgs(t)
		var out bytes.Buffer
		require.NoError(t, addCrateRegistry(ctx, c, reg, &out))

		updated := pkgaddon.Registry{
			Name: "catalog",
			Helm: &pkgaddon.HelmSource{URL: "oci://ghcr.io/org/fork"},
		}
		require.NoError(t, addCrateRegistry(ctx, c, updated, &out))

		k8sClient, err := c.GetClient()
		require.NoError(t, err)
		got, err := pkgcrate.NewStore(k8sClient).GetRegistry(ctx, "catalog")
		require.NoError(t, err)
		assert.Equal(t, "oci://ghcr.io/org/fork", got.Helm.URL)
	})

	t.Run("overwrite without a new token keeps the stored credential", func(t *testing.T) {
		c := crateArgs(t)
		var out bytes.Buffer
		withToken := pkgaddon.Registry{
			Name: "catalog",
			Helm: &pkgaddon.HelmSource{URL: "oci://ghcr.io/kubevela/catalog", Username: "robot", Token: "t0ken"},
		}
		require.NoError(t, addCrateRegistry(ctx, c, withToken, &out))

		k8sClient, err := c.GetClient()
		require.NoError(t, err)
		secretName := pkgcrate.CrateRegistrySecretPrefix + "catalog"
		var secretBefore corev1.Secret
		require.NoError(t, k8sClient.Get(ctx, client.ObjectKey{Namespace: velatypes.DefaultKubeVelaNS, Name: secretName}, &secretBefore),
			"the token must have been migrated to a secret")

		withoutToken := pkgaddon.Registry{
			Name: "catalog",
			Helm: &pkgaddon.HelmSource{URL: "oci://ghcr.io/org/fork"},
		}
		require.NoError(t, addCrateRegistry(ctx, c, withoutToken, &out))

		after, err := pkgcrate.NewStore(k8sClient).GetRegistry(ctx, "catalog")
		require.NoError(t, err)
		assert.Equal(t, "oci://ghcr.io/org/fork", after.Helm.URL)
		assert.Equal(t, "t0ken", after.Helm.Token,
			"the stored token must survive an overwrite with no new token")

		var secretAfter corev1.Secret
		require.NoError(t, k8sClient.Get(ctx, client.ObjectKey{Namespace: velatypes.DefaultKubeVelaNS, Name: secretName}, &secretAfter),
			"the secret must not be orphaned or deleted")
		assert.Equal(t, "t0ken", string(secretAfter.Data["token"]))
	})
}

func TestUpdateCrateRegistry(t *testing.T) {
	ctx := context.Background()

	t.Run("updating a nonexistent registry errors", func(t *testing.T) {
		var out bytes.Buffer
		err := updateCrateRegistry(ctx, crateArgs(t), pkgaddon.Registry{
			Name: "catalog",
			Helm: &pkgaddon.HelmSource{URL: "oci://ghcr.io/kubevela/catalog"},
		}, &out)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "catalog")
	})

	t.Run("updating an existing registry changes it", func(t *testing.T) {
		c := crateArgs(t)
		var discard bytes.Buffer
		require.NoError(t, addCrateRegistry(ctx, c, pkgaddon.Registry{
			Name: "catalog",
			Helm: &pkgaddon.HelmSource{URL: "oci://ghcr.io/kubevela/catalog"},
		}, &discard))

		var out bytes.Buffer
		require.NoError(t, updateCrateRegistry(ctx, c, pkgaddon.Registry{
			Name: "catalog",
			Helm: &pkgaddon.HelmSource{URL: "oci://ghcr.io/org/fork"},
		}, &out))
		assert.Contains(t, out.String(), "catalog")

		k8sClient, err := c.GetClient()
		require.NoError(t, err)
		got, err := pkgcrate.NewStore(k8sClient).GetRegistry(ctx, "catalog")
		require.NoError(t, err)
		assert.Equal(t, "oci://ghcr.io/org/fork", got.Helm.URL)
	})

	t.Run("updating without a new token keeps the stored credential", func(t *testing.T) {
		c := crateArgs(t)
		var discard bytes.Buffer
		require.NoError(t, addCrateRegistry(ctx, c, pkgaddon.Registry{
			Name: "catalog",
			Helm: &pkgaddon.HelmSource{URL: "oci://ghcr.io/kubevela/catalog", Username: "robot", Token: "t0ken"},
		}, &discard))

		k8sClient, err := c.GetClient()
		require.NoError(t, err)
		secretName := pkgcrate.CrateRegistrySecretPrefix + "catalog"
		var secretBefore corev1.Secret
		require.NoError(t, k8sClient.Get(ctx, client.ObjectKey{Namespace: velatypes.DefaultKubeVelaNS, Name: secretName}, &secretBefore),
			"the token must have been migrated to a secret")

		require.NoError(t, updateCrateRegistry(ctx, c, pkgaddon.Registry{
			Name: "catalog",
			Helm: &pkgaddon.HelmSource{URL: "oci://ghcr.io/org/fork"},
		}, &discard))

		after, err := pkgcrate.NewStore(k8sClient).GetRegistry(ctx, "catalog")
		require.NoError(t, err)
		assert.Equal(t, "oci://ghcr.io/org/fork", after.Helm.URL)
		assert.Equal(t, "t0ken", after.Helm.Token,
			"the stored token must survive an update with no new token")

		var secretAfter corev1.Secret
		require.NoError(t, k8sClient.Get(ctx, client.ObjectKey{Namespace: velatypes.DefaultKubeVelaNS, Name: secretName}, &secretAfter),
			"the secret must not be orphaned or deleted")
		assert.Equal(t, "t0ken", string(secretAfter.Data["token"]))
	})
}

func TestListCrateRegistry(t *testing.T) {
	ctx := context.Background()

	t.Run("empty store prints headers only", func(t *testing.T) {
		var out bytes.Buffer
		require.NoError(t, listCrateRegistry(ctx, crateArgs(t), &out))

		printed := out.String()
		for _, header := range []string{"NAME", "TYPE", "URL", "PATH"} {
			assert.Contains(t, printed, header)
		}

		var rows []string
		for _, line := range strings.Split(printed, "\n") {
			if strings.TrimSpace(line) != "" {
				rows = append(rows, line)
			}
		}
		assert.Len(t, rows, 1, "expected only the header row, got: %q", printed)
	})

	t.Run("prints git and oci rows sorted by name", func(t *testing.T) {
		// A git row renders its type and path beside the OCI one.
		c := crateArgs(t)
		var discard bytes.Buffer
		require.NoError(t, addCrateRegistry(ctx, c, pkgaddon.Registry{
			Name: "zzz-oci",
			Helm: &pkgaddon.HelmSource{URL: "oci://ghcr.io/org/crates"},
		}, &discard))
		require.NoError(t, addCrateRegistry(ctx, c, pkgaddon.Registry{
			Name: "catalog",
			Git:  &pkgaddon.GitAddonSource{URL: "https://github.com/kubevela/catalog", Path: "crate"},
		}, &discard))

		var out bytes.Buffer
		require.NoError(t, listCrateRegistry(ctx, c, &out))
		printed := out.String()
		assert.Contains(t, printed, "catalog")
		assert.Contains(t, printed, "git")
		assert.Contains(t, printed, "crate")
		assert.Contains(t, printed, "zzz-oci")
		assert.Contains(t, printed, "oci")
		assert.Less(t, strings.Index(printed, "catalog"), strings.Index(printed, "zzz-oci"),
			"rows must be sorted by name")
	})

	t.Run("shows a chart repository with its type named", func(t *testing.T) {
		c := crateArgs(t)
		var discard bytes.Buffer
		require.NoError(t, addCrateRegistry(ctx, c, pkgaddon.Registry{
			Name: "legacy",
			Helm: &pkgaddon.HelmSource{URL: "https://charts.example.com/legacy"},
		}, &discard))

		var out bytes.Buffer
		require.NoError(t, listCrateRegistry(ctx, c, &out))
		printed := out.String()
		assert.Contains(t, printed, "legacy")
		assert.Contains(t, printed, "helm")
		assert.Contains(t, printed, "https://charts.example.com/legacy")
	})

	t.Run("lists the addon registries too, saying what each was added as", func(t *testing.T) {
		c := crateArgs(t)
		cli, err := c.GetClient()
		require.NoError(t, err)
		require.NoError(t, pkgaddon.NewRegistryDataStore(cli).AddRegistry(ctx, pkgaddon.Registry{
			Name: "KubeVela", Helm: &pkgaddon.HelmSource{URL: "https://kubevela.github.io/catalog/official"},
		}))
		var discard bytes.Buffer
		require.NoError(t, addCrateRegistry(ctx, c, pkgaddon.Registry{
			Name: "catalog", Helm: &pkgaddon.HelmSource{URL: "oci://ghcr.io/kubevela/crates"},
		}, &discard))

		var out bytes.Buffer
		require.NoError(t, listCrateRegistry(ctx, c, &out))
		assert.Equal(t, []string{
			"NAME    \tTYPE\tURL                                        \tPATH\tADDED AS",
			"catalog \toci \toci://ghcr.io/kubevela/crates              \t    \tcrate   ",
			"KubeVela\thelm\thttps://kubevela.github.io/catalog/official\t    \taddon   ",
		}, tableRows(out.String()))
	})
}

// tableRows splits a uitable print into rows.
func tableRows(printed string) []string {
	return strings.Split(strings.TrimRight(printed, "\n"), "\n")
}

func TestGetCrateRegistry(t *testing.T) {
	ctx := context.Background()

	t.Run("prints the named registry", func(t *testing.T) {
		c := crateArgs(t)
		var discard bytes.Buffer
		require.NoError(t, addCrateRegistry(ctx, c, pkgaddon.Registry{
			Name: "catalog",
			Helm: &pkgaddon.HelmSource{URL: "oci://ghcr.io/kubevela/catalog"},
		}, &discard))

		var out bytes.Buffer
		require.NoError(t, getCrateRegistry(ctx, c, "catalog", &out))
		assert.Contains(t, out.String(), "catalog")
		assert.Contains(t, out.String(), "oci://ghcr.io/kubevela/catalog")
	})

	t.Run("unknown name errors", func(t *testing.T) {
		var out bytes.Buffer
		err := getCrateRegistry(ctx, crateArgs(t), "nope", &out)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "nope")
	})

	t.Run("a chart repository prints its type", func(t *testing.T) {
		c := crateArgs(t)
		var discard bytes.Buffer
		require.NoError(t, addCrateRegistry(ctx, c, pkgaddon.Registry{
			Name: "legacy",
			Helm: &pkgaddon.HelmSource{URL: "https://charts.example.com/legacy", Username: "robot"},
		}, &discard))

		var out bytes.Buffer
		require.NoError(t, getCrateRegistry(ctx, c, "legacy", &out))
		assert.Contains(t, out.String(), "helm")
		assert.Contains(t, out.String(), "https://charts.example.com/legacy")
	})

	t.Run("an addon registry prints as added", func(t *testing.T) {
		c := crateArgs(t)
		cli, err := c.GetClient()
		require.NoError(t, err)
		require.NoError(t, pkgaddon.NewRegistryDataStore(cli).AddRegistry(ctx, pkgaddon.Registry{
			Name: "team", Gitlab: &pkgaddon.GitlabAddonSource{URL: "https://gitlab.com", Repo: "o/r", Path: "crates"},
		}))

		var out bytes.Buffer
		require.NoError(t, getCrateRegistry(ctx, c, "team", &out))
		assert.Contains(t, out.String(), "gitlab")
		assert.Contains(t, out.String(), "addon")
	})
}

func TestCrateRegistryNamesAreSharedWithAddonRegistries(t *testing.T) {
	ctx := context.Background()
	c := crateArgs(t)
	cli, err := c.GetClient()
	require.NoError(t, err)
	require.NoError(t, pkgaddon.NewRegistryDataStore(cli).AddRegistry(ctx, pkgaddon.Registry{
		Name: "KubeVela", Helm: &pkgaddon.HelmSource{URL: "https://kubevela.github.io/catalog/official"},
	}))

	var out bytes.Buffer
	err = addCrateRegistry(ctx, c, pkgaddon.Registry{Name: "KubeVela", Helm: &pkgaddon.HelmSource{URL: "oci://ghcr.io/x"}}, &out)
	require.Error(t, err)
	assert.Equal(t, `registry "KubeVela" is already an addon registry`, err.Error())

	err = deleteCrateRegistry(ctx, c, "KubeVela", &out)
	require.Error(t, err)
	assert.Equal(t, `registry "KubeVela" is an addon registry; change it with "vela addon registry"`, err.Error())
}

func TestDeleteCrateRegistry(t *testing.T) {
	ctx := context.Background()

	t.Run("removes only the named registry", func(t *testing.T) {
		c := crateArgs(t)
		var discard bytes.Buffer
		require.NoError(t, addCrateRegistry(ctx, c, pkgaddon.Registry{
			Name: "catalog",
			Helm: &pkgaddon.HelmSource{URL: "oci://ghcr.io/kubevela/catalog"},
		}, &discard))
		require.NoError(t, addCrateRegistry(ctx, c, pkgaddon.Registry{
			Name: "mine",
			Helm: &pkgaddon.HelmSource{URL: "oci://ghcr.io/org/mine"},
		}, &discard))

		var out bytes.Buffer
		require.NoError(t, deleteCrateRegistry(ctx, c, "catalog", &out))
		assert.Contains(t, out.String(), "catalog")

		k8sClient, err := c.GetClient()
		require.NoError(t, err)
		store := pkgcrate.NewStore(k8sClient)

		_, err = store.GetRegistry(ctx, "catalog")
		assert.True(t, apierrors.IsNotFound(err))

		remaining, err := store.GetRegistry(ctx, "mine")
		require.NoError(t, err)
		assert.Equal(t, "mine", remaining.Name)
	})

	t.Run("unknown name errors and changes nothing", func(t *testing.T) {
		c := crateArgs(t)
		var discard bytes.Buffer
		require.NoError(t, addCrateRegistry(ctx, c, pkgaddon.Registry{
			Name: "catalog",
			Helm: &pkgaddon.HelmSource{URL: "oci://ghcr.io/kubevela/catalog"},
		}, &discard))

		var out bytes.Buffer
		err := deleteCrateRegistry(ctx, c, "nope", &out)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "nope")

		k8sClient, err2 := c.GetClient()
		require.NoError(t, err2)
		_, err2 = pkgcrate.NewStore(k8sClient).GetRegistry(ctx, "catalog")
		assert.NoError(t, err2, "the existing registry must be untouched")
	})

	t.Run("removes an entry ResolveRegistry would reject as unsupported", func(t *testing.T) {
		// delete must be able to clean up a bad entry, so it cannot go
		// through the strict ResolveRegistry the way get does.
		c := crateArgs(t)
		var discard bytes.Buffer
		require.NoError(t, addCrateRegistry(ctx, c, pkgaddon.Registry{
			Name: "legacy",
			Helm: &pkgaddon.HelmSource{URL: "https://charts.example.com/legacy"},
		}, &discard))

		var out bytes.Buffer
		require.NoError(t, deleteCrateRegistry(ctx, c, "legacy", &out))
		assert.Contains(t, out.String(), "legacy")

		k8sClient, err := c.GetClient()
		require.NoError(t, err)
		_, err = pkgcrate.NewStore(k8sClient).GetRegistry(ctx, "legacy")
		assert.True(t, apierrors.IsNotFound(err))
	})
}

func TestCrateRegistryFromArgsGit(t *testing.T) {
	t.Run("a git repository with a path, token and the default tag format", func(t *testing.T) {
		reg, err := parseCrateRegistry([]string{"team"}, "--git=https://github.com/org/crates.git", "--path=crates", "--token=t0ken")
		require.NoError(t, err)
		require.NotNil(t, reg.Git)
		assert.Nil(t, reg.Helm)
		assert.Equal(t, pkgaddon.GitAddonSource{URL: "https://github.com/org/crates.git", Path: "crates", Token: "t0ken"}, *reg.Git)
	})

	t.Run("a one-crate repository tags v<version>", func(t *testing.T) {
		reg, err := parseCrateRegistry([]string{"kit"}, "--git=https://github.com/org/kit", "--tag-format=v{version}")
		require.NoError(t, err)
		assert.Equal(t, "v{version}", reg.Git.TagFormat)
	})

	t.Run("--type git takes the positional URL", func(t *testing.T) {
		reg, err := parseCrateRegistry([]string{"team", "https://github.com/org/crates"}, "--type=git")
		require.NoError(t, err)
		assert.Equal(t, "https://github.com/org/crates", reg.Git.URL)
	})

	for name, tc := range map[string]struct {
		args  []string
		flags []string
		want  string
	}{
		"ssh":                {[]string{"team"}, []string{"--git=git@github.com:org/crates.git"}, "https"},
		"a token over http":  {[]string{"team"}, []string{"--git=http://git.internal/crates.git", "--token=t"}, "https"},
		"an unknown format":  {[]string{"team"}, []string{"--git=https://github.com/org/crates", "--tag-format=release-{version}"}, "{name}-{version}"},
		"a path outside":     {[]string{"team"}, []string{"--git=https://github.com/org/crates", "--path=../x"}, "path"},
		"a URL twice":        {[]string{"team", "https://github.com/org/crates"}, []string{"--git=https://github.com/org/crates"}, "--git"},
		"an OCI username":    {[]string{"team"}, []string{"--git=https://github.com/org/crates", "--username=robot", "--password=p"}, "--token"},
		"git flags for oci":  {[]string{"team", "oci://ghcr.io/org/crates"}, []string{"--path=crates"}, "--git"},
		"a .git URL for oci": {[]string{"team", "git@github.com:org/crates.git"}, nil, "--git"},
		"https is not git":   {[]string{"team", "https://github.com/org/crates"}, nil, "--git"},
	} {
		t.Run("refuses "+name, func(t *testing.T) {
			_, err := parseCrateRegistry(tc.args, tc.flags...)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
		})
	}
}

func TestAddCrateRegistryKeepsAGitToken(t *testing.T) {
	ctx := context.Background()
	c := crateArgs(t)
	var out bytes.Buffer
	require.NoError(t, addCrateRegistry(ctx, c, pkgaddon.Registry{Name: "team",
		Git: &pkgaddon.GitAddonSource{URL: "https://github.com/org/crates", Token: "t0ken"}}, &out))
	require.NoError(t, addCrateRegistry(ctx, c, pkgaddon.Registry{Name: "team",
		Git: &pkgaddon.GitAddonSource{URL: "https://github.com/org/crates", Path: "crates"}}, &out))

	k8sClient, err := c.GetClient()
	require.NoError(t, err)
	got, err := pkgcrate.ResolveRegistry(ctx, pkgcrate.NewStore(k8sClient), "team")
	require.NoError(t, err)
	assert.Equal(t, "t0ken", got.Git.Token, "re-adding the same repository without a token keeps the stored one")
	assert.Equal(t, "crates", got.Git.Path)

	out.Reset()
	require.NoError(t, getCrateRegistry(ctx, c, "team", &out))
	assert.Contains(t, out.String(), "git")
	assert.Contains(t, out.String(), "https://github.com/org/crates")
	assert.NotContains(t, out.String(), "t0ken")
}
