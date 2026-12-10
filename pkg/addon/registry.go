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

package addon

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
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
	return nil
}

// credentialSource returns where the store keeps the registry's credential:
// GetTokenSource's token for git, gitee and gitlab, and a Helm repository's
// password.
func (r *Registry) credentialSource() TokenSource {
	if source := r.GetTokenSource(); source != nil {
		return source
	}
	if r.Helm != nil {
		return helmPasswordSource{h: r.Helm}
	}
	return nil
}

// keepsCredentialOutsideTokenSource reports whether the registry's credential
// is a Helm repository's password, which GetTokenSource does not return.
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
	return "helm-password"
}

// helmPasswordSource is a Helm repository's password seen as a TokenSource,
// so the store keeps it in a Secret the way it keeps a token.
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
}

// RegistryDataStore CRUD addon registry data in configmap
type RegistryDataStore interface {
	ListRegistries(context.Context) ([]Registry, error)
	AddRegistry(context.Context, Registry) error
	DeleteRegistry(context.Context, string) error
	UpdateRegistry(context.Context, Registry) error
	GetRegistry(context.Context, string) (Registry, error)
}

// NewRegistryDataStore get RegistryDataStore operation interface
func NewRegistryDataStore(cli client.Client) RegistryDataStore {
	return registryImpl{cli}
}

type registryImpl struct {
	client client.Client
}

// getRegistries is a helper to fetch and unmarshal all registries from the ConfigMap
func (r registryImpl) getRegistries(ctx context.Context) (map[string]Registry, *v1.ConfigMap, error) {
	cm := &v1.ConfigMap{}
	err := r.client.Get(ctx, types.NamespacedName{Namespace: velatypes.DefaultKubeVelaNS, Name: registryConfigMapName}, cm)
	if err != nil {
		return nil, nil, err
	}
	if _, ok := cm.Data[registriesKey]; !ok {
		return nil, nil, NewAddonError("error addon registry configmap registry-key not exist")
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

	var res []Registry
	for name, registry := range registries {
		if err := loadTokenFromSecret(ctx, r.client, &registry, tokenSecretNamePrefix+name); err != nil {
			if !readWithoutCredential(&registry, name, err) {
				return nil, err
			}
		}
		res = append(res, registry)
	}
	return res, nil
}

func (r registryImpl) AddRegistry(ctx context.Context, registry Registry) error {
	if err := createOrUpdateTokenSecret(ctx, r.client, &registry); err != nil {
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
					Name:      registryConfigMapName,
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

	orphan, referenced := orphanedCredentialSecret(registries, registry)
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

// createOrUpdateTokenSecret will create or update a secret to store registry token
func createOrUpdateTokenSecret(ctx context.Context, cli client.Client, registry *Registry) error {
	source := registry.credentialSource()
	if source == nil {
		return nil
	}
	token := source.GetToken()
	if token == "" {
		return nil
	}
	return migrateInlineTokenToSecret(ctx, cli, registry, source, token)
}

// migrateInlineTokenToSecret will migrate an inline token to a secret.
// It will take the token from the registry object, create/update a secret, and set the secret ref on the registry object.
func migrateInlineTokenToSecret(ctx context.Context, cli client.Client, registry *Registry, source TokenSource, token string) error {
	log := logf.FromContext(ctx)
	secretName := tokenSecretNamePrefix + registry.Name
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

	// Only the Secret the store created for this registry is deleted with it;
	// a ref naming any other Secret is left alone.
	ownSecret, referenced := ownSecretOf(reg, name)
	// A git token's Secret goes first, as before. A Helm password had no Secret
	// before, so deleting a Helm registry needed no Secret access: its Secret
	// goes after the record, as best effort.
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
	if err := createOrUpdateTokenSecret(ctx, r.client, &registry); err != nil {
		return err
	}
	registries, cm, err := r.getRegistries(ctx)
	if err != nil {
		return err
	}
	if _, ok := registries[registry.Name]; !ok {
		return fmt.Errorf("addon registry %s not exist", registry.Name)
	}
	orphan, referenced := orphanedCredentialSecret(registries, registry)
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
	if err := loadTokenFromSecret(ctx, r.client, &res, tokenSecretNamePrefix+name); err != nil {
		if !readWithoutCredential(&res, name, err) {
			return res, err
		}
	}
	return res, nil
}

// readWithoutCredential handles a failure to read the registry's credential
// Secret. A reader that may not get the Secret still reads a Helm registry
// whose password it cannot get, as it could while the password sat in the
// ConfigMap, only without it; it reports false for any other failure, and for
// git tokens, which fail as before.
func readWithoutCredential(registry *Registry, name string, err error) bool {
	if !apierrors.IsForbidden(err) || !registry.keepsCredentialOutsideTokenSource() {
		return false
	}
	if _, warned := warnedInlineCredentials.LoadOrStore("forbidden/"+name, true); !warned {
		_, _ = fmt.Fprintf(os.Stderr, "Warning: registry %s is read without its credential: %v\n", name, err)
	}
	registry.credentialSource().SetToken("")
	return true
}

// warnedInlineCredentials holds the registries already warned about, so a
// long-running reader (vela-core, VelaUX) says it once.
var warnedInlineCredentials sync.Map

// warnInlineCredentialOnce says, once per process for each registry, that a
// Helm password is still in the registry ConfigMap. It goes to stderr, so the
// CLI's tables on stdout do not change.
func warnInlineCredentialOnce(name, ownSecret string) {
	if _, warned := warnedInlineCredentials.LoadOrStore(name, true); warned {
		return
	}
	_, _ = fmt.Fprintf(os.Stderr, "Warning: addon registry %s keeps its password in the registry ConfigMap; save the registry again (or, for a record you manage yourself, put it in Secret %s under key token and set tokenSecretRef) to move it out\n", name, ownSecret)
}

// orphanedCredentialSecret returns the Secret that saving next over the stored
// record of the same name leaves unreferenced, or "". Only the store's own
// Secret is considered: when the new record drops the credential it held,
// nothing else would ever delete it.
func orphanedCredentialSecret(stored map[string]Registry, next Registry) (string, bool) {
	prev, ok := stored[next.Name]
	if !ok {
		return "", false
	}
	own, referenced := ownSecretOf(prev, next.Name)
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
// whether the record refers to it. A Helm record whose ref an older client
// dropped still uses it (loadDroppedRef reads it), so it is returned
// unreferenced: it may not exist.
func ownSecretOf(reg Registry, key string) (string, bool) {
	source := reg.credentialSource()
	if source == nil {
		return "", false
	}
	own := tokenSecretNamePrefix + key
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

// loadDroppedRef reads a Helm password from the
// registry's own Secret when the record names no Secret and holds no password.
// A client from before the password moved to a Secret drops the ref when it
// saves any registry, as its HelmSource has no such field. The store deletes
// its own Secret whenever the password is removed, and marks it with the kind of
// credential it holds, so a Secret still there with the same mark holds this
// registry's password. Any failure leaves the registry without one, as before.
func loadDroppedRef(ctx context.Context, cli client.Client, registry *Registry, source TokenSource, ownSecret string) {
	secret := &v1.Secret{}
	if err := cli.Get(ctx, types.NamespacedName{Namespace: velatypes.DefaultKubeVelaNS, Name: ownSecret}, secret); err != nil || len(secret.Data["token"]) == 0 ||
		secret.Annotations[credentialKindAnnotation] != registry.droppableCredentialKind() {
		return
	}
	if _, warned := warnedInlineCredentials.LoadOrStore("dropped/"+registry.Name, true); !warned {
		_, _ = fmt.Fprintf(os.Stderr, "Warning: registry %s lost its reference to Secret %s, probably saved by an older client; the Secret is used. Save the registry again to restore the reference.\n", registry.Name, ownSecret)
	}
	source.SetToken(string(secret.Data["token"]))
}

// loadTokenFromSecret will load token from secret if exists
// and set it to the source of the registry object. ownSecret is the Secret the
// store created for this registry; a ref naming any other Secret is ignored.
func loadTokenFromSecret(ctx context.Context, cli client.Client, registry *Registry, ownSecret string) error {
	source := registry.credentialSource()
	if source == nil {
		return nil
	}
	helmPassword := registry.GetTokenSource() == nil
	secretName := source.GetTokenSecretRef()
	if secretName == "" {
		switch {
		case source.GetToken() != "" && helmPassword:
			warnInlineCredentialOnce(registry.Name, ownSecret)
		case source.GetToken() != "":
			// For backward compatibility, token can be stored in configmap directly.
			// This is not secure, so we print a warning and recommend user to upgrade.
			// The upgrade can be done by editing and saving the addon registry again.
			fmt.Printf("Warning: addon registry %s is using an insecure token stored in ConfigMap. Please edit and save this addon registry again to migrate the token to a secret.\n", registry.Name)
		case helmPassword:
			loadDroppedRef(ctx, cli, registry, source, ownSecret)
		}
		return nil
	}
	if secretName != ownSecret {
		// Only a hand-edited record carries such a ref. Treat it like a missing
		// Secret: no token, and the ref cleared with it.
		if _, warned := warnedInlineCredentials.LoadOrStore("foreign/"+registry.Name, true); !warned {
			_, _ = fmt.Fprintf(os.Stderr, "Warning: registry %s refers to token Secret %q, which is not its own (%q); the reference is ignored.\n", registry.Name, secretName, ownSecret)
		}
		source.SetToken("")
		return nil
	}
	secret := &v1.Secret{}
	if err := cli.Get(ctx, types.NamespacedName{Namespace: velatypes.DefaultKubeVelaNS, Name: secretName}, secret); err != nil {
		if apierrors.IsNotFound(err) {
			// If the secret is not found, we consider the token is empty. A Helm
			// password's ref is cleared with it.
			if helmPassword {
				source.SetToken("")
			}
			return nil
		}
		return err
	}
	source.SetToken(string(secret.Data["token"]))
	return nil
}
