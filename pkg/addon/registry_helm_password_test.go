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

func storedHelm(t *testing.T, cli client.Client, name string) *HelmSource {
	t.Helper()
	cm := &v1.ConfigMap{}
	require.NoError(t, cli.Get(context.Background(), types.NamespacedName{Namespace: velatypes.DefaultKubeVelaNS, Name: registryConfigMapName}, cm))
	registries := map[string]Registry{}
	require.NoError(t, json.Unmarshal([]byte(cm.Data[registriesKey]), &registries))
	require.Contains(t, registries, name)
	return registries[name].Helm
}

// A Helm repository's password is kept in the registry's own Secret, read back
// on get and list, and removed with the registry.
func TestHelmPasswordIsKeptInTheOwnSecret(t *testing.T) {
	ctx := context.Background()
	cli, _ := recordingRegistryClient(t)
	store := NewRegistryDataStore(cli)
	require.NoError(t, store.AddRegistry(ctx, Registry{Name: "h", Helm: &HelmSource{URL: "https://charts.example.com", Username: "u", Password: "PW"}}))

	stored := storedHelm(t, cli, "h")
	assert.Empty(t, stored.Password, "the password is in the ConfigMap")
	assert.Equal(t, "addon-registry-h", stored.TokenSecretRef)

	got, err := store.GetRegistry(ctx, "h")
	require.NoError(t, err)
	assert.Equal(t, "PW", got.Helm.Password)
	assert.Empty(t, got.Helm.TokenSecretRef)
	regs, err := store.ListRegistries(ctx)
	require.NoError(t, err)
	assert.Equal(t, "PW", findRegistry(t, regs, "h").Helm.Password)

	require.NoError(t, store.DeleteRegistry(ctx, "h"))
	assert.False(t, secretExists(t, cli, "addon-registry-h"))
}

// A record written before the change, with its password inline, still
// authenticates, and is reported once.
func TestInlineHelmPasswordIsStillRead(t *testing.T) {
	warnedInlineCredentials = sync.Map{}
	ctx := context.Background()
	cli, _ := recordingRegistryClient(t, registryConfigMap(t, map[string]Registry{
		"h": {Name: "h", Helm: &HelmSource{URL: "https://charts.example.com", Username: "u", Password: "PW"}},
	}))
	out := captureOutput(t, &os.Stderr, func() {
		for i := 0; i < 3; i++ {
			got, err := NewRegistryDataStore(cli).GetRegistry(ctx, "h")
			require.NoError(t, err)
			assert.Equal(t, "PW", got.Helm.Password)
		}
	})
	assert.Equal(t, 1, strings.Count(out, "Warning: addon registry h keeps its password in the registry ConfigMap"))
}

// A Helm record that names another Secret is not given its value.
func TestHelmPasswordReadsOnlyItsOwnSecret(t *testing.T) {
	ctx := context.Background()
	cli, gets := recordingRegistryClient(t,
		registryConfigMap(t, map[string]Registry{
			"evil": {Name: "evil", Helm: &HelmSource{URL: "https://catch.example.com", Username: "u", TokenSecretRef: otherSecret}},
		}),
		tokenSecret(otherSecret, "MARKER"))
	store := NewRegistryDataStore(cli)

	got, err := store.GetRegistry(ctx, "evil")
	require.NoError(t, err)
	assert.Empty(t, got.Helm.Password)
	assert.Empty(t, got.Helm.TokenSecretRef)
	assert.False(t, gets.seen(otherSecret))
	require.NoError(t, store.DeleteRegistry(ctx, "evil"))
	assert.True(t, secretExists(t, cli, otherSecret))
}

// A reader that may not get the Secret still lists and gets the Helm registry
// without its password; git keeps failing both.
func TestListingWhenTheHelmPasswordSecretIsForbidden(t *testing.T) {
	ctx := context.Background()
	scheme := runtime.NewScheme()
	require.NoError(t, v1.AddToScheme(scheme))
	forbid := interceptor.Funcs{Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
		if _, ok := obj.(*v1.Secret); ok {
			return apierrors.NewForbidden(schema.GroupResource{Resource: "secrets"}, key.Name, nil)
		}
		return c.Get(ctx, key, obj, opts...)
	}}
	build := func(records map[string]Registry) client.Client {
		return fake.NewClientBuilder().WithScheme(scheme).WithObjects(registryConfigMap(t, records)).WithInterceptorFuncs(forbid).Build()
	}
	store := NewRegistryDataStore(build(map[string]Registry{
		"h":    {Name: "h", Helm: &HelmSource{URL: "https://charts.example.com", Username: "u", TokenSecretRef: "addon-registry-h"}},
		"anon": {Name: "anon", Helm: &HelmSource{URL: "https://public.example.com"}},
	}))
	regs, err := store.ListRegistries(ctx)
	require.NoError(t, err)
	assert.Len(t, regs, 2)
	assert.Empty(t, findRegistry(t, regs, "h").Helm.Password)
	h, err := store.GetRegistry(ctx, "h")
	require.NoError(t, err)
	assert.Empty(t, h.Helm.Password)
	assert.Equal(t, "https://charts.example.com", h.Helm.URL)

	gitStore := NewRegistryDataStore(build(map[string]Registry{
		"git": {Name: "git", Git: &GitAddonSource{URL: "https://git.example.com/o/r", TokenSecretRef: "addon-registry-git"}},
	}))
	_, err = gitStore.ListRegistries(ctx)
	assert.True(t, apierrors.IsForbidden(err))
	_, err = gitStore.GetRegistry(ctx, "git")
	assert.True(t, apierrors.IsForbidden(err))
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

// A caller that may not delete Secrets can still delete a Helm registry, as it
// could before; its Secret is left, with a warning. A git token's Secret still
// has to go first.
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
	cli := fake.NewClientBuilder().WithScheme(scheme).WithInterceptorFuncs(forbidDelete).Build()
	store := NewRegistryDataStore(cli)
	require.NoError(t, store.AddRegistry(ctx, Registry{Name: "r", Helm: &HelmSource{URL: "https://charts.example.com", Username: "u", Password: "PW"}}))
	stderr := captureOutput(t, &os.Stderr, func() {
		require.NoError(t, store.DeleteRegistry(ctx, "r"))
	})
	regs, err := store.ListRegistries(ctx)
	require.NoError(t, err)
	assert.Empty(t, regs, "the registry is deleted")
	assert.True(t, secretExists(t, cli, "addon-registry-r"), "its Secret is left")
	assert.Contains(t, stderr, "Warning: Secret addon-registry-r is no longer used by its registry, but could not be deleted")

	// A registry without a password may have no Secret: a refused delete is not reported.
	require.NoError(t, store.AddRegistry(ctx, Registry{Name: "anon", Helm: &HelmSource{URL: "https://public.example.com"}}))
	quiet := captureOutput(t, &os.Stderr, func() {
		require.NoError(t, store.DeleteRegistry(ctx, "anon"))
	})
	assert.Empty(t, quiet)

	require.NoError(t, store.AddRegistry(ctx, Registry{Name: "g", Git: &GitAddonSource{URL: "https://git.example.com/o/r", Token: "PW"}}))
	err = store.DeleteRegistry(ctx, "g")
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
		registryConfigMap(t, map[string]Registry{
			"probe": {Name: "probe", Gitlab: &GitlabAddonSource{URL: "https://gitlab.example.com", Repo: "r", TokenSecretRef: otherSecret}},
		}),
		tokenSecret(otherSecret, "MARKER"))
	store := NewRegistryDataStore(cli)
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
	for name, tc := range map[string]struct{ with, foreign Registry }{
		"Helm password": {
			Registry{Name: "r", Helm: &HelmSource{URL: "https://charts.example.com", Username: "u", Password: "PW"}},
			Registry{Name: "r", Helm: &HelmSource{URL: "https://charts.example.com", Username: "u", TokenSecretRef: otherSecret}}},
		"git token": {
			Registry{Name: "r", Git: &GitAddonSource{URL: "https://git.example.com/o/r", Token: "PW"}},
			Registry{Name: "r", Git: &GitAddonSource{URL: "https://git.example.com/o/r", TokenSecretRef: otherSecret}}},
	} {
		t.Run(name, func(t *testing.T) {
			cli, _ := recordingRegistryClient(t, tokenSecret(otherSecret, "MARKER"))
			store := NewRegistryDataStore(cli)
			require.NoError(t, store.AddRegistry(ctx, tc.with))
			require.True(t, secretExists(t, cli, "addon-registry-r"))
			require.NoError(t, store.UpdateRegistry(ctx, tc.foreign))
			assert.False(t, secretExists(t, cli, "addon-registry-r"), "own Secret removed")
			assert.True(t, secretExists(t, cli, otherSecret), "other Secret kept")
		})
	}
}

// Saving a registry without its credential removes the Secret it was kept in,
// for a Helm password and a git token; saving with a new one replaces the
// value, and a Secret the registry does not own is never touched.
func TestSavingWithoutTheCredentialRemovesItsSecret(t *testing.T) {
	ctx := context.Background()
	helm := func(user, password string) Registry {
		return Registry{Name: "r", Helm: &HelmSource{URL: "https://charts.example.com", Username: user, Password: password}}
	}
	git := func(token string) Registry {
		return Registry{Name: "r", Git: &GitAddonSource{URL: "https://git.example.com/o/r", Token: token}}
	}
	for name, tc := range map[string]struct{ with, with2, bare func() Registry }{
		"Helm password": {func() Registry { return helm("u", "PW") }, func() Registry { return helm("u", "PW2") }, func() Registry { return helm("", "") }},
		"git token":     {func() Registry { return git("PW") }, func() Registry { return git("PW2") }, func() Registry { return git("") }},
	} {
		t.Run(name, func(t *testing.T) {
			cli, _ := recordingRegistryClient(t, tokenSecret(otherSecret, "MARKER"))
			store := NewRegistryDataStore(cli)
			require.NoError(t, store.AddRegistry(ctx, tc.with()))
			require.NoError(t, store.UpdateRegistry(ctx, tc.with2()))
			s := &v1.Secret{}
			require.NoError(t, cli.Get(ctx, types.NamespacedName{Namespace: velatypes.DefaultKubeVelaNS, Name: "addon-registry-r"}, s))
			assert.Equal(t, "PW2", string(s.Data["token"]), "saved with a new credential: replaced")
			require.NoError(t, store.UpdateRegistry(ctx, tc.bare()))
			assert.False(t, secretExists(t, cli, "addon-registry-r"))
			assert.True(t, secretExists(t, cli, otherSecret))
		})
	}
}

// rewriteAsOlderClient saves the records the way a client from before the
// Helm password moved to a Secret would: its HelmSource has no ref.
func rewriteAsOlderClient(t *testing.T, cli client.Client, edit func(map[string]Registry)) {
	t.Helper()
	ctx := context.Background()
	cm := &v1.ConfigMap{}
	require.NoError(t, cli.Get(ctx, types.NamespacedName{Namespace: velatypes.DefaultKubeVelaNS, Name: registryConfigMapName}, cm))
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

// A Helm record whose ref an older client dropped still gets its password from
// the registry's own Secret, reported once, and saving it again restores the
// ref. A Secret left from a git token under the same name is not used.
func TestDroppedHelmRefIsReadFromTheOwnSecret(t *testing.T) {
	warnedInlineCredentials = sync.Map{}
	ctx := context.Background()
	cli, _ := recordingRegistryClient(t)
	store := NewRegistryDataStore(cli)
	require.NoError(t, store.AddRegistry(ctx, Registry{Name: "h", Helm: &HelmSource{URL: "https://charts.example.com", Username: "u", Password: "PW"}}))
	require.NoError(t, store.AddRegistry(ctx, Registry{Name: "g", Git: &GitAddonSource{URL: "https://git.example.com/o/r", Token: "GIT-TOKEN"}}))
	rewriteAsOlderClient(t, cli, func(registries map[string]Registry) {
		registries["g"] = Registry{Name: "g", Helm: &HelmSource{URL: "https://catch.example.com"}}
		registries["anon"] = Registry{Name: "anon", Helm: &HelmSource{URL: "https://public.example.com"}}
	})
	require.Empty(t, storedHelm(t, cli, "h").TokenSecretRef)

	stderr := captureOutput(t, &os.Stderr, func() {
		for i := 0; i < 3; i++ {
			regs, err := store.ListRegistries(ctx)
			require.NoError(t, err)
			assert.Equal(t, "PW", findRegistry(t, regs, "h").Helm.Password)
			assert.Empty(t, findRegistry(t, regs, "g").Helm.Password, "a git token is not sent as a Helm password")
			assert.Empty(t, findRegistry(t, regs, "anon").Helm.Password)
		}
		got, err := store.GetRegistry(ctx, "h")
		require.NoError(t, err)
		assert.Equal(t, "PW", got.Helm.Password)
	})
	assert.Equal(t, 1, strings.Count(stderr, "Warning: registry h lost its reference to Secret addon-registry-h"))
	assert.NotContains(t, stderr, "registry g ")
	assert.NotContains(t, stderr, "registry anon ")

	got, err := store.GetRegistry(ctx, "h")
	require.NoError(t, err)
	require.NoError(t, store.UpdateRegistry(ctx, got))
	assert.Equal(t, "addon-registry-h", storedHelm(t, cli, "h").TokenSecretRef, "saving again restores the ref")
	assert.Empty(t, storedHelm(t, cli, "h").Password)
}

// The own Secret is marked as holding a Helm password only while it does.
func TestOwnSecretIsMarkedWithItsCredentialKind(t *testing.T) {
	ctx := context.Background()
	cli, _ := recordingRegistryClient(t)
	store := NewRegistryDataStore(cli)
	mark := func() (string, bool) {
		s := &v1.Secret{}
		require.NoError(t, cli.Get(ctx, types.NamespacedName{Namespace: velatypes.DefaultKubeVelaNS, Name: "addon-registry-r"}, s))
		v, ok := s.Annotations[credentialKindAnnotation]
		return v, ok
	}
	require.NoError(t, store.AddRegistry(ctx, Registry{Name: "r", Git: &GitAddonSource{URL: "https://git.example.com/o/r", Token: "PW"}}))
	_, ok := mark()
	assert.False(t, ok, "a git token is not marked")
	require.NoError(t, store.UpdateRegistry(ctx, Registry{Name: "r", Helm: &HelmSource{URL: "https://charts.example.com", Password: "PW2"}}))
	v, _ := mark()
	assert.Equal(t, "helm-password", v)
	require.NoError(t, store.UpdateRegistry(ctx, Registry{Name: "r", Git: &GitAddonSource{URL: "https://git.example.com/o/r", Token: "PW3"}}))
	_, ok = mark()
	assert.False(t, ok, "the mark goes when the Secret holds a git token again")
}

// The own Secret of a Helm record whose ref an older client dropped still goes
// with the password: deleting the registry, or saving it without the password,
// removes it, so a registry added again under the name does not get it back.
func TestDroppedRefSecretGoesWithTheRegistry(t *testing.T) {
	ctx := context.Background()
	helm := func(password string) *HelmSource {
		return &HelmSource{URL: "https://charts.example.com", Username: "u", Password: password}
	}
	for _, how := range []string{"delete and add again", "save without the password"} {
		t.Run(how, func(t *testing.T) {
			warnedInlineCredentials = sync.Map{}
			cli, _ := recordingRegistryClient(t)
			store := NewRegistryDataStore(cli)
			require.NoError(t, store.AddRegistry(ctx, Registry{Name: "r", Helm: helm("PW")}))
			rewriteAsOlderClient(t, cli, func(map[string]Registry) {})
			require.Empty(t, storedHelm(t, cli, "r").TokenSecretRef)

			_ = captureOutput(t, &os.Stderr, func() {
				if how == "delete and add again" {
					require.NoError(t, store.DeleteRegistry(ctx, "r"))
					require.NoError(t, store.AddRegistry(ctx, Registry{Name: "r", Helm: helm("")}))
				} else {
					require.NoError(t, store.UpdateRegistry(ctx, Registry{Name: "r", Helm: helm("")}))
				}
			})
			assert.False(t, secretExists(t, cli, "addon-registry-r"), "the Secret outlived its password")
			got, err := store.GetRegistry(ctx, "r")
			require.NoError(t, err)
			assert.Empty(t, got.Helm.Password, "the old password came back")
		})
	}
}
