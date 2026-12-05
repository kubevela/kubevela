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
	"slices"

	"k8s.io/client-go/util/retry"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	configv1alpha1 "github.com/oam-dev/kubevela/apis/config.oam.dev/v1alpha1"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	apitypes "github.com/oam-dev/kubevela/apis/types"
	legacyconfig "github.com/oam-dev/kubevela/pkg/config"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/oam/util"
)

// publishDistributions publishes again every distribution of cfg whose recorded version of it
// is not version, the version of the Secret cfg has just written, so the copies take the
// content that Secret holds. One without the metadata-only apply-once policy is published even
// at the current version, so its next tracker holds no Secret data. The new publishVersion and
// the recorded version go in one write, and the comparison is against the record, not against
// an event, so a reconcile after a restart publishes whatever an earlier one did not.
func (r *Reconciler) publishDistributions(ctx context.Context, cfg *configv1alpha1.Config, version string) error {
	key := legacyconfig.DistributionKey(cfg.Namespace, cfg.Name)
	apps := &v1beta1.ApplicationList{}
	if err := r.List(ctx, apps, client.MatchingLabels{apitypes.LabelConfigCatalog: apitypes.CatalogConfigDistribution}); err != nil {
		return fmt.Errorf("failed to list config distributions: %w", err)
	}
	for i := range apps.Items {
		app := &apps.Items[i]
		if app.DeletionTimestamp != nil || (legacyconfig.DistributedVersions(app)[key] == version && legacyconfig.AppliesOnce(app)) {
			continue
		}
		configs, err := legacyconfig.DistributedConfigs(app)
		if err != nil {
			klog.ErrorS(err, "Skipping a config distribution", "application", klog.KObj(app))
			continue
		}
		if !slices.Contains(configs, key) {
			continue
		}
		if err := r.publishDistribution(ctx, client.ObjectKeyFromObject(app), key, version); err != nil {
			return err
		}
	}
	return nil
}

// publishDistribution sets a new publishVersion on a distribution and records version for key.
// A distribution without the metadata-only apply-once policy (made by an older CLI or VelaUX, or
// edited by hand) gets it in the same write, so the version it publishes records its copies as
// metadata only.
func (r *Reconciler) publishDistribution(ctx context.Context, appKey client.ObjectKey, key, version string) error {
	err := retry.RetryOnConflict(retry.DefaultBackoff, func() error {
		app := &v1beta1.Application{}
		if err := r.Get(ctx, appKey, app); err != nil {
			return client.IgnoreNotFound(err)
		}
		versions := legacyconfig.DistributedVersions(app)
		if versions[key] == version && legacyconfig.AppliesOnce(app) {
			return nil
		}
		versions[key] = version
		raw, err := json.Marshal(versions)
		if err != nil {
			return err
		}
		patch := client.MergeFromWithOptions(app.DeepCopy(), client.MergeFromWithOptimisticLock{})
		if app.Annotations == nil {
			app.Annotations = map[string]string{}
		}
		app.Annotations[oam.AnnotationPublishVersion] = util.GenerateVersion("config")
		app.Annotations[apitypes.AnnotationConfigDistributedVersions] = string(raw)
		if err := legacyconfig.EnsureApplyOnce(app); err != nil {
			return err
		}
		return r.Patch(ctx, app, patch)
	})
	if err != nil {
		return fmt.Errorf("failed to publish config distribution %s: %w", appKey, err)
	}
	return nil
}
