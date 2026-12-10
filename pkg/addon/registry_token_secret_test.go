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
	"slices"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	v1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	velatypes "github.com/oam-dev/kubevela/apis/types"
)

// otherSecret is a vela-system Secret no registry was ever given: the store
// must neither read it for a registry nor delete it with one.
const otherSecret = "cluster-probe"

func tokenSecret(name, token string) *v1.Secret {
	return &v1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: velatypes.DefaultKubeVelaNS},
		Data:       map[string][]byte{"token": []byte(token)},
	}
}

func registryConfigMap(t *testing.T, registries map[string]Registry) *v1.ConfigMap {
	t.Helper()
	b, err := json.Marshal(registries)
	require.NoError(t, err)
	return &v1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: registryConfigMapName, Namespace: velatypes.DefaultKubeVelaNS},
		Data:       map[string]string{registriesKey: string(b)},
	}
}

// secretGets records the names of the Secrets read through the client.
type secretGets struct {
	mu    sync.Mutex
	names []string
}

func (g *secretGets) seen(name string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Contains(g.names, name)
}

// recordingRegistryClient is a fake client that also records every Secret Get,
// so a test can tell "not read" from "read and then dropped".
func recordingRegistryClient(t *testing.T, objs ...client.Object) (client.Client, *secretGets) {
	t.Helper()
	scheme := runtime.NewScheme()
	require.NoError(t, v1.AddToScheme(scheme))
	gets := &secretGets{}
	cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).WithInterceptorFuncs(interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if _, ok := obj.(*v1.Secret); ok {
				gets.mu.Lock()
				gets.names = append(gets.names, key.Name)
				gets.mu.Unlock()
			}
			return c.Get(ctx, key, obj, opts...)
		},
	}).Build()
	return cli, gets
}

func secretExists(t *testing.T, cli client.Client, name string) bool {
	t.Helper()
	err := cli.Get(context.Background(), types.NamespacedName{Namespace: velatypes.DefaultKubeVelaNS, Name: name}, &v1.Secret{})
	if apierrors.IsNotFound(err) {
		return false
	}
	require.NoError(t, err)
	return true
}

// credentialOf returns the token and secret ref the registry's token source
// ended up with.
func credentialOf(r Registry) (token, ref string) {
	source := r.GetTokenSource()
	if source == nil {
		return "", ""
	}
	return source.GetToken(), source.GetTokenSecretRef()
}

func findRegistry(t *testing.T, regs []Registry, name string) Registry {
	t.Helper()
	for _, r := range regs {
		if r.Name == name {
			return r
		}
	}
	t.Fatalf("registry %q not listed", name)
	return Registry{}
}

// A record whose tokenSecretRef names a Secret the store did not create for it
// must not have that Secret loaded into it, for every source kind that carries
// a token.
func TestRegistryReadsOnlyItsOwnTokenSecret(t *testing.T) {
	ctx := context.Background()
	kinds := map[string]Registry{
		"git":    {Name: "evil", Git: &GitAddonSource{URL: "https://git.example.com/o/r", TokenSecretRef: otherSecret}},
		"gitee":  {Name: "evil", Gitee: &GiteeAddonSource{URL: "https://gitee.example.com/o/r", TokenSecretRef: otherSecret}},
		"gitlab": {Name: "evil", Gitlab: &GitlabAddonSource{URL: "https://gitlab.example.com", Repo: "o/r", TokenSecretRef: otherSecret}},
	}
	for kind, record := range kinds {
		t.Run(kind, func(t *testing.T) {
			cli, gets := recordingRegistryClient(t,
				registryConfigMap(t, map[string]Registry{"evil": record}),
				tokenSecret(otherSecret, "MARKER"))
			store := NewRegistryDataStore(cli)

			regs, err := store.ListRegistries(ctx)
			require.NoError(t, err, "one record with a foreign ref must not fail the listing")
			token, ref := credentialOf(findRegistry(t, regs, "evil"))
			assert.Empty(t, token, "ListRegistries loaded another Secret's token")
			assert.Empty(t, ref, "the foreign ref is cleared, as for a missing Secret")

			got, err := store.GetRegistry(ctx, "evil")
			require.NoError(t, err)
			token, ref = credentialOf(got)
			assert.Empty(t, token, "GetRegistry loaded another Secret's token")
			assert.Empty(t, ref, "the foreign ref is cleared")

			assert.False(t, gets.seen(otherSecret), "the foreign Secret was read")
		})
	}
}

func TestDeleteRegistryLeavesSecretsItDoesNotOwn(t *testing.T) {
	ctx := context.Background()
	cli, _ := recordingRegistryClient(t,
		registryConfigMap(t, map[string]Registry{
			"evil": {Name: "evil", Git: &GitAddonSource{URL: "https://git.example.com/o/r", TokenSecretRef: otherSecret}},
		}),
		tokenSecret(otherSecret, "MARKER"))
	store := NewRegistryDataStore(cli)

	require.NoError(t, store.DeleteRegistry(ctx, "evil"))

	assert.True(t, secretExists(t, cli, otherSecret), "deleting the record deleted a Secret it does not own")
	_, err := store.GetRegistry(ctx, "evil")
	assert.True(t, apierrors.IsNotFound(err), "the record itself is still removed")
}

// The record's key in the ConfigMap decides which Secret is its own, not the
// name written inside the record.
func TestRegistryOwnSecretFollowsTheRecordKey(t *testing.T) {
	ctx := context.Background()
	cli, _ := recordingRegistryClient(t,
		registryConfigMap(t, map[string]Registry{
			"legit": {Name: "legit", Git: &GitAddonSource{URL: "https://git.example.com/a/r", TokenSecretRef: "addon-registry-legit"}},
			"evil":  {Name: "legit", Gitlab: &GitlabAddonSource{URL: "https://catch.example.com", Repo: "o/r", TokenSecretRef: "addon-registry-legit"}},
		}),
		tokenSecret("addon-registry-legit", "LEGIT-ADDON"))
	store := NewRegistryDataStore(cli)

	got, err := store.GetRegistry(ctx, "evil")
	require.NoError(t, err)
	token, _ := credentialOf(got)
	assert.Empty(t, token, "a record keyed evil loaded legit's Secret by naming itself legit")

	got, err = store.GetRegistry(ctx, "legit")
	require.NoError(t, err)
	token, _ = credentialOf(got)
	assert.Equal(t, "LEGIT-ADDON", token)

	require.NoError(t, store.DeleteRegistry(ctx, "evil"))
	assert.True(t, secretExists(t, cli, "addon-registry-legit"), "deleting evil deleted legit's Secret")
}

// The registry's own Secret is still read and deleted for every token kind;
// this guards the fix against an off-by-prefix.
func TestRegistryStillUsesItsOwnTokenSecret(t *testing.T) {
	ctx := context.Background()
	own := tokenSecretNamePrefix + "good"
	records := map[string]Registry{
		"git":    {Name: "good", Git: &GitAddonSource{URL: "https://git.example.com/o/r", TokenSecretRef: own}},
		"gitee":  {Name: "good", Gitee: &GiteeAddonSource{URL: "https://gitee.example.com/o/r", TokenSecretRef: own}},
		"gitlab": {Name: "good", Gitlab: &GitlabAddonSource{URL: "https://gitlab.example.com", Repo: "o/r", TokenSecretRef: own}},
	}
	for kind, record := range records {
		cli, _ := recordingRegistryClient(t,
			registryConfigMap(t, map[string]Registry{"good": record}),
			tokenSecret(own, "OWN"))
		store := NewRegistryDataStore(cli)

		regs, err := store.ListRegistries(ctx)
		require.NoError(t, err)
		token, ref := credentialOf(findRegistry(t, regs, "good"))
		assert.Equal(t, "OWN", token, "%s: own token not loaded by ListRegistries", kind)
		assert.Empty(t, ref, "%s: SetToken replaces the ref with the token, as before", kind)

		got, err := store.GetRegistry(ctx, "good")
		require.NoError(t, err)
		token, _ = credentialOf(got)
		assert.Equal(t, "OWN", token, "%s: own token not loaded by GetRegistry", kind)

		require.NoError(t, store.DeleteRegistry(ctx, "good"))
		assert.False(t, secretExists(t, cli, own), "%s: own Secret not deleted with the registry", kind)
	}
}

// One record with a foreign ref among good ones: the good ones keep their
// tokens and the listing does not fail.
func TestOneForeignRefDoesNotBreakTheListing(t *testing.T) {
	ctx := context.Background()
	cli, _ := recordingRegistryClient(t,
		registryConfigMap(t, map[string]Registry{
			"a":    {Name: "a", Git: &GitAddonSource{URL: "https://git.example.com/a", TokenSecretRef: "addon-registry-a"}},
			"evil": {Name: "evil", Gitlab: &GitlabAddonSource{URL: "https://catch.example.com", Repo: "o/r", TokenSecretRef: otherSecret}},
			"z":    {Name: "z", Gitee: &GiteeAddonSource{URL: "https://gitee.example.com/z", TokenSecretRef: "addon-registry-z"}},
			"anon": {Name: "anon", Helm: &HelmSource{URL: "https://charts.example.com"}},
		}),
		tokenSecret("addon-registry-a", "TOKEN-A"),
		tokenSecret("addon-registry-z", "TOKEN-Z"),
		tokenSecret(otherSecret, "MARKER"))

	regs, err := NewRegistryDataStore(cli).ListRegistries(ctx)
	require.NoError(t, err)
	assert.Len(t, regs, 4)
	token, _ := credentialOf(findRegistry(t, regs, "a"))
	assert.Equal(t, "TOKEN-A", token)
	token, _ = credentialOf(findRegistry(t, regs, "z"))
	assert.Equal(t, "TOKEN-Z", token)
	token, _ = credentialOf(findRegistry(t, regs, "evil"))
	assert.Empty(t, token)
}
