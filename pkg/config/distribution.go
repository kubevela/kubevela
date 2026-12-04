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
	"strings"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/multicluster"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/resourcetracker"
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

// recallCopy deletes the copy of config name that distribution app made in target, if it is still
// app's own: owned by app, or released and marked as made by app, and shared with no other
// distribution, with no owner reference. Any other Secret of that name is left alone.
func recallCopy(ctx context.Context, cli client.Client, app *v1beta1.Application, target *ClusterTarget, name string) error {
	ctx = multicluster.ContextWithClusterName(ctx, target.ClusterName)
	// Garbage collection may release the copy while it is recalled, so a conflict reads it again.
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		copied := &corev1.Secret{}
		if err := cli.Get(ctx, client.ObjectKey{Namespace: target.Namespace, Name: name}, copied); err != nil {
			return client.IgnoreNotFound(err)
		}
		if !recalls(app, copied) {
			return nil
		}
		uid, rv := copied.UID, copied.ResourceVersion
		return client.IgnoreNotFound(cli.Delete(ctx, copied, client.Preconditions{UID: &uid, ResourceVersion: &rv}))
	})
	if err != nil {
		return fmt.Errorf("failed to recall %s/%s from cluster %s: %w", target.Namespace, name, target.ClusterName, err)
	}
	return nil
}

// recalls reports whether copied is distribution app's own copy, for its recall to delete.
func recalls(app *v1beta1.Application, copied *corev1.Secret) bool {
	if len(copied.OwnerReferences) != 0 {
		return false
	}
	self := app.Namespace + "/" + app.Name
	for _, sharer := range strings.Split(copied.Annotations[oam.AnnotationAppSharedBy], ",") {
		if s := strings.TrimSpace(sharer); s != "" && applicationKey(s) != self {
			return false
		}
	}
	labels := copied.Labels
	if resourcetracker.HasAnyOwnerLabel(labels) || labels[oam.LabelAppName] != "" {
		owned := labels[oam.LabelOwnerKind] == v1beta1.ApplicationKind && labels[oam.LabelOwnerNamespace] == app.Namespace && labels[oam.LabelOwnerName] == app.Name
		legacy := labels[oam.LabelOwnerName] == "" && labels[oam.LabelAppNamespace] == app.Namespace && labels[oam.LabelAppName] == app.Name
		return owned || legacy
	}
	return copied.Annotations[types.AnnotationConfigDistributedBy] == self
}

// applicationKey is a shared-by entry as <namespace>/<name> if it names an Application, in any
// form the sharer helpers in pkg/utils/apply accept (<namespace>/<name>,
// Application/<namespace>/<name>, or a bare name in default), and "" otherwise.
func applicationKey(sharer string) string {
	switch parts := strings.Split(sharer, "/"); len(parts) {
	case 1:
		return metav1.NamespaceDefault + "/" + sharer
	case 2:
		return sharer
	case 3:
		if parts[0] == v1beta1.ApplicationKind {
			return parts[1] + "/" + parts[2]
		}
	}
	return ""
}
