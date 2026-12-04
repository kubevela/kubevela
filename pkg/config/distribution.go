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
	"strconv"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	configv1alpha1 "github.com/oam-dev/kubevela/apis/config.oam.dev/v1alpha1"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/apis/types"
)

// DistributionVersion is what a distribution records of a Config it copies: the Config's
// generation, and for a Config reading its properties from a Secret, that Secret's
// resourceVersion too, since editing it changes the content without touching the Config.
// It names a version of the content without recording any of it.
func DistributionVersion(ctx context.Context, cli client.Client, cfg *configv1alpha1.Config) (string, error) {
	version := strconv.FormatInt(cfg.Generation, 10)
	if cfg.Spec.PropertiesFrom == nil {
		return version, nil
	}
	props := &corev1.Secret{}
	if err := cli.Get(ctx, client.ObjectKey{Namespace: cfg.Namespace, Name: cfg.Spec.PropertiesFrom.SecretRef.Name}, props); err != nil {
		return "", fmt.Errorf("failed to read the properties Secret of config %s/%s: %w", cfg.Namespace, cfg.Name, err)
	}
	return version + "/" + props.ResourceVersion, nil
}

// DistributionKey is how a distribution names a Config in its spec and its recorded versions.
func DistributionKey(namespace, name string) string {
	return namespace + "/" + name
}

// DistributedVersions reads the versions a distribution recorded, keyed by DistributionKey.
// One that recorded none, or a record that does not parse, reads as empty.
func DistributedVersions(app *v1beta1.Application) map[string]string {
	versions := map[string]string{}
	if raw := app.GetAnnotations()[types.AnnotationConfigDistributedVersions]; raw != "" {
		_ = json.Unmarshal([]byte(raw), &versions)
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

// distributionVersions reads the version of each Config CR listed by the spec of a
// distribution in namespace ns. A config with no Config CR (a legacy Secret, or a cluster
// without the CRD) has no version, and neither has one that cannot be read now: the Config
// controller publishes a distribution that has no version for a Config the next time that
// Config reconciles.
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
		cfg := &configv1alpha1.Config{}
		if err := cli.Get(ctx, client.ObjectKey{Namespace: namespace, Name: c.Name}, cfg); err != nil {
			continue
		}
		if version, err := DistributionVersion(ctx, cli, cfg); err == nil {
			versions[DistributionKey(namespace, c.Name)] = version
		}
	}
	return versions
}
