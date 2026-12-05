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

package config

import (
	"context"
	"encoding/json"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1alpha1"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/apis/types"
)

// DistributionVersion is what a distribution records of a config it copies: the
// resourceVersion of the config's Secret. Every write of that Secret moves it, whatever
// caused it (properties, template or propertiesFrom edits, the Config replaced), and a
// reconcile that writes nothing leaves it where it was. It names a version of the content
// without recording any of it.
func DistributionVersion(secret *corev1.Secret) string {
	return secret.ResourceVersion
}

// DistributionKey is how a distribution names a Config in its spec and its recorded versions.
func DistributionKey(namespace, name string) string {
	return namespace + "/" + name
}

// DistributedVersions reads the versions a distribution recorded, keyed by DistributionKey.
// One that recorded none, or a record that does not parse to an object, reads as empty.
func DistributedVersions(app *v1beta1.Application) map[string]string {
	versions := map[string]string{}
	if raw := app.GetAnnotations()[types.AnnotationConfigDistributedVersions]; raw != "" {
		if err := json.Unmarshal([]byte(raw), &versions); err != nil || versions == nil {
			return map[string]string{}
		}
	}
	return versions
}

// DistributedConfigs reads the Configs a distribution copies, keyed by DistributionKey. A
// Config listed without a namespace is in the distribution's own.
func DistributedConfigs(app *v1beta1.Application) ([]string, error) {
	var spec CreateDistributionSpec
	if err := json.Unmarshal([]byte(app.GetAnnotations()[types.AnnotationConfigDistributionSpec]), &spec); err != nil {
		return nil, fmt.Errorf("failed to read the distribution spec of %s/%s: %w", app.Namespace, app.Name, err)
	}
	keys := make([]string, 0, len(spec.Configs))
	for _, c := range spec.Configs {
		if c == nil {
			continue
		}
		ns := c.Namespace
		if ns == "" {
			ns = app.Namespace
		}
		keys = append(keys, DistributionKey(ns, c.Name))
	}
	return keys, nil
}

// distributionVersions reads the version of the Secret of each config listed by the spec of
// a distribution in namespace ns. A config whose Secret cannot be read now has no version;
// the Config controller publishes a distribution with no version for a Config the next time
// that Config reconciles.
func distributionVersions(ctx context.Context, cli client.Client, ns string, ads *CreateDistributionSpec) map[string]string {
	versions := map[string]string{}
	for _, c := range ads.Configs {
		if c == nil {
			continue
		}
		namespace := c.Namespace
		if namespace == "" {
			namespace = ns
		}
		secret := &corev1.Secret{}
		if err := cli.Get(ctx, client.ObjectKey{Namespace: namespace, Name: c.Name}, secret); err != nil {
			continue
		}
		versions[DistributionKey(namespace, c.Name)] = DistributionVersion(secret)
	}
	return versions
}

// applyOncePolicy is the policy every distribution carries. Apply-once with no rules makes the
// ResourceTracker record the copies' metadata only: it is cluster scoped, and a full record
// would hold the Secrets' data.
func applyOncePolicy() v1beta1.AppPolicy {
	return v1beta1.AppPolicy{
		Type:       v1alpha1.ApplyOncePolicyType,
		Name:       "apply-once",
		Properties: &runtime.RawExtension{Raw: []byte(`{"enable":true}`)},
	}
}

// EnsureApplyOnce adds the apply-once policy to a distribution that has none.
func EnsureApplyOnce(app *v1beta1.Application) error {
	for _, p := range app.Spec.Policies {
		if p.Type == v1alpha1.ApplyOncePolicyType {
			return nil
		}
	}
	for _, p := range app.Spec.Policies {
		if p.Name == "apply-once" {
			return fmt.Errorf("distribution %s/%s has a %s policy named apply-once", app.Namespace, app.Name, p.Type)
		}
	}
	app.Spec.Policies = append(app.Spec.Policies, applyOncePolicy())
	return nil
}
