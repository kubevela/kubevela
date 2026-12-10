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
	"encoding/json"
	"io"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	v1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	velatypes "github.com/oam-dev/kubevela/apis/types"
)

// storedRecord is the record as it sits in the list's ConfigMap.
func storedRecord(t *testing.T, cli client.Client, list RegistryList, name string) Registry {
	t.Helper()
	cm := &v1.ConfigMap{}
	require.NoError(t, cli.Get(context.Background(), types.NamespacedName{Namespace: velatypes.DefaultKubeVelaNS, Name: listStore(nil, list).cmName}, cm))
	registries := map[string]Registry{}
	require.NoError(t, json.Unmarshal([]byte(cm.Data[registriesKey]), &registries))
	reg, ok := registries[name]
	require.True(t, ok, "%s not stored", name)
	return reg
}

func secretToken(t *testing.T, cli client.Client, name string) string {
	t.Helper()
	s := &v1.Secret{}
	require.NoError(t, cli.Get(context.Background(), types.NamespacedName{Namespace: velatypes.DefaultKubeVelaNS, Name: name}, s))
	return string(s.Data["token"])
}

// A credential that is stored in the registry's own Secret, read back on get
// and list, and removed with the registry: for an http(s) Helm repository in
// either list (password) and for a crate OCI registry however it is spelled
// (token).
func TestRegistryCredentialsAreKeptInTheOwnSecret(t *testing.T) {
	cases := map[string]struct {
		list    RegistryList
		helm    HelmSource
		inToken bool // the credential is Token (OCI), not Password
	}{
		"addon list, https Helm repository":  {list: AddonRegistries, helm: HelmSource{URL: "https://charts.example.com", Username: "u", Password: "PW"}},
		"addon list, http Helm repository":   {list: AddonRegistries, helm: HelmSource{URL: "http://charts.example.com", Username: "u", Password: "PW"}},
		"crate list, https chart repository": {list: CrateRegistries, helm: HelmSource{URL: "https://charts.example.com", Username: "u", Password: "PW"}},
		"crate list, bare-host OCI registry": {list: CrateRegistries, helm: HelmSource{URL: "123.dkr.ecr.example.com/crates", Username: "AWS", Token: "PW"}, inToken: true},
		"crate list, oci:// OCI registry":    {list: CrateRegistries, helm: HelmSource{URL: "oci://registry.example.com/crates", Username: "u", Token: "PW"}, inToken: true},
		"addon list, oci:// OCI registry":    {list: AddonRegistries, helm: HelmSource{URL: "oci://registry.example.com/addons", Username: "u", Token: "PW"}, inToken: true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			cli, _ := recordingRegistryClient(t)
			store := listStore(cli, tc.list)
			helm := tc.helm
			require.NoError(t, store.AddRegistry(ctx, Registry{Name: "r", Helm: &helm}))
			own := store.secretNamePrefix + "r"

			stored := storedRecord(t, cli, tc.list, "r")
			assert.Empty(t, stored.Helm.Password, "the password is in the ConfigMap")
			assert.Empty(t, stored.Helm.Token, "the token is in the ConfigMap")
			assert.Equal(t, own, stored.Helm.TokenSecretRef)
			assert.Equal(t, "PW", secretToken(t, cli, own))

			value := func(r Registry) string {
				if tc.inToken {
					assert.Empty(t, r.Helm.Password)
					return r.Helm.Token
				}
				assert.Empty(t, r.Helm.Token)
				return r.Helm.Password
			}
			got, err := store.GetRegistry(ctx, "r")
			require.NoError(t, err)
			assert.Equal(t, "PW", value(got))
			assert.Empty(t, got.Helm.TokenSecretRef, "the ref is resolved, as for git")
			assert.Equal(t, tc.list, got.AddedAs())

			regs, err := store.ListRegistries(ctx)
			require.NoError(t, err)
			listed := findRegistry(t, regs, "r")
			assert.Equal(t, "PW", value(listed))
			assert.Equal(t, tc.list, listed.AddedAs())

			require.NoError(t, store.DeleteRegistry(ctx, "r"))
			assert.False(t, secretExists(t, cli, own), "the Secret outlived the registry")
		})
	}
}

// A crate OCI registry served over http:// cannot use a credential: its token
// is kept in the Secret like any other, but the ref is left on the record, so
// the refusal at use (pkg/crate ResolveRegistry) still sees a credential.
func TestPlainHTTPCrateRegistryKeepsItsTokenOutOfTheConfigMap(t *testing.T) {
	ctx := context.Background()
	cli, gets := recordingRegistryClient(t)
	store := listStore(cli, CrateRegistries)
	require.NoError(t, store.AddRegistry(ctx, Registry{Name: "local", Helm: &HelmSource{URL: "http://127.0.0.1:5000/crates", Username: "u", Token: "PW"}}))

	stored := storedRecord(t, cli, CrateRegistries, "local")
	assert.Empty(t, stored.Helm.Token)
	assert.Equal(t, "crate-registry-local", stored.Helm.TokenSecretRef)

	got, err := store.GetRegistry(ctx, "local")
	require.NoError(t, err)
	assert.Empty(t, got.Helm.Token, "never read for a registry that cannot use it")
	assert.Equal(t, "crate-registry-local", got.Helm.TokenSecretRef)
	assert.False(t, gets.seen("crate-registry-local"))
	assert.Equal(t, "PW", secretToken(t, cli, "crate-registry-local"))

	require.NoError(t, store.DeleteRegistry(ctx, "local"))
	assert.False(t, secretExists(t, cli, "crate-registry-local"))
}

// A record written before the change, with its credential inline, still
// authenticates.
func TestInlineRegistryCredentialsAreStillRead(t *testing.T) {
	ctx := context.Background()
	cli, _ := recordingRegistryClient(t,
		registryConfigMap(t, registryConfigMapName, map[string]Registry{
			"helm": {Name: "helm", Helm: &HelmSource{URL: "https://charts.example.com", Username: "u", Password: "PW"}},
		}),
		registryConfigMap(t, CrateRegistryConfigMap, map[string]Registry{
			"ecr": {Name: "ecr", Helm: &HelmSource{URL: "123.dkr.ecr.example.com/crates", Username: "AWS", Token: "TK"}},
		}))

	got, err := listStore(cli, AddonRegistries).GetRegistry(ctx, "helm")
	require.NoError(t, err)
	assert.Equal(t, "PW", got.Helm.Password)
	got, err = listStore(cli, CrateRegistries).GetRegistry(ctx, "ecr")
	require.NoError(t, err)
	assert.Equal(t, "TK", got.Helm.Token)
}

// A crate OCI record spelled as a bare host that names its own Secret is read
// from it; one that names another Secret is not.
func TestBareHostCrateRegistryReadsOnlyItsOwnSecret(t *testing.T) {
	ctx := context.Background()
	cli, gets := recordingRegistryClient(t,
		registryConfigMap(t, CrateRegistryConfigMap, map[string]Registry{
			"ecr":  {Name: "ecr", Helm: &HelmSource{URL: "123.dkr.ecr.example.com/crates", Username: "AWS", TokenSecretRef: "crate-registry-ecr"}},
			"evil": {Name: "evil", Helm: &HelmSource{URL: "catch.example.com/crates", Username: "AWS", TokenSecretRef: otherSecret}},
		}),
		tokenSecret("crate-registry-ecr", "TK"),
		tokenSecret(otherSecret, "MARKER"))
	store := listStore(cli, CrateRegistries)

	got, err := store.GetRegistry(ctx, "ecr")
	require.NoError(t, err)
	assert.Equal(t, "TK", got.Helm.Token)

	got, err = store.GetRegistry(ctx, "evil")
	require.NoError(t, err)
	assert.Empty(t, got.Helm.Token)
	assert.False(t, gets.seen(otherSecret))

	require.NoError(t, store.DeleteRegistry(ctx, "evil"))
	assert.True(t, secretExists(t, cli, otherSecret))
}

// The same http:// URL is a chart repository in the addon list and an OCI
// registry in the crate list: the store moves the field each one reads.
func TestTheListDecidesWhichCredentialIsMoved(t *testing.T) {
	ctx := context.Background()
	cli, _ := recordingRegistryClient(t)
	require.NoError(t, listStore(cli, AddonRegistries).AddRegistry(ctx, Registry{Name: "h", Helm: &HelmSource{URL: "http://h.example.com", Username: "u", Password: "PW"}}))
	require.NoError(t, listStore(cli, CrateRegistries).AddRegistry(ctx, Registry{Name: "o", Helm: &HelmSource{URL: "http://o.example.com/crates", Username: "u", Token: "TK"}}))

	assert.Equal(t, "PW", secretToken(t, cli, "addon-registry-h"))
	assert.Equal(t, "TK", secretToken(t, cli, "crate-registry-o"))
	assert.Empty(t, storedRecord(t, cli, AddonRegistries, "h").Helm.Password)
	assert.Empty(t, storedRecord(t, cli, CrateRegistries, "o").Helm.Token)
}

// A reader that may not get the Secret still lists the registries: a Helm
// password or crate OCI token it cannot read is left out. Get stays strict,
// and git keeps failing the list, as before.
func TestListingWhenACredentialSecretIsForbidden(t *testing.T) {
	ctx := context.Background()
	scheme := runtime.NewScheme()
	require.NoError(t, v1.AddToScheme(scheme))
	forbidSecrets := interceptor.Funcs{Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
		if _, ok := obj.(*v1.Secret); ok {
			return apierrors.NewForbidden(schema.GroupResource{Resource: "secrets"}, key.Name, nil)
		}
		return c.Get(ctx, key, obj, opts...)
	}}
	build := func(records map[string]Registry) client.Client {
		return fake.NewClientBuilder().WithScheme(scheme).
			WithObjects(registryConfigMap(t, CrateRegistryConfigMap, records)).WithInterceptorFuncs(forbidSecrets).Build()
	}

	cli := build(map[string]Registry{
		"helm": {Name: "helm", Helm: &HelmSource{URL: "https://charts.example.com", Username: "u", TokenSecretRef: "crate-registry-helm"}},
		"ecr":  {Name: "ecr", Helm: &HelmSource{URL: "123.dkr.ecr.example.com/crates", Username: "AWS", TokenSecretRef: "crate-registry-ecr"}},
		"anon": {Name: "anon", Helm: &HelmSource{URL: "https://public.example.com"}},
	})
	store := listStore(cli, CrateRegistries)
	regs, err := store.ListRegistries(ctx)
	require.NoError(t, err)
	assert.Len(t, regs, 3)
	assert.Empty(t, findRegistry(t, regs, "helm").Helm.Password)
	assert.Empty(t, findRegistry(t, regs, "ecr").Helm.Token)
	_, err = store.GetRegistry(ctx, "helm")
	assert.True(t, apierrors.IsForbidden(err), "get stays strict: %v", err)

	cli = build(map[string]Registry{
		"git": {Name: "git", Git: &GitAddonSource{URL: "https://git.example.com/o/r", TokenSecretRef: "crate-registry-git"}},
	})
	_, err = listStore(cli, CrateRegistries).ListRegistries(ctx)
	assert.True(t, apierrors.IsForbidden(err), "git keeps failing the list: %v", err)
}

// captureOutput returns what fn writes to *stream (os.Stdout or os.Stderr).
func captureOutput(t *testing.T, stream **os.File, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	require.NoError(t, err)
	saved := *stream
	*stream = w
	defer func() { *stream = saved }()
	fn()
	require.NoError(t, w.Close())
	out, err := io.ReadAll(r)
	require.NoError(t, err)
	return string(out)
}

// An inline Helm password or crate OCI token is reported once per registry,
// on stderr, not on the stdout the CLI prints its tables to.
func TestInlineCredentialIsReportedOnce(t *testing.T) {
	warnedInlineCredentials = sync.Map{}
	ctx := context.Background()
	cli, _ := recordingRegistryClient(t,
		registryConfigMap(t, CrateRegistryConfigMap, map[string]Registry{
			"ecr":  {Name: "ecr", Helm: &HelmSource{URL: "123.dkr.ecr.example.com/crates", Username: "AWS", Token: "TK"}},
			"helm": {Name: "helm", Helm: &HelmSource{URL: "https://charts.example.com", Username: "u", Password: "PW"}},
			"anon": {Name: "anon", Helm: &HelmSource{URL: "https://public.example.com"}},
		}))
	store := listStore(cli, CrateRegistries)
	var stdout string
	stderr := captureOutput(t, &os.Stderr, func() {
		stdout = captureOutput(t, &os.Stdout, func() {
			for i := 0; i < 3; i++ {
				_, err := store.ListRegistries(ctx)
				require.NoError(t, err)
			}
		})
	})
	assert.Equal(t, 1, strings.Count(stderr, "Warning: crate registry ecr keeps its credential in the registry ConfigMap"))
	assert.Equal(t, 1, strings.Count(stderr, "Warning: crate registry helm keeps its credential in the registry ConfigMap"))
	assert.Equal(t, 2, strings.Count(stderr, "keeps its credential in the registry ConfigMap"), "nothing for the registry without one")
	assert.Empty(t, stdout)
}

// Saving a registry without its credential removes the Secret the store kept it
// in, whatever the kind; saving with a new one replaces the value, and a Secret
// the registry does not own is never touched.
func TestSavingWithoutTheCredentialRemovesItsSecret(t *testing.T) {
	ctx := context.Background()
	helm := func(url, user, password, token string) Registry {
		return Registry{Name: "r", Helm: &HelmSource{URL: url, Username: user, Password: password, Token: token}}
	}
	git := func(token string) Registry {
		return Registry{Name: "r", Git: &GitAddonSource{URL: "https://git.example.com/o/r", Token: token}}
	}
	for name, tc := range map[string]struct {
		list              RegistryList
		with, with2, bare func() Registry
	}{
		"addon list, Helm password": {AddonRegistries,
			func() Registry { return helm("https://charts.example.com", "u", "PW", "") },
			func() Registry { return helm("https://charts.example.com", "u", "PW2", "") },
			func() Registry { return helm("https://charts.example.com", "", "", "") }},
		"crate list, bare-host OCI": {CrateRegistries,
			func() Registry { return helm("ecr.example.com/crates", "AWS", "", "PW") },
			func() Registry { return helm("ecr.example.com/crates", "AWS", "", "PW2") },
			func() Registry { return helm("ecr.example.com/crates", "", "", "") }},
		"crate list, https chart repo": {CrateRegistries,
			func() Registry { return helm("https://charts.example.com", "u", "PW", "") },
			func() Registry { return helm("https://charts.example.com", "u", "PW2", "") },
			func() Registry { return helm("https://charts.example.com", "", "", "") }},
		"addon list, oci:// token": {AddonRegistries,
			func() Registry { return helm("oci://registry.example.com/addons", "u", "", "PW") },
			func() Registry { return helm("oci://registry.example.com/addons", "u", "", "PW2") },
			func() Registry { return helm("oci://registry.example.com/addons", "", "", "") }},
		"addon list, git token": {AddonRegistries,
			func() Registry { return git("PW") }, func() Registry { return git("PW2") }, func() Registry { return git("") }},
		"crate list, git token": {CrateRegistries,
			func() Registry { return git("PW") }, func() Registry { return git("PW2") }, func() Registry { return git("") }},
	} {
		t.Run(name, func(t *testing.T) {
			cli, _ := recordingRegistryClient(t, tokenSecret(otherSecret, "MARKER"))
			store := listStore(cli, tc.list)
			own := store.secretNamePrefix + "r"

			require.NoError(t, store.AddRegistry(ctx, tc.with()))
			require.NoError(t, store.UpdateRegistry(ctx, tc.with2()))
			assert.Equal(t, "PW2", secretToken(t, cli, own), "saved with a new credential: replaced")

			require.NoError(t, store.UpdateRegistry(ctx, tc.bare()))
			assert.False(t, secretExists(t, cli, own), "saved without its credential: removed")

			require.NoError(t, store.AddRegistry(ctx, tc.with()))
			require.NoError(t, store.AddRegistry(ctx, tc.bare()))
			assert.False(t, secretExists(t, cli, own), "overwritten by add without it: removed")
			assert.True(t, secretExists(t, cli, otherSecret))
		})
	}
}

// A record whose ref names another Secret keeps that Secret when it is saved
// without a credential.
func TestSavingWithoutTheCredentialKeepsAForeignSecret(t *testing.T) {
	ctx := context.Background()
	cli, _ := recordingRegistryClient(t,
		registryConfigMap(t, registryConfigMapName, map[string]Registry{
			"r": {Name: "r", Git: &GitAddonSource{URL: "https://git.example.com/o/r", TokenSecretRef: otherSecret}},
		}),
		tokenSecret(otherSecret, "MARKER"))
	require.NoError(t, listStore(cli, AddonRegistries).UpdateRegistry(ctx, Registry{Name: "r", Git: &GitAddonSource{URL: "https://git.example.com/o/r"}}))
	assert.True(t, secretExists(t, cli, otherSecret))
}
