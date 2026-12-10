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
	r, w, err := os.Pipe()
	require.NoError(t, err)
	saved := os.Stderr
	os.Stderr = w
	for i := 0; i < 3; i++ {
		got, err := NewRegistryDataStore(cli).GetRegistry(ctx, "h")
		require.NoError(t, err)
		assert.Equal(t, "PW", got.Helm.Password)
	}
	os.Stderr = saved
	require.NoError(t, w.Close())
	out, err := io.ReadAll(r)
	require.NoError(t, err)
	assert.Equal(t, 1, strings.Count(string(out), "Warning: addon registry h keeps its password in the registry ConfigMap"))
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

// A reader that may not get the Secret still lists the Helm registry without
// its password; get stays strict and git keeps failing the list.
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
	_, err = store.GetRegistry(ctx, "h")
	assert.True(t, apierrors.IsForbidden(err))

	_, err = NewRegistryDataStore(build(map[string]Registry{
		"git": {Name: "git", Git: &GitAddonSource{URL: "https://git.example.com/o/r", TokenSecretRef: "addon-registry-git"}},
	})).ListRegistries(ctx)
	assert.True(t, apierrors.IsForbidden(err))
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
