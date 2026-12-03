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

// Package helmregistry stores the Helm chart registries a platform operator
// configures once, so the helmchart component can pull private charts without
// a chart.auth.secretRef in every Application.
//
// Registries live in the vela-helm-registry ConfigMap in the KubeVela system
// namespace, one data key per registry. Each registry names a Secret in the
// same namespace that holds its credentials, in any format chart.auth accepts.
package helmregistry

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path"
	"slices"
	"sort"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/oam-dev/kubevela/apis/types"
)

const (
	// ConfigMapName is the ConfigMap in the KubeVela system namespace that
	// holds the Helm registries.
	ConfigMapName = "vela-helm-registry"
	// SecretPrefix prefixes the credentials Secret the CLI creates for a
	// registry: SecretPrefix + the registry name.
	SecretPrefix = "helm-registry-"
	// AllNamespaces in Namespaces lets Applications in every namespace use the
	// registry.
	AllNamespaces = "*"
)

// ErrNotFound is returned, wrapped, for a registry that does not exist.
var ErrNotFound = errors.New("helm registry not found")

// Registry is one Helm chart registry.
type Registry struct {
	// Name is the registry's key in the ConfigMap.
	Name string `json:"-"`
	// URL is the registry's address: oci://host[/path] for an OCI registry, or
	// http(s)://host[/path] for a Helm repository or chart download host.
	URL string `json:"url"`
	// Secret is the credentials Secret, in the KubeVela system namespace.
	Secret string `json:"secret"`
	// Namespaces are the Application namespaces that may use the registry.
	// AllNamespaces allows every namespace. It must not be empty, so a
	// registry is never shared more widely than its operator chose.
	Namespaces []string `json:"namespaces"`
}

// Validate reports whether the registry can be stored.
func (r Registry) Validate() error {
	// A DNS label, not a subdomain: the name is also a label value on the
	// Secret the CLI creates, and label values are at most 63 characters.
	if errs := validation.IsDNS1123Label(r.Name); len(errs) > 0 {
		return fmt.Errorf("invalid registry name %q: %s", r.Name, strings.Join(errs, "; "))
	}
	if _, err := parseURL(r.URL); err != nil {
		return fmt.Errorf("registry %q: %w", r.Name, err)
	}
	if r.Secret == "" {
		return fmt.Errorf("registry %q: a credentials secret is required", r.Name)
	}
	if errs := validation.IsDNS1123Subdomain(r.Secret); len(errs) > 0 {
		return fmt.Errorf("registry %q: invalid secret name %q: %s", r.Name, r.Secret, strings.Join(errs, "; "))
	}
	if len(r.Namespaces) == 0 {
		return fmt.Errorf("registry %q: set the namespaces that may use it, or %q for all namespaces", r.Name, AllNamespaces)
	}
	for _, ns := range r.Namespaces {
		if ns == AllNamespaces {
			continue
		}
		if errs := validation.IsDNS1123Label(ns); len(errs) > 0 {
			return fmt.Errorf("registry %q: invalid namespace %q: %s", r.Name, ns, strings.Join(errs, "; "))
		}
	}
	return nil
}

// AllowsNamespace reports whether an Application in namespace may use the
// registry.
func (r Registry) AllowsNamespace(namespace string) bool {
	for _, ns := range r.Namespaces {
		if ns == AllNamespaces || ns == namespace {
			return true
		}
	}
	return false
}

// location is a normalized registry or chart address.
type location struct {
	scheme string
	host   string // lowercased, without the scheme's default port
	path   string // without a trailing slash
}

var defaultPorts = map[string]string{"http": "80", "https": "443", "oci": "443"}

func parseURL(raw string) (location, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return location{}, fmt.Errorf("invalid URL %q: %w", raw, err)
	}
	scheme := strings.ToLower(u.Scheme)
	if _, ok := defaultPorts[scheme]; !ok {
		return location{}, fmt.Errorf("URL %q must use oci://, https:// or http://", raw)
	}
	if u.Hostname() == "" {
		return location{}, fmt.Errorf("URL %q has no host", raw)
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return location{}, fmt.Errorf("URL %q must not carry credentials, a query or a fragment", raw)
	}
	host := strings.ToLower(u.Hostname())
	if port := u.Port(); port != "" && port != defaultPorts[scheme] {
		host += ":" + port
	}
	// Clean the decoded path, so a .. segment (plain or percent-encoded) can
	// never climb out of a registry's path prefix.
	p := strings.TrimRight(path.Clean("/"+u.Path), "/")
	return location{scheme: scheme, host: host, path: p}, nil
}

// covers reports whether the chart at chart is served by the registry at l:
// same scheme and host, and the registry path is a whole-segment prefix of the
// chart path. Matching the scheme and host exactly keeps a registry's
// credentials from being sent to any other origin.
func (l location) covers(chart location) bool {
	if l.scheme != chart.scheme || l.host != chart.host {
		return false
	}
	return l.path == "" || chart.path == l.path || strings.HasPrefix(chart.path, l.path+"/")
}

// Match returns the registry that serves chartURL for an Application in
// namespace, or nil. Only registries that allow the namespace are considered.
// When several match, the one with the longest path wins, then the first by
// name, so the result does not depend on map order.
func Match(registries []Registry, chartURL, namespace string) *Registry {
	chart, err := parseURL(chartURL)
	if err != nil {
		return nil
	}
	var best *Registry
	bestLen := -1
	for i := range registries {
		r := registries[i]
		if !r.AllowsNamespace(namespace) {
			continue
		}
		loc, err := parseURL(r.URL)
		if err != nil || !loc.covers(chart) {
			continue
		}
		if len(loc.path) > bestLen || (len(loc.path) == bestLen && r.Name < best.Name) {
			best, bestLen = &registries[i], len(loc.path)
		}
	}
	return best
}

func configMapKey() client.ObjectKey {
	return client.ObjectKey{Namespace: types.DefaultKubeVelaNS, Name: ConfigMapName}
}

// List returns the stored registries sorted by name. A missing ConfigMap means
// no registries.
func List(ctx context.Context, c client.Reader) ([]Registry, error) {
	cm := &corev1.ConfigMap{}
	if err := c.Get(ctx, configMapKey(), cm); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("reading Helm registries from %s: %w", configMapKey(), err)
	}
	return Parse(cm)
}

// Parse reads the registries stored in cm, sorted by name, like List. It does not
// change cm, so it can read a watch's cached copy.
func Parse(cm *corev1.ConfigMap) ([]Registry, error) {
	registries := make([]Registry, 0, len(cm.Data))
	invalid := &InvalidEntriesError{}
	for name, raw := range cm.Data {
		r := Registry{}
		if err := json.Unmarshal([]byte(raw), &r); err != nil {
			invalid.Names = append(invalid.Names, name)
			invalid.errs = append(invalid.errs, fmt.Errorf("helm registry %q in %s is not valid JSON: %w", name, configMapKey(), err))
			continue
		}
		r.Name = name
		registries = append(registries, r)
	}
	sort.Slice(registries, func(i, j int) bool { return registries[i].Name < registries[j].Name })
	if len(invalid.Names) > 0 {
		sort.Strings(invalid.Names)
		return registries, invalid
	}
	return registries, nil
}

// InvalidEntriesError reports registries that could not be read. List returns it
// together with the registries that could, so one broken entry does not hide the
// others from a caller that can work with those.
type InvalidEntriesError struct {
	// Names are the unreadable registries, sorted.
	Names []string
	errs  []error
}

func (e *InvalidEntriesError) Error() string {
	if len(e.errs) == 0 {
		return fmt.Sprintf("helm registries %v in %s cannot be read", e.Names, configMapKey())
	}
	return errors.Join(e.errs...).Error()
}

// Has reports whether the registry called name is one that could not be read.
func (e *InvalidEntriesError) Has(name string) bool {
	return slices.Contains(e.Names, name)
}

// Get returns the named registry, or an error when it does not exist. Another
// registry that cannot be read does not stop it; this one being unreadable returns
// an InvalidEntriesError.
func Get(ctx context.Context, c client.Reader, name string) (*Registry, error) {
	registries, err := List(ctx, c)
	var invalid *InvalidEntriesError
	if errors.As(err, &invalid) && !invalid.Has(name) {
		err = nil
	}
	if err != nil {
		return nil, err
	}
	for i := range registries {
		if registries[i].Name == name {
			return &registries[i], nil
		}
	}
	return nil, fmt.Errorf("helm registry %q not found: %w", name, ErrNotFound)
}

// Put adds or replaces a registry after validating it. Registries share one
// ConfigMap, so a write that loses a race with another writer (a conflicting
// update, or a create that someone else won) re-reads and tries again rather
// than dropping either registry.
func Put(ctx context.Context, c client.Client, r Registry) error {
	if err := r.Validate(); err != nil {
		return err
	}
	raw, err := json.Marshal(r)
	if err != nil {
		return err
	}
	return retryOnRace(func() error {
		cm := &corev1.ConfigMap{}
		err := c.Get(ctx, configMapKey(), cm)
		switch {
		case apierrors.IsNotFound(err):
			cm = &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{Namespace: types.DefaultKubeVelaNS, Name: ConfigMapName},
				Data:       map[string]string{r.Name: string(raw)},
			}
			return c.Create(ctx, cm)
		case err != nil:
			return err
		}
		if cm.Data == nil {
			cm.Data = map[string]string{}
		}
		cm.Data[r.Name] = string(raw)
		return c.Update(ctx, cm)
	})
}

// Delete removes a registry. It returns the removed registry, decoded from the
// same read it was deleted from, so the caller can clean up a credentials
// Secret it created.
func Delete(ctx context.Context, c client.Client, name string) (*Registry, error) {
	var removed *Registry
	err := retryOnRace(func() error {
		cm := &corev1.ConfigMap{}
		if err := c.Get(ctx, configMapKey(), cm); err != nil {
			if apierrors.IsNotFound(err) {
				return fmt.Errorf("helm registry %q not found: %w", name, ErrNotFound)
			}
			return err
		}
		raw, ok := cm.Data[name]
		if !ok {
			return fmt.Errorf("helm registry %q not found: %w", name, ErrNotFound)
		}
		// An entry that cannot be read is removed too, so it can be cleaned up;
		// what it held is unknown, so the returned registry has only its name.
		r := Registry{}
		if err := json.Unmarshal([]byte(raw), &r); err != nil {
			r = Registry{}
		}
		r.Name = name
		delete(cm.Data, name)
		removed = &r
		return c.Update(ctx, cm)
	})
	if err != nil {
		return nil, err
	}
	return removed, nil
}

// retryOnRace reruns fn while it loses a race on the shared ConfigMap.
func retryOnRace(fn func() error) error {
	return retry.OnError(retry.DefaultRetry, func(err error) bool {
		return apierrors.IsConflict(err) || apierrors.IsAlreadyExists(err)
	}, fn)
}
