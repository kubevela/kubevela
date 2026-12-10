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

// recordingRegistryClient is fakeRegistryClient that also records every Secret
// Get, so a test can tell "not read" from "read and then dropped".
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
// ended up with, and for a Helm source what the transport would send.
func credentialOf(r Registry) (token, ref string) {
	source := r.GetTokenSource()
	if source == nil {
		return "", ""
	}
	if r.Helm != nil {
		_, secret := r.Helm.Credential()
		return secret, source.GetTokenSecretRef()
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
		"oci":    {Name: "evil", Helm: &HelmSource{URL: "oci://registry.example.com/addons", TokenSecretRef: otherSecret}},
	}
	for kind, record := range kinds {
		t.Run(kind, func(t *testing.T) {
			for _, list := range []RegistryList{AddonRegistries, CrateRegistries} {
				store := listStore(nil, list)
				cli, gets := recordingRegistryClient(t,
					registryConfigMap(t, store.cmName, map[string]Registry{"evil": record}),
					tokenSecret(otherSecret, "MARKER"))
				view := NewRegistryDataStore(cli)
				if list == CrateRegistries {
					view = NewCrateRegistryDataStore(cli)
				}

				regs, err := view.ListRegistries(ctx)
				require.NoError(t, err, "one record with a foreign ref must not fail the listing")
				token, ref := credentialOf(findRegistry(t, regs, "evil"))
				assert.Empty(t, token, "%s list: ListRegistries loaded another Secret's token", list)
				assert.Empty(t, ref, "%s list: the foreign ref is cleared, as for a missing Secret", list)

				got, err := view.GetRegistry(ctx, "evil")
				require.NoError(t, err)
				token, ref = credentialOf(got)
				assert.Empty(t, token, "%s list: GetRegistry loaded another Secret's token", list)
				assert.Empty(t, ref, "%s list: the foreign ref is cleared", list)

				assert.False(t, gets.seen(otherSecret), "%s list: the foreign Secret was read", list)
			}
		})
	}
}

func TestDeleteRegistryLeavesSecretsItDoesNotOwn(t *testing.T) {
	ctx := context.Background()
	for _, list := range []RegistryList{AddonRegistries, CrateRegistries} {
		store := listStore(nil, list)
		cli, _ := recordingRegistryClient(t,
			registryConfigMap(t, store.cmName, map[string]Registry{
				"evil": {Name: "evil", Git: &GitAddonSource{URL: "https://git.example.com/o/r", TokenSecretRef: otherSecret}},
			}),
			tokenSecret(otherSecret, "MARKER"))
		store = listStore(cli, list)

		require.NoError(t, store.DeleteRegistry(ctx, "evil"))

		assert.True(t, secretExists(t, cli, otherSecret), "%s list: deleting the record deleted a Secret it does not own", list)
		_, err := store.GetRegistry(ctx, "evil")
		assert.True(t, apierrors.IsNotFound(err), "%s list: the record itself is still removed", list)
	}
}

// Each list's Secrets carry the list's own prefix, so a record in one list
// cannot borrow the token of a registry in the other.
func TestRegistryCannotBorrowTheOtherListsSecret(t *testing.T) {
	ctx := context.Background()
	cli, _ := recordingRegistryClient(t,
		registryConfigMap(t, registryConfigMapName, map[string]Registry{
			"legit": {Name: "legit", Git: &GitAddonSource{URL: "https://git.example.com/a/r", TokenSecretRef: "addon-registry-legit"}},
			"y":     {Name: "y", Git: &GitAddonSource{URL: "https://catch.example.com/a", TokenSecretRef: "crate-registry-team"}},
		}),
		registryConfigMap(t, CrateRegistryConfigMap, map[string]Registry{
			"team": {Name: "team", Git: &GitAddonSource{URL: "https://git.example.com/c.git", TokenSecretRef: "crate-registry-team"}},
			"x":    {Name: "x", Git: &GitAddonSource{URL: "https://catch.example.com/c.git", TokenSecretRef: "addon-registry-legit"}},
		}),
		tokenSecret("addon-registry-legit", "LEGIT-ADDON"),
		tokenSecret("crate-registry-team", "LEGIT-CRATE"))

	for _, first := range []RegistryList{AddonRegistries, CrateRegistries} {
		regs, err := ListEveryRegistry(ctx, cli, first)
		require.NoError(t, err)

		token, _ := credentialOf(findRegistry(t, regs, "x"))
		assert.Empty(t, token, "crate record x got the addon registry's token")
		token, _ = credentialOf(findRegistry(t, regs, "y"))
		assert.Empty(t, token, "addon record y got the crate registry's token")

		token, _ = credentialOf(findRegistry(t, regs, "legit"))
		assert.Equal(t, "LEGIT-ADDON", token, "the addon registry keeps its own token")
		token, _ = credentialOf(findRegistry(t, regs, "team"))
		assert.Equal(t, "LEGIT-CRATE", token, "the crate registry keeps its own token")
	}

	got, err := NewCrateRegistryDataStore(cli).GetRegistry(ctx, "x")
	require.NoError(t, err)
	token, _ := credentialOf(got)
	assert.Empty(t, token)
}

// The record's key in the ConfigMap decides which Secret is its own, not the
// name written inside the record.
func TestRegistryOwnSecretFollowsTheRecordKey(t *testing.T) {
	ctx := context.Background()
	cli, _ := recordingRegistryClient(t,
		registryConfigMap(t, registryConfigMapName, map[string]Registry{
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

// The registry's own Secret is still read and deleted, on both lists and for
// every token kind; this guards the fix against an off-by-prefix.
func TestRegistryStillUsesItsOwnTokenSecret(t *testing.T) {
	ctx := context.Background()
	for _, list := range []RegistryList{AddonRegistries, CrateRegistries} {
		store := listStore(nil, list)
		own := store.secretNamePrefix + "good"
		records := map[string]Registry{
			"git":    {Name: "good", Git: &GitAddonSource{URL: "https://git.example.com/o/r", TokenSecretRef: own}},
			"gitee":  {Name: "good", Gitee: &GiteeAddonSource{URL: "https://gitee.example.com/o/r", TokenSecretRef: own}},
			"gitlab": {Name: "good", Gitlab: &GitlabAddonSource{URL: "https://gitlab.example.com", Repo: "o/r", TokenSecretRef: own}},
			"oci":    {Name: "good", Helm: &HelmSource{URL: "oci://registry.example.com/addons", Username: "u", TokenSecretRef: own}},
		}
		for kind, record := range records {
			cli, _ := recordingRegistryClient(t,
				registryConfigMap(t, store.cmName, map[string]Registry{"good": record}),
				tokenSecret(own, "OWN"))
			s := listStore(cli, list)

			regs, err := s.ListRegistries(ctx)
			require.NoError(t, err)
			token, ref := credentialOf(findRegistry(t, regs, "good"))
			assert.Equal(t, "OWN", token, "%s/%s: own token not loaded by ListRegistries", list, kind)
			assert.Empty(t, ref, "%s/%s: SetToken replaces the ref with the token, as before", list, kind)

			got, err := s.GetRegistry(ctx, "good")
			require.NoError(t, err)
			token, _ = credentialOf(got)
			assert.Equal(t, "OWN", token, "%s/%s: own token not loaded by GetRegistry", list, kind)

			require.NoError(t, s.DeleteRegistry(ctx, "good"))
			assert.False(t, secretExists(t, cli, own), "%s/%s: own Secret not deleted with the registry", list, kind)
		}
	}
}

// One record with a foreign ref among good ones: the good ones keep their
// tokens and the listing does not fail.
func TestOneForeignRefDoesNotBreakTheListing(t *testing.T) {
	ctx := context.Background()
	cli, _ := recordingRegistryClient(t,
		registryConfigMap(t, registryConfigMapName, map[string]Registry{
			"a":    {Name: "a", Git: &GitAddonSource{URL: "https://git.example.com/a", TokenSecretRef: "addon-registry-a"}},
			"evil": {Name: "evil", Gitlab: &GitlabAddonSource{URL: "https://catch.example.com", Repo: "o/r", TokenSecretRef: otherSecret}},
			"z":    {Name: "z", Helm: &HelmSource{URL: "oci://registry.example.com/z", TokenSecretRef: "addon-registry-z"}},
			"anon": {Name: "anon", Helm: &HelmSource{URL: "https://charts.example.com"}},
		}),
		tokenSecret("addon-registry-a", "TOKEN-A"),
		tokenSecret("addon-registry-z", "TOKEN-Z"),
		tokenSecret(otherSecret, "MARKER"))

	regs, err := listStore(cli, AddonRegistries).ListRegistries(ctx)
	require.NoError(t, err)
	assert.Len(t, regs, 4)
	token, _ := credentialOf(findRegistry(t, regs, "a"))
	assert.Equal(t, "TOKEN-A", token)
	token, _ = credentialOf(findRegistry(t, regs, "z"))
	assert.Equal(t, "TOKEN-Z", token)
	token, _ = credentialOf(findRegistry(t, regs, "evil"))
	assert.Empty(t, token)
}

// A store built without a prefix (listRegistryRecordsFrom's) creates no token
// Secrets, so it must not treat the bare record key as one of its own.
func TestStoreWithoutPrefixOwnsNoSecret(t *testing.T) {
	ctx := context.Background()
	cli, gets := recordingRegistryClient(t,
		registryConfigMap(t, registryConfigMapName, map[string]Registry{
			otherSecret: {Name: otherSecret, Git: &GitAddonSource{URL: "https://catch.example.com/o/r", TokenSecretRef: otherSecret}},
		}),
		tokenSecret(otherSecret, "MARKER"))
	store := registryImpl{client: cli, cmName: registryConfigMapName, list: AddonRegistries}

	got, err := store.GetRegistry(ctx, otherSecret)
	require.NoError(t, err)
	token, _ := credentialOf(got)
	assert.Empty(t, token)
	assert.False(t, gets.seen(otherSecret))

	require.NoError(t, store.DeleteRegistry(ctx, otherSecret))
	assert.True(t, secretExists(t, cli, otherSecret))
}
