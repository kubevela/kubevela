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

// A reader that may not get the Secret still lists and gets the registries: a
// Helm password or crate OCI token it cannot read is left out. Git keeps
// failing both, as before.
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
	helm, err := store.GetRegistry(ctx, "helm")
	require.NoError(t, err)
	assert.Empty(t, helm.Helm.Password)
	assert.Equal(t, "https://charts.example.com", helm.Helm.URL)

	cli = build(map[string]Registry{
		"git": {Name: "git", Git: &GitAddonSource{URL: "https://git.example.com/o/r", TokenSecretRef: "crate-registry-git"}},
	})
	_, err = listStore(cli, CrateRegistries).ListRegistries(ctx)
	assert.True(t, apierrors.IsForbidden(err), "git keeps failing the list: %v", err)
	_, err = listStore(cli, CrateRegistries).GetRegistry(ctx, "git")
	assert.True(t, apierrors.IsForbidden(err), "git keeps failing get: %v", err)
}

// A caller that may not delete Secrets can still delete a registry whose Helm
// password or crate OCI token is in its own Secret, as it could before; the
// Secret is left, with a warning. A git token's Secret still has to go first.
func TestDeletingWhenTheCredentialSecretCannotBeDeleted(t *testing.T) {
	ctx := context.Background()
	scheme := runtime.NewScheme()
	require.NoError(t, v1.AddToScheme(scheme))
	forbidDelete := interceptor.Funcs{Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
		if _, ok := obj.(*v1.Secret); ok {
			return apierrors.NewForbidden(schema.GroupResource{Resource: "secrets"}, obj.GetName(), nil)
		}
		return c.Delete(ctx, obj, opts...)
	}}
	for name, tc := range map[string]struct {
		list RegistryList
		reg  Registry
	}{
		"addon list, Helm password": {AddonRegistries, Registry{Name: "r", Helm: &HelmSource{URL: "https://charts.example.com", Username: "u", Password: "PW"}}},
		"crate list, bare-host OCI": {CrateRegistries, Registry{Name: "r", Helm: &HelmSource{URL: "ecr.example.com/crates", Username: "AWS", Token: "PW"}}},
	} {
		t.Run(name, func(t *testing.T) {
			cli := fake.NewClientBuilder().WithScheme(scheme).WithInterceptorFuncs(forbidDelete).Build()
			store := listStore(cli, tc.list)
			own := store.secretNamePrefix + "r"
			require.NoError(t, store.AddRegistry(ctx, tc.reg))
			stderr := captureOutput(t, &os.Stderr, func() {
				require.NoError(t, store.DeleteRegistry(ctx, "r"))
			})
			regs, err := store.ListRegistries(ctx)
			require.NoError(t, err)
			assert.Empty(t, regs, "the registry is deleted")
			assert.True(t, secretExists(t, cli, own), "its Secret is left")
			assert.Contains(t, stderr, "Warning: Secret "+own+" is no longer used by its registry, but could not be deleted")
		})
	}

	// A registry without a credential may have no Secret: a refused delete is not reported.
	quiet := listStore(fake.NewClientBuilder().WithScheme(scheme).WithInterceptorFuncs(forbidDelete).Build(), AddonRegistries)
	require.NoError(t, quiet.AddRegistry(ctx, Registry{Name: "anon", Helm: &HelmSource{URL: "https://public.example.com"}}))
	stderr := captureOutput(t, &os.Stderr, func() {
		require.NoError(t, quiet.DeleteRegistry(ctx, "anon"))
	})
	assert.Empty(t, stderr)

	cli := fake.NewClientBuilder().WithScheme(scheme).WithInterceptorFuncs(forbidDelete).Build()
	store := listStore(cli, AddonRegistries)
	require.NoError(t, store.AddRegistry(ctx, Registry{Name: "g", Git: &GitAddonSource{URL: "https://git.example.com/o/r", Token: "PW"}}))
	err := store.DeleteRegistry(ctx, "g")
	assert.True(t, apierrors.IsForbidden(err), "git fails as before: %v", err)
	_, err = store.GetRegistry(ctx, "g")
	assert.NoError(t, err, "the git registry is kept")
}

// A ref to a Secret that is not the registry's own is reported once per
// registry, by name, on stderr.
func TestForeignSecretRefIsReportedOnce(t *testing.T) {
	warnedInlineCredentials = sync.Map{}
	ctx := context.Background()
	cli, _ := recordingRegistryClient(t,
		registryConfigMap(t, registryConfigMapName, map[string]Registry{
			"probe": {Name: "probe", Gitlab: &GitlabAddonSource{URL: "https://gitlab.example.com", Repo: "r", TokenSecretRef: otherSecret}},
		}),
		tokenSecret(otherSecret, "MARKER"))
	store := listStore(cli, AddonRegistries)
	var stdout string
	stderr := captureOutput(t, &os.Stderr, func() {
		stdout = captureOutput(t, &os.Stdout, func() {
			for i := 0; i < 3; i++ {
				_, err := store.ListRegistries(ctx)
				require.NoError(t, err)
			}
		})
	})
	assert.Equal(t, 1, strings.Count(stderr, `Warning: registry probe refers to token Secret "cluster-probe", which is not its own ("addon-registry-probe")`))
	assert.Empty(t, stdout)
}

// Saving a record over its own Secret with a ref to another Secret, which is
// never read, removes the own Secret and keeps the other.
func TestSavingWithAForeignRefRemovesTheOwnSecret(t *testing.T) {
	ctx := context.Background()
	for name, tc := range map[string]struct {
		with, foreign Registry
	}{
		"Helm password": {
			Registry{Name: "r", Helm: &HelmSource{URL: "https://charts.example.com", Username: "u", Password: "PW"}},
			Registry{Name: "r", Helm: &HelmSource{URL: "https://charts.example.com", Username: "u", TokenSecretRef: otherSecret}}},
		"git token": {
			Registry{Name: "r", Git: &GitAddonSource{URL: "https://git.example.com/o/r", Token: "PW"}},
			Registry{Name: "r", Git: &GitAddonSource{URL: "https://git.example.com/o/r", TokenSecretRef: otherSecret}}},
	} {
		t.Run(name, func(t *testing.T) {
			cli, _ := recordingRegistryClient(t, tokenSecret(otherSecret, "MARKER"))
			store := listStore(cli, AddonRegistries)
			require.NoError(t, store.AddRegistry(ctx, tc.with))
			require.True(t, secretExists(t, cli, "addon-registry-r"))
			require.NoError(t, store.UpdateRegistry(ctx, tc.foreign))
			assert.False(t, secretExists(t, cli, "addon-registry-r"), "own Secret removed")
			assert.True(t, secretExists(t, cli, otherSecret), "other Secret kept")
		})
	}
}

// captureOutput returns what fn writes to *stream (os.Stdout or os.Stderr).
func captureOutput(t *testing.T, stream **os.File, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	require.NoError(t, err)
	saved := *stream
	*stream = w
	// Restored and closed even when fn stops the test.
	defer func() {
		*stream = saved
		_ = w.Close()
		_ = r.Close()
	}()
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

// rewriteAsOlderClient saves the list the way a client from before the
// credential moved to a Secret would: its HelmSource has no ref.
func rewriteAsOlderClient(t *testing.T, cli client.Client, list RegistryList, edit func(map[string]Registry)) {
	t.Helper()
	ctx := context.Background()
	cm := &v1.ConfigMap{}
	require.NoError(t, cli.Get(ctx, types.NamespacedName{Namespace: velatypes.DefaultKubeVelaNS, Name: listStore(nil, list).cmName}, cm))
	registries := map[string]Registry{}
	require.NoError(t, json.Unmarshal([]byte(cm.Data[registriesKey]), &registries))
	for _, r := range registries {
		if r.Helm != nil {
			r.Helm.TokenSecretRef = ""
		}
	}
	edit(registries)
	b, err := json.Marshal(registries)
	require.NoError(t, err)
	cm.Data[registriesKey] = string(b)
	require.NoError(t, cli.Update(ctx, cm))
}

// A record whose ref an older client dropped still gets its credential from
// the registry's own Secret, reported once, and saving it again restores the
// ref. A Secret holding another kind of credential under the same name, such
// as a git token, is not used.
func TestDroppedRefIsReadFromTheOwnSecret(t *testing.T) {
	cases := map[string]struct {
		list    RegistryList
		helm    HelmSource
		inToken bool
	}{
		"addon list, https Helm repository":  {list: AddonRegistries, helm: HelmSource{URL: "https://charts.example.com", Username: "u", Password: "PW"}},
		"crate list, https chart repository": {list: CrateRegistries, helm: HelmSource{URL: "https://charts.example.com", Username: "u", Password: "PW"}},
		"crate list, bare-host OCI registry": {list: CrateRegistries, helm: HelmSource{URL: "123.dkr.ecr.example.com/crates", Username: "AWS", Token: "PW"}, inToken: true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			warnedInlineCredentials = sync.Map{}
			ctx := context.Background()
			cli, _ := recordingRegistryClient(t)
			store := listStore(cli, tc.list)
			helm := tc.helm
			require.NoError(t, store.AddRegistry(ctx, Registry{Name: "r", Helm: &helm}))
			require.NoError(t, store.AddRegistry(ctx, Registry{Name: "g", Git: &GitAddonSource{URL: "https://git.example.com/o/r", Token: "GIT-TOKEN"}}))
			other := HelmSource{URL: "https://catch.example.com"}
			if tc.inToken {
				other = HelmSource{URL: "catch.example.com/crates"}
			}
			rewriteAsOlderClient(t, cli, tc.list, func(registries map[string]Registry) {
				registries["g"] = Registry{Name: "g", Helm: &other}
			})
			require.Empty(t, storedRecord(t, cli, tc.list, "r").Helm.TokenSecretRef)

			value := func(r Registry) string {
				if tc.inToken {
					return r.Helm.Token
				}
				return r.Helm.Password
			}
			stderr := captureOutput(t, &os.Stderr, func() {
				for i := 0; i < 3; i++ {
					regs, err := store.ListRegistries(ctx)
					require.NoError(t, err)
					assert.Equal(t, "PW", value(findRegistry(t, regs, "r")))
					assert.Empty(t, value(findRegistry(t, regs, "g")), "a git token is not sent to a Helm or OCI host")
				}
				got, err := store.GetRegistry(ctx, "r")
				require.NoError(t, err)
				assert.Equal(t, "PW", value(got))
			})
			assert.Equal(t, 1, strings.Count(stderr, "Warning: registry r lost its reference to Secret "+store.secretNamePrefix+"r"))
			assert.NotContains(t, stderr, "registry g ")

			got, err := store.GetRegistry(ctx, "r")
			require.NoError(t, err)
			require.NoError(t, store.UpdateRegistry(ctx, got))
			assert.Equal(t, store.secretNamePrefix+"r", storedRecord(t, cli, tc.list, "r").Helm.TokenSecretRef, "saving again restores the ref")
		})
	}
}

// The own Secret is marked with the kind of credential an older client may
// drop the ref to, only while it holds one.
func TestOwnSecretIsMarkedWithItsCredentialKind(t *testing.T) {
	ctx := context.Background()
	cli, _ := recordingRegistryClient(t)
	mark := func(name string) (string, bool) {
		s := &v1.Secret{}
		require.NoError(t, cli.Get(ctx, types.NamespacedName{Namespace: velatypes.DefaultKubeVelaNS, Name: name}, s))
		v, ok := s.Annotations[credentialKindAnnotation]
		return v, ok
	}
	addons := listStore(cli, AddonRegistries)
	require.NoError(t, addons.AddRegistry(ctx, Registry{Name: "r", Git: &GitAddonSource{URL: "https://git.example.com/o/r", Token: "PW"}}))
	_, ok := mark("addon-registry-r")
	assert.False(t, ok, "a git token is not marked")
	require.NoError(t, addons.UpdateRegistry(ctx, Registry{Name: "r", Helm: &HelmSource{URL: "https://charts.example.com", Password: "PW2"}}))
	v, _ := mark("addon-registry-r")
	assert.Equal(t, "helm-password", v)
	require.NoError(t, addons.UpdateRegistry(ctx, Registry{Name: "r", Git: &GitAddonSource{URL: "https://git.example.com/o/r", Token: "PW3"}}))
	_, ok = mark("addon-registry-r")
	assert.False(t, ok, "the mark goes when the Secret holds a git token again")

	crates := listStore(cli, CrateRegistries)
	require.NoError(t, crates.AddRegistry(ctx, Registry{Name: "c", Helm: &HelmSource{URL: "123.dkr.ecr.example.com/crates", Username: "AWS", Token: "PW"}}))
	v, _ = mark(crates.secretNamePrefix + "c")
	assert.Equal(t, "oci-token", v)
}

// The own Secret of a record whose ref an older client dropped still goes with
// the credential: deleting the registry, or saving it without the credential,
// removes it, so a registry added again under the name does not get it back.
func TestDroppedRefSecretGoesWithTheRegistry(t *testing.T) {
	ctx := context.Background()
	for name, tc := range map[string]struct {
		list    RegistryList
		helm    func(cred string) *HelmSource
		inToken bool
	}{
		"addon list, Helm password": {list: AddonRegistries, helm: func(c string) *HelmSource {
			return &HelmSource{URL: "https://charts.example.com", Username: "u", Password: c}
		}},
		"crate list, bare-host OCI": {list: CrateRegistries, inToken: true, helm: func(c string) *HelmSource {
			return &HelmSource{URL: "123.dkr.ecr.example.com/crates", Username: "AWS", Token: c}
		}},
	} {
		value := func(r Registry) string {
			if tc.inToken {
				return r.Helm.Token
			}
			return r.Helm.Password
		}
		for _, how := range []string{"delete and add again", "save without the credential"} {
			t.Run(name+", "+how, func(t *testing.T) {
				warnedInlineCredentials = sync.Map{}
				cli, _ := recordingRegistryClient(t)
				store := listStore(cli, tc.list)
				own := store.secretNamePrefix + "r"
				require.NoError(t, store.AddRegistry(ctx, Registry{Name: "r", Helm: tc.helm("PW")}))
				rewriteAsOlderClient(t, cli, tc.list, func(map[string]Registry) {})
				require.Empty(t, storedRecord(t, cli, tc.list, "r").Helm.TokenSecretRef)

				_ = captureOutput(t, &os.Stderr, func() {
					if how == "delete and add again" {
						require.NoError(t, store.DeleteRegistry(ctx, "r"))
						require.NoError(t, store.AddRegistry(ctx, Registry{Name: "r", Helm: tc.helm("")}))
					} else {
						require.NoError(t, store.UpdateRegistry(ctx, Registry{Name: "r", Helm: tc.helm("")}))
					}
				})
				assert.False(t, secretExists(t, cli, own), "the Secret outlived its credential")
				got, err := store.GetRegistry(ctx, "r")
				require.NoError(t, err)
				assert.Empty(t, value(got), "the old credential came back")
			})
		}
	}
}
