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

package component

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"

	v1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	velatypes "github.com/oam-dev/kubevela/apis/types"
)

const registryConfigMapName = "vela-addon-registry"
const registriesKey = "registries"
const tokenSecretNamePrefix = "addon-registry-"

// TokenSource is an interface for addon source that has token
type TokenSource interface {
	// GetToken return the token of the source
	GetToken() string
	// SetToken set the token of the source
	SetToken(string)
	// SetTokenSecretRef set the token secret ref to the source
	SetTokenSecretRef(string)
	// GetTokenSecretRef return the token secret ref of the source
	GetTokenSecretRef() string
}

// OCISource returns the registry's chart source when it addresses an OCI
// registry, or nil for every other kind of entry. An OCI registry is a Helm
// source whose URL carries the oci:// scheme -- there is no separate field for
// it -- so callers that need to tell the two apart go through this rather than
// repeating the scheme test.
func (r *Registry) OCISource() *HelmSource {
	if r.Helm == nil || !IsOCIURL(r.Helm.URL) {
		return nil
	}
	return r.Helm
}

// OCIChartSource returns the chart source for a registry the crate chart
// pull/push path can talk to, or nil for every other kind of entry. For a
// registry in the crate list it widens OCISource by two spellings:
//
//   - http://host/prefix, an OCI registry served without TLS (a local or
//     port-forwarded test registry).
//   - a bare host such as an ECR endpoint, the form `vela crate publish`
//     documents. OCIRegistryLocation parses it the same either way.
//
// In the addon list both spellings are chart repositories, as https:// is in
// either list; ChartRepositorySource returns those.
func (r *Registry) OCIChartSource() *HelmSource {
	if oci := r.OCISource(); oci != nil {
		return oci
	}
	if r.Helm == nil || r.Helm.URL == "" || r.addedAs == AddonRegistries {
		return nil
	}
	if ociURLIsPlainHTTP(r.Helm.URL) || !strings.Contains(r.Helm.URL, "://") {
		return r.Helm
	}
	return nil
}

// ChartRepositorySource returns the source of a Helm chart repository, one
// read through its index.yaml, or nil for every other kind of entry.
func (r *Registry) ChartRepositorySource() *HelmSource {
	if r.Helm == nil || r.Helm.URL == "" || r.OCIChartSource() != nil {
		return nil
	}
	return r.Helm
}

// GetTokenSource return the token source of the registry
func (r *Registry) GetTokenSource() TokenSource {
	if r.Git != nil {
		return r.Git
	}
	if r.Gitee != nil {
		return r.Gitee
	}
	if r.Gitlab != nil {
		return r.Gitlab
	}
	// Only an oci:// Helm source is returned here. The store also keeps an
	// http(s):// repository's password and a crate OCI token spelled without
	// oci:// in a Secret, through credentialSource; callers outside the store
	// rely on this narrower set.
	if oci := r.OCISource(); oci != nil {
		return oci
	}
	return nil
}

// credentialSource returns where the store keeps the registry's credential:
// GetTokenSource's token for git, gitee, gitlab and an oci:// registry; the
// token of a crate-list OCI registry spelled as a bare host or http://; and
// the password of an http(s) Helm repository in either list. The store tells
// the record its list first, since an http:// URL is an OCI registry in the
// crate list and a chart repository in the addon list.
func (r *Registry) credentialSource() TokenSource {
	if source := r.GetTokenSource(); source != nil {
		return source
	}
	if r.addedAs == CrateRegistries && r.OCIChartSource() != nil {
		return r.Helm
	}
	if r.addedAs != "" && r.ChartRepositorySource() != nil {
		return helmPasswordSource{h: r.Helm}
	}
	return nil
}

// cannotUseCredential reports whether the registry is a crate OCI registry
// served over http://, which refuses any credential when it is used
// (pkg/crate ResolveRegistry). The store keeps such a credential in the Secret
// like any other, but leaves its ref unresolved on read, so that refusal still
// sees it.
func (r *Registry) cannotUseCredential() bool {
	return r.addedAs == CrateRegistries && r.OCISource() == nil && r.OCIChartSource() != nil && ociURLIsPlainHTTP(r.Helm.URL)
}

// keepsCredentialOutsideTokenSource reports whether the registry's credential
// is one GetTokenSource does not return: a Helm password, or the token of a
// crate OCI registry not spelled oci://.
func (r *Registry) keepsCredentialOutsideTokenSource() bool {
	return r.GetTokenSource() == nil && r.credentialSource() != nil
}

// credentialKindAnnotation marks the store's Secret for a credential that an
// older client drops the ref to, so the Secret is only read back for the same
// kind of credential.
const credentialKindAnnotation = "addons.oam.dev/registry-credential"

// droppableCredentialKind names the registry's credential when an older client
// may drop its ref, and is empty otherwise.
func (r *Registry) droppableCredentialKind() string {
	if !r.keepsCredentialOutsideTokenSource() {
		return ""
	}
	if _, ok := r.credentialSource().(helmPasswordSource); ok {
		return "helm-password"
	}
	return "oci-token"
}

// helmPasswordSource is a Helm chart repository's password seen as a
// TokenSource, so the store keeps it in a Secret the way it keeps a token.
type helmPasswordSource struct{ h *HelmSource }

func (s helmPasswordSource) GetToken() string { return s.h.Password }

func (s helmPasswordSource) SetToken(password string) {
	s.h.Password = password
	s.h.TokenSecretRef = ""
}

func (s helmPasswordSource) SetTokenSecretRef(secretName string) {
	s.h.Password = ""
	s.h.TokenSecretRef = secretName
}

func (s helmPasswordSource) GetTokenSecretRef() string { return s.h.TokenSecretRef }

// Registry represent a addon registry model
type Registry struct {
	Name string `json:"name"`

	Helm   *HelmSource        `json:"helm,omitempty"`
	Git    *GitAddonSource    `json:"git,omitempty"`
	OSS    *OSSAddonSource    `json:"oss,omitempty"`
	Gitee  *GiteeAddonSource  `json:"gitee,omitempty"`
	Gitlab *GitlabAddonSource `json:"gitlab,omitempty"`

	// readRevision pins every read from this registry to one exact revision.
	// Unexported and unserialised: it is a property of one read, set by
	// AtRevision on a copy, never of the stored registry record.
	readRevision string
	// addedAs is the list the registry was read from; see AddedAs.
	addedAs RegistryList
}

// AtRevision returns a copy of the registry whose reads are pinned to revision,
// as PackageRevision reported it.
//
// Pinning closes a window that would otherwise cache the wrong bytes
// permanently. A caller checks the revision, then reads; between those two the
// source can move, and GitHub's contents API is eventually consistent with its
// commits API, so the read can return the pre-push tree while the probe already
// reported the post-push commit. The result would be stored under the new
// revision, so every later check would match it and serve that stale content
// until the next commit -- possibly days. Reading at the revision that was
// checked makes the two agree by construction.
//
// An empty revision returns the registry unchanged, so a source that cannot
// name a revision keeps reading whatever is current.
func (r Registry) AtRevision(revision string) Registry {
	r.readRevision = revision
	return r
}

// RegistryDataStore CRUD addon registry data in configmap
type RegistryDataStore interface {
	ListRegistries(context.Context) ([]Registry, error)
	AddRegistry(context.Context, Registry) error
	DeleteRegistry(context.Context, string) error
	UpdateRegistry(context.Context, Registry) error
	GetRegistry(context.Context, string) (Registry, error)
}

// registryImpl stores one list of registries in its ConfigMap.
type registryImpl struct {
	client           client.Client
	cmName           string
	secretNamePrefix string
	list             RegistryList
}

// getRegistries is a helper to fetch and unmarshal all registries from the ConfigMap
func (r registryImpl) getRegistries(ctx context.Context) (map[string]Registry, *v1.ConfigMap, error) {
	cm := &v1.ConfigMap{}
	err := r.client.Get(ctx, types.NamespacedName{Namespace: velatypes.DefaultKubeVelaNS, Name: r.cmName}, cm)
	if err != nil {
		return nil, nil, err
	}
	if _, ok := cm.Data[registriesKey]; !ok {
		return nil, nil, NewError("error addon registry configmap registry-key not exist")
	}
	registries := map[string]Registry{}
	if err := json.Unmarshal([]byte(cm.Data[registriesKey]), &registries); err != nil {
		return nil, cm, err
	}
	return registries, cm, nil
}

func (r registryImpl) ListRegistries(ctx context.Context) ([]Registry, error) {
	registries, _, err := r.getRegistries(ctx)
	if err != nil {
		if apierrors.IsNotFound(err) {
			return []Registry{}, nil
		}
		return nil, err
	}

	// getRegistries decodes a map, so iterating it directly hands callers a
	// randomly ordered slice. Callers treat the order as a priority -- the first
	// registry holding an addon wins in FindAddonPackagesDetailFromRegistry, and
	// mergeAddonInfoMaps folds later registries onto earlier ones -- so an addon
	// present in two registries would otherwise resolve differently call to call.
	//
	// By name, because that is the order the data is already stored in: the
	// registries live in a JSON object, which loses insertion order, and
	// encoding/json sorts map keys when AddRegistry marshals it back. So this
	// reproduces the ConfigMap's own order rather than inventing a priority.
	names := make([]string, 0, len(registries))
	for name := range registries {
		names = append(names, name)
	}
	sort.Strings(names)

	res := make([]Registry, 0, len(names))
	for _, name := range names {
		registry := registries[name].AddedTo(r.list)
		if err := loadTokenFromSecret(ctx, r.client, &registry, r.ownTokenSecretName(name)); err != nil {
			if !r.readWithoutCredential(&registry, name, err) {
				return nil, err
			}
		}
		res = append(res, registry)
	}
	return res, nil
}

// listRegistryRecordsFrom reads the registry records out of a named ConfigMap
// without resolving any token Secret, so a caller that only needs a name or a
// source kind does not need Secret access to get one. That matters on the
// admission path, where an unreadable token Secret must not turn the check
// into an error. The ConfigMap is a parameter because crate registries share
// the record format but live in their own.
//
// A missing ConfigMap yields no records rather than an error, matching
// ListRegistries: it is only created when the first registry is added. A
// ConfigMap present but missing the registries key does error, because
// getRegistries reports that as a plain error rather than a NotFound.
func listRegistryRecordsFrom(ctx context.Context, cli client.Client, cmName string) (map[string]Registry, error) {
	// secretNamePrefix is deliberately left zero: getRegistries, the only
	// method reached from here, reads the ConfigMap and never the token
	// Secrets, which is the whole point of these functions. Loading a token
	// must go through a store from listStore, which carries the list's prefix.
	store := registryImpl{client: cli, cmName: cmName}
	registries, _, err := store.getRegistries(ctx)
	if err != nil {
		if apierrors.IsNotFound(err) {
			return nil, nil
		}
		return nil, err
	}
	return registries, nil
}

func (r registryImpl) AddRegistry(ctx context.Context, registry Registry) error {
	registry.addedAs = r.list
	if err := createOrUpdateTokenSecret(ctx, r.client, &registry, r.secretNamePrefix); err != nil {
		return err
	}

	registries, cm, err := r.getRegistries(ctx)
	if err != nil {
		if apierrors.IsNotFound(err) {
			b, err := json.Marshal(map[string]Registry{
				registry.Name: registry,
			})
			if err != nil {
				return err
			}
			cm := &v1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{
					Name:      r.cmName,
					Namespace: velatypes.DefaultKubeVelaNS,
				},
				Data: map[string]string{
					registriesKey: string(b),
				},
			}
			return r.client.Create(ctx, cm)
		}
		return err
	}

	orphan, referenced := r.orphanedCredentialSecret(registries, registry)
	registries[registry.Name] = registry
	b, err := json.Marshal(registries)
	if err != nil {
		return err
	}
	cm.Data[registriesKey] = string(b)
	if err := r.client.Update(ctx, cm); err != nil {
		return err
	}
	return r.deleteOwnSecret(ctx, orphan, referenced)
}

// orphanedCredentialSecret returns the Secret that saving next over the stored
// record of the same name leaves unreferenced, or "". Only the store's own
// Secret is considered: when the new record drops the credential it held,
// nothing else would ever delete it.
func (r registryImpl) orphanedCredentialSecret(stored map[string]Registry, next Registry) (string, bool) {
	prev, ok := stored[next.Name]
	if !ok {
		return "", false
	}
	prev.addedAs = r.list
	own, referenced := r.ownSecretOf(prev, next.Name)
	if own == "" {
		return "", false
	}
	// A ref naming any other Secret is ignored on read, so it keeps nothing.
	if source := next.credentialSource(); source != nil && (source.GetToken() != "" || source.GetTokenSecretRef() == own) {
		return "", false
	}
	return own, referenced
}

// ownSecretOf returns the store's own Secret that the stored record uses, and
// whether the record refers to it. A record whose ref an older client dropped
// still uses it (loadDroppedRef reads it), so it is returned unreferenced: it
// may not exist.
func (r registryImpl) ownSecretOf(reg Registry, key string) (string, bool) {
	source := reg.credentialSource()
	if source == nil {
		return "", false
	}
	own := r.ownTokenSecretName(key)
	switch ref := source.GetTokenSecretRef(); {
	case ref == own:
		return own, true
	case ref == "" && source.GetToken() == "" && reg.droppableCredentialKind() != "":
		return own, false
	}
	return "", false
}

// deleteOwnSecret deletes the named Secret, if any, once the registry has been
// saved without the credential it held, or deleted. The ConfigMap has already
// been updated, so a failure is reported, not returned; a refusal is reported
// only when the record referred to the Secret, as otherwise it may not exist.
func (r registryImpl) deleteOwnSecret(ctx context.Context, name string, referenced bool) error {
	if name == "" {
		return nil
	}
	secret := &v1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: velatypes.DefaultKubeVelaNS}}
	if err := r.client.Delete(ctx, secret); err != nil && !apierrors.IsNotFound(err) && (referenced || !apierrors.IsForbidden(err)) {
		_, _ = fmt.Fprintf(os.Stderr, "Warning: Secret %s is no longer used by its registry, but could not be deleted: %v\n", name, err)
	}
	return nil
}

// createOrUpdateTokenSecret will create or update a secret to store registry token
func createOrUpdateTokenSecret(ctx context.Context, cli client.Client, registry *Registry, secretNamePrefix string) error {
	source := registry.credentialSource()
	if source == nil {
		return nil
	}
	token := source.GetToken()
	if token == "" {
		return nil
	}
	return migrateInlineTokenToSecret(ctx, cli, registry, source, token, secretNamePrefix)
}

// migrateInlineTokenToSecret will migrate an inline token to a secret.
// It will take the token from the registry object, create/update a secret, and set the secret ref on the registry object.
func migrateInlineTokenToSecret(ctx context.Context, cli client.Client, registry *Registry, source TokenSource, token, secretNamePrefix string) error {
	log := logf.FromContext(ctx)
	secretName := secretNamePrefix + registry.Name
	source.SetTokenSecretRef(secretName)

	secret := &v1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      secretName,
			Namespace: velatypes.DefaultKubeVelaNS,
		},
		Type: v1.SecretTypeOpaque,
		Data: map[string][]byte{
			"token": []byte(token),
		},
	}
	if kind := registry.droppableCredentialKind(); kind != "" {
		secret.Annotations = map[string]string{credentialKindAnnotation: kind}
	}

	err := cli.Create(ctx, secret)
	if err != nil {
		if apierrors.IsAlreadyExists(err) {
			existingSecret := &v1.Secret{}
			if err := cli.Get(ctx, types.NamespacedName{Name: secretName, Namespace: velatypes.DefaultKubeVelaNS}, existingSecret); err != nil {
				return err
			}
			existingSecret.Data = secret.Data
			if kind := registry.droppableCredentialKind(); kind != "" {
				metav1.SetMetaDataAnnotation(&existingSecret.ObjectMeta, credentialKindAnnotation, kind)
			} else {
				delete(existingSecret.Annotations, credentialKindAnnotation)
			}
			if err := cli.Update(ctx, existingSecret); err != nil {
				return err
			}
			log.Info("Successfully updated secret for addon registry token", "registry", registry.Name, "secret", secretName)
			return nil
		}
		return err
	}
	log.Info("Successfully created secret for addon registry token", "registry", registry.Name, "secret", secretName)
	return nil
}

func (r registryImpl) DeleteRegistry(ctx context.Context, name string) error {
	registries, cm, err := r.getRegistries(ctx)
	if err != nil {
		if apierrors.IsNotFound(err) {
			return nil
		}
		return err
	}

	reg, ok := registries[name]
	if !ok {
		return nil
	}
	reg.addedAs = r.list

	// Only the Secret the store created for this registry is deleted with it;
	// a ref naming any other Secret is left alone.
	ownSecret, referenced := r.ownSecretOf(reg, name)
	// A git or oci:// token's Secret goes first, as before. A Helm password or
	// crate OCI token had no Secret before, so deleting such a registry needed
	// no Secret access: its Secret goes after the record, as best effort.
	if ownSecret != "" && !reg.keepsCredentialOutsideTokenSource() {
		secret := &v1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name:      ownSecret,
				Namespace: velatypes.DefaultKubeVelaNS,
			},
		}
		if err := r.client.Delete(ctx, secret); err != nil && !apierrors.IsNotFound(err) {
			return err
		}
		ownSecret = ""
	}

	delete(registries, name)
	b, err := json.Marshal(registries)
	if err != nil {
		return err
	}
	cm.Data[registriesKey] = string(b)
	if err := r.client.Update(ctx, cm); err != nil {
		return err
	}
	return r.deleteOwnSecret(ctx, ownSecret, referenced)
}

func (r registryImpl) UpdateRegistry(ctx context.Context, registry Registry) error {
	registry.addedAs = r.list
	if err := createOrUpdateTokenSecret(ctx, r.client, &registry, r.secretNamePrefix); err != nil {
		return err
	}
	registries, cm, err := r.getRegistries(ctx)
	if err != nil {
		return err
	}
	if _, ok := registries[registry.Name]; !ok {
		return fmt.Errorf("addon registry %s not exist", registry.Name)
	}
	orphan, referenced := r.orphanedCredentialSecret(registries, registry)
	registries[registry.Name] = registry
	b, err := json.Marshal(registries)
	if err != nil {
		return err
	}
	cm.Data[registriesKey] = string(b)
	if err := r.client.Update(ctx, cm); err != nil {
		return err
	}
	return r.deleteOwnSecret(ctx, orphan, referenced)
}

func (r registryImpl) GetRegistry(ctx context.Context, name string) (Registry, error) {
	registries, _, err := r.getRegistries(ctx)
	if err != nil {
		return Registry{}, err
	}
	res, ok := registries[name]
	if !ok {
		return res, apierrors.NewNotFound(schema.GroupResource{Group: "addons.kubevela.io", Resource: "Registry"}, name)
	}
	res = res.AddedTo(r.list)
	if err := loadTokenFromSecret(ctx, r.client, &res, r.ownTokenSecretName(name)); err != nil {
		if !r.readWithoutCredential(&res, name, err) {
			return res, err
		}
	}
	return res, nil
}

// readWithoutCredential handles a failure to read the registry's credential
// Secret. A reader that may not get the Secret still reads a registry whose
// Helm password or crate OCI token it cannot get, as it could while the
// credential sat in the ConfigMap, only without it; it reports false for any
// other failure, and for git and oci:// tokens, which fail as before.
func (r registryImpl) readWithoutCredential(registry *Registry, name string, err error) bool {
	if !apierrors.IsForbidden(err) || !registry.keepsCredentialOutsideTokenSource() {
		return false
	}
	if _, warned := warnedInlineCredentials.LoadOrStore("forbidden/"+string(r.list)+"/"+name, true); !warned {
		_, _ = fmt.Fprintf(os.Stderr, "Warning: registry %s is read without its credential: %v\n", name, err)
	}
	registry.credentialSource().SetToken("")
	return true
}

// warnedInlineCredentials holds the (list, registry) pairs already warned
// about, so a long-running reader (vela-core, VelaUX) says it once.
var warnedInlineCredentials sync.Map

// warnInlineCredentialOnce says, once per process for each registry, that a
// Helm password or crate OCI token is still in the registry ConfigMap. It goes
// to stderr, so the CLI's tables on stdout do not change.
func warnInlineCredentialOnce(list RegistryList, name, ownSecret string) {
	if _, warned := warnedInlineCredentials.LoadOrStore(string(list)+"/"+name, true); warned {
		return
	}
	_, _ = fmt.Fprintf(os.Stderr, "Warning: %s registry %s keeps its credential in the registry ConfigMap; save the registry again (or, for a record you manage yourself, put it in Secret %s under key token and set tokenSecretRef) to move it out\n", list, name, ownSecret)
}

// ownTokenSecretName is the name of the Secret the store creates for the
// registry stored under key, the only Secret it reads or deletes for it. A
// store without a prefix creates no Secrets, so it owns none.
func (r registryImpl) ownTokenSecretName(key string) string {
	if r.secretNamePrefix == "" {
		return ""
	}
	return r.secretNamePrefix + key
}

// loadDroppedRef reads a Helm password, or a crate OCI token not spelled oci://, from the
// registry's own Secret when the record names no Secret and holds no credential.
// A client from before the password moved to a Secret drops the ref when it
// saves any registry, as its HelmSource has no such field. The store deletes
// its own Secret whenever the credential is removed, and marks it with the kind of
// credential it holds, so a Secret still there with the same mark holds this
// registry's credential. Any failure leaves the registry without one, as before.
func loadDroppedRef(ctx context.Context, cli client.Client, registry *Registry, source TokenSource, ownSecret string) {
	secret := &v1.Secret{}
	if err := cli.Get(ctx, types.NamespacedName{Namespace: velatypes.DefaultKubeVelaNS, Name: ownSecret}, secret); err != nil || len(secret.Data["token"]) == 0 ||
		secret.Annotations[credentialKindAnnotation] != registry.droppableCredentialKind() {
		return
	}
	if _, warned := warnedInlineCredentials.LoadOrStore("dropped/"+string(registry.addedAs)+"/"+registry.Name, true); !warned {
		_, _ = fmt.Fprintf(os.Stderr, "Warning: registry %s lost its reference to Secret %s, probably saved by an older client; the Secret is used. Save the registry again to restore the reference.\n", registry.Name, ownSecret)
	}
	source.SetToken(string(secret.Data["token"]))
}

// loadTokenFromSecret will load token from secret if exists
// and set it to the source of the registry object. ownSecret is the Secret the
// store created for this registry; a ref naming any other Secret is ignored.
func loadTokenFromSecret(ctx context.Context, cli client.Client, registry *Registry, ownSecret string) error {
	source := registry.credentialSource()
	if source == nil || registry.cannotUseCredential() {
		return nil
	}
	secretName := source.GetTokenSecretRef()
	if secretName == "" {
		switch {
		case source.GetToken() != "" && registry.keepsCredentialOutsideTokenSource():
			warnInlineCredentialOnce(registry.addedAs, registry.Name, ownSecret)
		case source.GetToken() != "":
			// For backward compatibility, token can be stored in configmap directly.
			// This is not secure, so we print a warning and recommend user to upgrade.
			// The upgrade can be done by editing and saving the addon registry again.
			fmt.Printf("Warning: addon registry %s is using an insecure token stored in ConfigMap. Please edit and save this addon registry again to migrate the token to a secret.\n", registry.Name)
		case registry.keepsCredentialOutsideTokenSource():
			loadDroppedRef(ctx, cli, registry, source, ownSecret)
		}
		return nil
	}
	if secretName != ownSecret {
		// Only a hand-edited record carries such a ref. Treat it like a missing
		// Secret: no token, and the ref cleared with it.
		if _, warned := warnedInlineCredentials.LoadOrStore("foreign/"+string(registry.addedAs)+"/"+registry.Name, true); !warned {
			_, _ = fmt.Fprintf(os.Stderr, "Warning: registry %s refers to token Secret %q, which is not its own (%q); the reference is ignored.\n", registry.Name, secretName, ownSecret)
		}
		source.SetToken("")
		return nil
	}
	secret := &v1.Secret{}
	if err := cli.Get(ctx, types.NamespacedName{Namespace: velatypes.DefaultKubeVelaNS, Name: secretName}, secret); err != nil {
		if apierrors.IsNotFound(err) {
			// If the secret is not found, we consider the token is empty. Clear
			// TokenSecretRef along with it (SetToken("") does this): otherwise the
			// source is left with an unresolved TokenSecretRef and an empty Token,
			// which HelmSource.ValidateCredential reads as "a token is configured"
			// even though Credential() has nothing to actually send -- passing
			// validation while the transport authenticates with an empty password.
			source.SetToken("")
			return nil
		}
		return err
	}
	source.SetToken(string(secret.Data["token"]))
	return nil
}
