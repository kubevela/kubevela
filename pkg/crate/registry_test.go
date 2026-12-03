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
	"encoding/json"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	velatypes "github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/registry/component"
)

// ociRegistry builds an OCI-sourced registry entry, the only kind crates
// resolve. An OCI registry is a Helm source carrying the oci:// scheme.
func ociRegistry(name string) component.Registry {
	return component.Registry{
		Name: name,
		Helm: &component.HelmSource{URL: "oci://registry.example.com/" + name},
	}
}

// gitRegistry builds a git-sourced registry entry.
func gitRegistry(name string) component.Registry {
	return component.Registry{
		Name: name,
		Git: &component.GitAddonSource{
			URL:  "https://github.com/org/" + name,
			Path: "crate",
		},
	}
}

// helmRegistry builds a Helm chart repository entry, read through its
// index.yaml.
func helmRegistry(name string) component.Registry {
	return component.Registry{
		Name: name,
		Helm: &component.HelmSource{URL: "https://charts.example.com/" + name},
	}
}

// failingListStore is a RegistryDataStore stub whose ListRegistries always
// fails with a fixed error. Embedding a nil RegistryDataStore and overriding
// only ListRegistries keeps this to the one method the read-failure test
// needs, without fabricating a fake client that fails in some specific way.
type failingListStore struct {
	component.RegistryDataStore
	err error
}

func (f failingListStore) ListRegistries(context.Context) ([]component.Registry, error) {
	return nil, f.err
}

// crateStoreWith returns a store backed by a fake client holding the crate
// registry ConfigMap populated with the given entries. With no entries, the
// ConfigMap is absent entirely, which is what a cluster looks like before the
// chart is installed.
func crateStoreWith(t *testing.T, registries ...component.Registry) component.RegistryDataStore {
	t.Helper()
	return listsStoreWith(t, registries, nil)
}

// listsStoreWith is crateStoreWith with an addon registry list as well.
func listsStoreWith(t *testing.T, crates, addons []component.Registry) component.RegistryDataStore {
	t.Helper()
	scheme := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(scheme))

	builder := fake.NewClientBuilder().WithScheme(scheme)
	for cmName, registries := range map[string][]component.Registry{CrateRegistryConfigMap: crates, "vela-addon-registry": addons} {
		if len(registries) == 0 {
			continue
		}
		byName := map[string]component.Registry{}
		for _, reg := range registries {
			byName[reg.Name] = reg
		}
		body, err := json.Marshal(byName)
		require.NoError(t, err)
		builder = builder.WithObjects(&corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{
				Name:      cmName,
				Namespace: velatypes.DefaultKubeVelaNS,
			},
			Data: map[string]string{"registries": string(body)},
		})
	}
	var cli client.Client = builder.Build()
	return NewStore(cli)
}

func TestResolveRegistry(t *testing.T) {
	ctx := context.Background()

	t.Run("named registry resolves", func(t *testing.T) {
		got, err := ResolveRegistry(ctx, crateStoreWith(t, ociRegistry("catalog"), ociRegistry("mine")), "mine")
		require.NoError(t, err)
		assert.Equal(t, "mine", got.Name)
		assert.Equal(t, "oci://registry.example.com/mine", got.Helm.URL)
	})

	t.Run("unknown name lists what exists", func(t *testing.T) {
		_, err := ResolveRegistry(ctx, crateStoreWith(t, ociRegistry("catalog")), "nope")
		require.Error(t, err)
		assert.Contains(t, err.Error(), `"nope"`)
		assert.Contains(t, err.Error(), "catalog")
	})

	t.Run("a single registry is the default", func(t *testing.T) {
		got, err := ResolveRegistry(ctx, crateStoreWith(t, ociRegistry("mine")), "")
		require.NoError(t, err)
		assert.Equal(t, "mine", got.Name)
	})

	t.Run("catalog wins when several exist", func(t *testing.T) {
		store := crateStoreWith(t, ociRegistry("mine"), ociRegistry("catalog"), ociRegistry("other"))
		got, err := ResolveRegistry(ctx, store, "")
		require.NoError(t, err)
		assert.Equal(t, DefaultRegistryName, got.Name)
	})

	t.Run("several registries and no catalog is ambiguous", func(t *testing.T) {
		_, err := ResolveRegistry(ctx, crateStoreWith(t, ociRegistry("mine"), ociRegistry("other")), "")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "--registry")
		assert.Contains(t, err.Error(), "mine")
		assert.Contains(t, err.Error(), "other")
	})

	t.Run("a stored URL carrying credentials is refused without them", func(t *testing.T) {
		for name, c := range map[string]struct{ url, password string }{
			"bare oci":                       {"kituser:s3cret-pass@oci.example.com/crates", "s3cret-pass"},
			"oci":                            {"oci://kituser:s3cret-pass@oci.example.com/crates", "s3cret-pass"},
			"helm repo":                      {"https://kituser:s3cret-pass@charts.example.com", "s3cret-pass"},
			"slash in an unescaped password": {"oci://kituser:s3cret/pass@oci.example.com/crates", "s3cret/pass"},
			"bad escape in the password":     {"oci://kituser:s3cret%zz-pass@oci.example.com/crates", "s3cret%zz-pass"},
		} {
			t.Run(name, func(t *testing.T) {
				reg := ociRegistry("leaky")
				reg.Helm.URL = c.url
				_, err := ResolveRegistry(ctx, crateStoreWith(t, reg), "leaky")
				require.Error(t, err)
				assert.Contains(t, err.Error(), `crate registry "leaky"`)
				assert.Contains(t, err.Error(), "vela crate registry update")
				assert.NotContains(t, err.Error(), c.password)
				assert.NotContains(t, err.Error(), "s3cret")
				assert.NotContains(t, err.Error(), "kituser")
			})
		}
		reg := gitRegistry("leaky-git")
		reg.Git.URL = "https://gituser:tok3n@github.com/org/team"
		_, err := ResolveRegistry(ctx, crateStoreWith(t, reg), "leaky-git")
		require.Error(t, err)
		assert.NotContains(t, err.Error(), "tok3n")
		assert.NotContains(t, err.Error(), "gituser")

		// A record written by hand can hold more than one source.
		multi := ociRegistry("leaky-multi")
		multi.Git = &component.GitAddonSource{URL: "https://gituser:tok3n@github.com/org/team"}
		_, err = ResolveRegistry(ctx, crateStoreWith(t, multi), "leaky-multi")
		require.Error(t, err, "every source is checked, not only the first")
		assert.NotContains(t, err.Error(), "tok3n")
		assert.NotContains(t, err.Error(), "gituser")
	})

	t.Run("empty store reports none configured", func(t *testing.T) {
		_, err := ResolveRegistry(ctx, crateStoreWith(t), "")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "no crate registry")
	})

	t.Run("a Helm chart repository is a crate registry", func(t *testing.T) {
		reg, err := ResolveRegistry(ctx, crateStoreWith(t, helmRegistry("museum")), "museum")
		require.NoError(t, err)
		assert.NotNil(t, reg.ChartRepositorySource())
	})

	t.Run("a git repository is a crate registry", func(t *testing.T) {
		reg, err := ResolveRegistry(ctx, crateStoreWith(t, gitRegistry("team")), "team")
		require.NoError(t, err)
		require.NotNil(t, reg.Git)
		assert.Equal(t, "https://github.com/org/team", reg.Git.URL)
	})

	t.Run("gitlab, gitee and OSS entries are crate registries", func(t *testing.T) {
		store := crateStoreWith(t,
			component.Registry{Name: "lab", Gitlab: &component.GitlabAddonSource{URL: "https://gitlab.com", Repo: "org/crates"}},
			component.Registry{Name: "tee", Gitee: &component.GiteeAddonSource{URL: "https://gitee.com/org/crates"}},
			component.Registry{Name: "bucket", OSS: &component.OSSAddonSource{Endpoint: "oss.example.com", Bucket: "b"}})
		for _, name := range []string{"lab", "tee", "bucket"} {
			_, err := ResolveRegistry(ctx, store, name)
			assert.NoError(t, err, name)
		}
	})

	t.Run("an addon registry resolves by name", func(t *testing.T) {
		store := listsStoreWith(t, []component.Registry{ociRegistry("catalog")},
			[]component.Registry{{Name: "KubeVela", Git: &component.GitAddonSource{URL: "https://github.com/kubevela/catalog/tree/master/addons"}}})
		reg, err := ResolveRegistry(ctx, store, "KubeVela")
		require.NoError(t, err)
		assert.Equal(t, component.AddonRegistries, reg.AddedAs())
	})

	t.Run("the crate list wins a name both lists hold", func(t *testing.T) {
		store := listsStoreWith(t, []component.Registry{ociRegistry("shared")}, []component.Registry{helmRegistry("shared")})
		reg, err := ResolveRegistry(ctx, store, "shared")
		require.NoError(t, err)
		assert.Equal(t, component.CrateRegistries, reg.AddedAs())
	})

	t.Run("the default comes from the crate list only", func(t *testing.T) {
		store := listsStoreWith(t, []component.Registry{ociRegistry("mine")}, []component.Registry{helmRegistry("KubeVela")})
		reg, err := ResolveRegistry(ctx, store, "")
		require.NoError(t, err)
		assert.Equal(t, "mine", reg.Name)

		_, err = ResolveRegistry(ctx, listsStoreWith(t, nil, []component.Registry{helmRegistry("KubeVela")}), "")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "no crate registry is configured")
	})

	t.Run("a git registry must be reached over https", func(t *testing.T) {
		for name, src := range map[string]*component.GitAddonSource{
			"ssh":             {URL: "git@github.com:org/crates.git"},
			"http with token": {URL: "http://git.example.com/crates.git", Token: "t"},
			"a bad format":    {URL: "https://github.com/org/crates", TagFormat: "release-{version}"},
		} {
			_, err := ResolveRegistry(ctx, crateStoreWith(t, component.Registry{Name: "team", Git: src}), "team")
			assert.Error(t, err, name)
		}
		_, err := ResolveRegistry(ctx, crateStoreWith(t, component.Registry{Name: "local", Git: &component.GitAddonSource{URL: "http://git.vela-system.svc/crates.git"}}), "local")
		assert.NoError(t, err, "a plain-HTTP repository without a token is fine")
	})
}

func TestNotFoundError(t *testing.T) {
	ctx := context.Background()

	t.Run("a read failure is reported, not mistaken for an empty store", func(t *testing.T) {
		failing := failingListStore{err: errors.New("configmaps is forbidden: user cannot list resource")}
		err := notFoundError(ctx, failing, "nope")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "nope")
		assert.Contains(t, err.Error(), "failed to list")
		assert.NotContains(t, err.Error(), "no crate registry is configured")
	})

	t.Run("a genuinely empty store says none are configured", func(t *testing.T) {
		err := notFoundError(ctx, crateStoreWith(t), "nope")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "nope")
		assert.Contains(t, err.Error(), "no crate registry is configured")
	})
}

func TestURLCarriesUserinfo(t *testing.T) {
	for raw, want := range map[string]bool{
		"oci://kituser:s3cret@ghcr.io/org/crates":      true,
		"kituser:s3cret@ghcr.io/org/crates":            true,
		"oci://kituser:s3cret/pass@ghcr.io/org/crates": true,
		"https://gituser:tok3n@github.com:x/org/team":  true,
		"https://tok3n@charts.example.com":             true,
		"kituser:pa://ss@ghcr.io/org/crates":           true,
		"git@github.com:org/catalog.git":               false,
		"ghcr.io/org/crates":                           false,
		"ghcr.io/org/crates/kit@sha256:abc":            false,
		"":                                             false,
	} {
		assert.Equal(t, want, URLCarriesUserinfo(raw), raw)
	}
}
