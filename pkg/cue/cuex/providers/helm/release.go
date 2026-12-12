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

package helm

// Dispatches between install and upgrade based on existing release state, fingerprint match, and publishVersion pin.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"time"

	pkgmulticluster "github.com/kubevela/pkg/multicluster"
	"github.com/kubevela/pkg/util/singleton"
	"github.com/pkg/errors"
	"helm.sh/helm/v3/pkg/action"
	"helm.sh/helm/v3/pkg/chart"
	"helm.sh/helm/v3/pkg/release"
	"helm.sh/helm/v3/pkg/storage/driver"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/auth"
)

// computeReleaseFingerprint builds a deterministic string from chart version and a
// SHA-256 hash of the values so repeated reconciles with no real changes can be
// detected cheaply without calling the Kubernetes API.
//
// Empty-values inputs are normalised to an empty map before hashing. Helm
// stores release.Config as nil when no values were supplied, but mergeValues
// returns map[string]interface{}{} for the same logical input — without this
// guard the two would hash to sha256("null") and sha256("{}") respectively,
// causing the dedup check below to mis-fire and trigger spurious helm upgrades
// on every reconcile for any release that was installed with empty/optional
// values.
func computeReleaseFingerprint(ch *chart.Chart, values map[string]interface{}) string {
	version := ""
	if ch != nil && ch.Metadata != nil {
		version = ch.Metadata.Version
	}
	if values == nil {
		values = map[string]interface{}{}
	}
	valuesJSON, _ := json.Marshal(values)
	h := sha256.Sum256(valuesJSON)
	return version + "|" + hex.EncodeToString(h[:])
}

// installOrUpgradeChart performs a real Helm install or upgrade against the cluster.
// It uses a post-renderer to inject KubeVela ownership labels so the deployed
// resources are immediately owned by the application.
//
// Dedup: a SHA-256 fingerprint of (chartVersion, values) is checked against the
// live release in the cluster. If the release is already deployed with an
// identical fingerprint, and its app.oam.dev/postRenderHash label matches the
// hash of the active post-render config, the call is a no-op and the deployed
// manifest is returned, preventing spurious revision bumps on every reconcile.
// Nothing about the release is kept in memory between calls: release names,
// namespaces and manifests are tenant-chosen, and the live release is read on
// every call anyway.
//
// KubeVela labels are also set on the Helm action (install.Labels / upgrade.Labels)
// so they are embedded in the Kubernetes release Secret by the Helm SDK. This allows
// KubeVela to track the release Secret in its ResourceTracker and delete it when the
// Application is deleted — which removes the release from `helm list`.
//
// Returns the release manifest string, notes, release version, and any error.
//
// Operations on one release are serialised by a lock of that release alone, and all releases
// share a bounded pool of operation slots; see release_lock.go for what a chart that never
// finishes rendering still holds. The operation gives its slot back while Helm only waits
// (release_wait.go), keeping the release's lock.
func (p *Provider) installOrUpgradeChart(ctx context.Context, ch *chart.Chart, releaseName, releaseNamespace string, values map[string]interface{}, options *RenderOptionsParams, velaCtx *ContextParams) (string, string, int, error) {
	key := releaseCacheKey(clusterFrom(ctx), releaseNamespace, releaseName)
	unlock, err := p.releaseLocks.acquire(ctx, key)
	if err != nil {
		return "", "", 0, err
	}
	slot, err := acquireHeldSlot(ctx, helmOperationSlots, helmResumeSlots, "helm release "+key)
	if err != nil {
		unlock()
		return "", "", 0, err
	}
	type out struct {
		manifest, notes string
		version         int
	}
	// The operation runs on a context nothing cancels. Once Helm has started writing a release,
	// abandoning it halfway leaves the release failed; and Helm's upgrade watches its context
	// in a goroutine that, if the context ends just as the upgrade returns, marks the finished
	// release failed after the fact. A caller that stops waiting therefore lets the operation
	// finish: its wait is bounded by the capped options.timeout, and its render cannot be
	// interrupted in any case.
	opCtx := context.WithoutCancel(ctx)
	r, err := runBounded(ctx, "helm install or upgrade of release "+key, func() { slot.free(); unlock() }, func() (out, error) {
		m, n, v, err := p.installOrUpgradeLocked(opCtx, slot, ch, releaseName, releaseNamespace, values, options, velaCtx)
		return out{m, n, v}, err
	})
	return r.manifest, r.notes, r.version, err
}

// installOrUpgradeLocked is installOrUpgradeChart's body; the caller holds the release's lock
// and slot, which Helm's waits give back while they last.
func (p *Provider) installOrUpgradeLocked(ctx context.Context, slot *heldSlot, ch *chart.Chart, releaseName, releaseNamespace string, values map[string]interface{}, options *RenderOptionsParams, velaCtx *ContextParams) (string, string, int, error) {
	fingerprint := computeReleaseFingerprint(ch, values)

	actionConfig, err := p.actionConfigFactory(ctx, releaseNamespace)
	if err != nil {
		return "", "", 0, err
	}
	var postRender *PostRenderParams
	if options != nil {
		postRender = options.PostRender
	}
	postRenderer := withScopeCheck(ctx, newPostRenderer(ctx, postRender, velaCtx, releaseName, releaseNamespace), releaseNamespace)

	// Build labels to embed in the release Secret so KubeVela can track and
	// delete it via the ResourceTracker when the Application is deleted.
	postRenderHash := postRenderFingerprint(postRender)
	releaseLabels, upgradeLabels := releaseLabelsFor(velaCtx, postRenderHash)

	// Always read the live release from the cluster, so an externally deleted
	// release (helm uninstall, deleted secrets, namespace deletion) is noticed.
	getAction := action.NewGet(actionConfig)
	existingRelease, getErr := getAction.Run(releaseName)
	installing := getErr != nil || existingRelease == nil
	if actionConfig, err = p.admittedActionConfig(ctx, actionConfig, ch, releaseName, releaseNamespace, options, velaCtx, installing); err != nil {
		return "", "", 0, err
	}
	actionConfig = withSlotFreeWaits(actionConfig, slot)

	if getErr != nil {
		// Any non-NotFound error here means the helm storage driver could not
		// return a clean release object: either the secret is corrupted
		// (e.g., bad base64 in .data.release, truncated gzip stream, malformed
		// JSON) or the release is genuinely absent. Both must fall through to
		// the fresh-install path. freshInstall's retry harness then kicks in:
		// if the install fails with one of the orphan-state errors recognised
		// by isRetryableInstallError, cleanOrphanedReleaseSecrets deletes the
		// corrupted secrets via the Kubernetes API and a second install
		// succeeds. This auto-recovery is the documented contract — the
		// corresponding e2e regression at test/e2e-test/helmchart_test.go
		// (Helmchart Self-Healing / "should recover from corrupted Helm
		// release secret") exercises exactly this path.
		//
		// The narrower behaviour of only falling through on
		// driver.ErrReleaseNotFound would be safer against transient RBAC /
		// API errors masking an existing healthy release, but it breaks the
		// corrupt-secret recovery contract; the e2e test is the binding
		// signal here. Log non-NotFound errors at warning level so operators
		// can spot a stuck RBAC condition that the recovery path then
		// addresses (or fails to address).
		if !errors.Is(getErr, driver.ErrReleaseNotFound) {
			klog.Warningf("Helm provider [%s]: Get for release %s returned a non-NotFound error (likely a corrupted release secret): %v. Falling through to fresh install + orphan-state recovery.", velaContextStr(velaCtx), releaseName, getErr)
		}
	}

	if getErr == nil && existingRelease != nil {
		if err := p.checkReleaseOwner(ctx, existingRelease, velaCtx); err != nil {
			return "", "", 0, err
		}
		// A release without this component's labels (a plain helm install, or one whose
		// owning Application is gone) is adopted by forcing an upgrade, even if the
		// fingerprint matches, so the post-renderer labels every resource.
		needsAdoption := velaCtx != nil && !isOwnedByVela(existingRelease, velaCtx)
		if needsAdoption {
			klog.Infof("Helm provider [%s]: Release %s exists but was not installed by KubeVela (missing ownership labels), forcing upgrade to adopt", velaContextStr(velaCtx), releaseName)
			// Label all existing release secrets with KubeVela ownership so they
			// can be tracked by the ResourceTracker and cleaned up on App deletion.
			p.labelReleaseSecrets(ctx, releaseNamespace, releaseName, velaCtx)
		}

		// publishVersion pin short-circuit: when the App is at a stable
		// publishVersion pin AND the deployed release was installed at the
		// same pin AND the chart version is unchanged, return the deployed
		// manifest unchanged regardless of any apparent values drift.
		//
		// Without this, a render path that bypasses the workflow gate
		// (state-keep / drift detection / post-dispatch traits / periodic
		// CUE evaluation) re-merges valuesFrom sources and the cluster-side
		// fingerprint compare below would mis-fire whenever a referenced
		// CM/Secret was edited. The user's explicit pin is the contract:
		// nothing changes until they bump the pin.
		//
		// Initial install has no existingRelease so this branch is skipped,
		// and the initial mergeValues runs normally — picking up the
		// referenced CM/Secret content and stamping it into the release.
		if !needsAdoption && velaCtx != nil && velaCtx.PublishVersion != "" &&
			existingRelease.Info != nil && existingRelease.Info.Status == release.StatusDeployed &&
			existingRelease.Chart != nil && existingRelease.Chart.Metadata != nil &&
			existingRelease.Chart.Metadata.Version == ch.Metadata.Version &&
			existingRelease.Labels["app.oam.dev/publishVersion"] == velaCtx.PublishVersion {
			rel, err := p.holdPinnedRelease(ctx, actionConfig, ch, existingRelease, options, postRenderer, upgradeLabels, postRenderHash, velaCtx)
			if err != nil {
				return "", "", 0, err
			}
			return rel.Manifest, rel.Info.Notes, rel.Version, nil
		}

		// A failed revision with the same inputs fails the same way when retried
		// right away, and every attempt is another failed revision, so wait,
		// longer after each failure. A change to the inputs retries at once.
		if !needsAdoption {
			if err := failedUpgradeBackoff(actionConfig, ch, existingRelease, fingerprint, postRenderHash); err != nil {
				return "", "", 0, err
			}
		}

		// Release exists — check if it is already deployed with the same fingerprint
		if !needsAdoption && existingRelease.Info != nil && existingRelease.Info.Status == release.StatusDeployed {
			clusterFingerprint := computeReleaseFingerprint(existingRelease.Chart, existingRelease.Config)
			// With a post-render, the latest revision must also be one KubeVela
			// rendered: a helm upgrade or rollback from the CLI keeps the chart,
			// values and hash label but drops the post-render patches.
			postRenderApplied := postRenderHash == "" || renderedByVela(existingRelease)
			if !postRenderApplied {
				klog.Infof("Helm provider [%s]: Release %s was last changed outside KubeVela, upgrading to re-apply the post-render", velaContextStr(velaCtx), releaseName)
			}
			if clusterFingerprint == fingerprint && existingRelease.Labels[postRenderHashLabel] == postRenderHash && postRenderApplied {
				klog.V(3).Infof("Helm provider [%s]: Release %s already deployed and unchanged (cluster fingerprint match), skipping upgrade", velaContextStr(velaCtx), releaseName)
				return existingRelease.Manifest, existingRelease.Info.Notes, existingRelease.Version, nil
			}
		}

		// Fingerprint differs, needs adoption, or release is not in a clean deployed state — upgrade
		rel, err := p.performUpgrade(ctx, actionConfig, ch, releaseName, releaseNamespace, values, options, postRenderer, upgradeLabels, velaCtx)
		if err != nil {
			return "", "", 0, err
		}
		return rel.Manifest, rel.Info.Notes, rel.Version, nil
	}

	// No existing release — perform a fresh install
	rel, err := p.freshInstall(ctx, actionConfig, ch, releaseName, releaseNamespace, values, options, postRenderer, releaseLabels, velaCtx)
	if err != nil {
		return "", "", 0, err
	}
	klog.Infof("Helm provider [%s]: Successfully installed release %s", velaContextStr(velaCtx), releaseName)
	return rel.Manifest, rel.Info.Notes, rel.Version, nil
}

// checkReleaseOwner refuses a release that another live Application, or another component of
// this one, owns. Helm release names are unique per namespace, so installing over it would
// replace that owner's workload.
func (p *Provider) checkReleaseOwner(ctx context.Context, rel *release.Release, velaCtx *ContextParams) error {
	if rel == nil {
		return nil
	}
	return p.checkOwnerLabels(ctx, rel.Labels, rel.Namespace, rel.Name, velaCtx)
}

// checkOwnerLabels applies checkReleaseOwner's rule to the owner labels a release, or one of its
// Secrets, carries: none, this component, or an owner that is gone are let through.
func (p *Provider) checkOwnerLabels(ctx context.Context, labels map[string]string, namespace, name string, velaCtx *ContextParams) error {
	if velaCtx == nil {
		return nil
	}
	ownerName := labels["app.oam.dev/name"]
	if ownerName == "" {
		return nil
	}
	ownerNamespace, ownerComponent := labels["app.oam.dev/namespace"], labels["app.oam.dev/component"]
	// The provider writes all three, so one missing is not ours to complete by guessing.
	if ownerNamespace == "" || ownerComponent == "" {
		return errors.Errorf("helm release %s/%s has incomplete ownership labels; refusing to adopt it", namespace, name)
	}
	if ownerName == velaCtx.AppName && ownerNamespace == velaCtx.AppNamespace && ownerComponent == velaCtx.Name {
		return nil
	}
	exists, err := p.ownerAppExists(ctx, ownerNamespace, ownerName)
	if err != nil {
		return errors.Wrapf(err, "failed to check the owner of helm release %s/%s", namespace, name)
	}
	if !exists {
		klog.Infof("Helm provider [%s]: Release %s/%s belonged to Application %s/%s, which no longer exists; adopting it",
			velaContextStr(velaCtx), namespace, name, ownerNamespace, ownerName)
		return nil
	}
	if ownerName == velaCtx.AppName && ownerNamespace == velaCtx.AppNamespace {
		return errors.Errorf("helm release %s/%s belongs to component %s of this Application; set release.name to give component %s its own release",
			namespace, name, ownerComponent, velaCtx.Name)
	}
	return errors.Errorf("helm release %s/%s belongs to Application %s/%s (component %s); set release.name to give this component its own release",
		namespace, name, ownerNamespace, ownerName, ownerComponent)
}

// hubAppExists looks the Application up on the hub as the controller: the render's context may
// target a managed cluster and carry the Application user's identity, and neither applies here.
func hubAppExists(ctx context.Context, namespace, name string) (bool, error) {
	ctx = auth.ContextClearUserInfo(pkgmulticluster.WithCluster(ctx, pkgmulticluster.Local))
	err := singleton.KubeClient.Get().Get(ctx, client.ObjectKey{Namespace: namespace, Name: name}, &v1beta1.Application{})
	switch {
	case err == nil:
		return true, nil
	case apierrors.IsNotFound(err):
		return false, nil
	default:
		return false, err
	}
}

// Backoff for retrying a release whose latest revision failed with the inputs
// it is asked for again: failedUpgradeRetryBase after the first failure,
// doubling after each one, up to failedUpgradeRetryMax.
const (
	failedUpgradeRetryBase = 15 * time.Second
	failedUpgradeRetryMax  = 5 * time.Minute
)

// failedUpgradeRetryWait reports how much longer to wait before retrying rel,
// or false when it may be retried now: it did not fail, its inputs differ from
// the requested ones, or the backoff has passed.
func failedUpgradeRetryWait(history []*release.Release, rel *release.Release, name, fingerprint, postRenderHash string, now time.Time) (time.Duration, bool) {
	sameFailure := func(r *release.Release) bool {
		return r != nil && r.Info != nil && r.Info.Status == release.StatusFailed &&
			chartName(r.Chart) == name &&
			computeReleaseFingerprint(r.Chart, r.Config) == fingerprint &&
			r.Labels[postRenderHashLabel] == postRenderHash
	}
	if !sameFailure(rel) {
		return 0, false
	}
	sort.Slice(history, func(i, j int) bool { return history[i].Version > history[j].Version })
	failures := 0
	for _, r := range history {
		if !sameFailure(r) {
			break
		}
		failures++
	}
	wait := failedUpgradeRetryMax
	if failures > 0 && failures < 16 {
		if w := failedUpgradeRetryBase << (failures - 1); w < wait {
			wait = w
		}
	}
	remaining := wait - now.Sub(rel.Info.LastDeployed.Time)
	if remaining <= 0 {
		return 0, false
	}
	return remaining, true
}

// releaseLabelsFor returns the labels for a release install and for an upgrade.
// Both carry the KubeVela ownership labels and, with a post-render, its hash.
// Upgrades carry the previous release's labels forward, so when there is no
// post-render the upgrade labels delete a stale hash explicitly; otherwise the
// dedup check would see a mismatch and upgrade on every reconcile.
func releaseLabelsFor(velaCtx *ContextParams, postRenderHash string) (install, upgrade map[string]string) {
	install = velaOwnerLabels(velaCtx)
	if postRenderHash != "" {
		if install == nil {
			install = map[string]string{}
		}
		install[postRenderHashLabel] = postRenderHash
		return install, install
	}
	upgrade = make(map[string]string, len(install)+1)
	for k, v := range install {
		upgrade[k] = v
	}
	upgrade[postRenderHashLabel] = helmLabelDelete
	return install, upgrade
}

// failedUpgradeBackoff returns an error while rel failed with the same inputs
// and its retry backoff has not passed. It reads the release history only when
// the latest revision failed.
func failedUpgradeBackoff(actionConfig *action.Configuration, ch *chart.Chart, rel *release.Release, fingerprint, postRenderHash string) error {
	if rel == nil || rel.Info == nil || rel.Info.Status != release.StatusFailed {
		return nil
	}
	history, err := actionConfig.Releases.History(rel.Name)
	if err != nil {
		history = []*release.Release{rel}
	}
	wait, ok := failedUpgradeRetryWait(history, rel, chartName(ch), fingerprint, postRenderHash, time.Now())
	if !ok {
		return nil
	}
	return fmt.Errorf("helm release %s failed with the same chart, values and post-render, retrying in %s: %s",
		rel.Name, wait.Round(time.Second), redactCredentials(rel.Info.Description))
}

// holdPinnedRelease returns the release a publishVersion pin holds. With a
// post-render, a latest revision KubeVela did not render (a helm upgrade or
// rollback from the CLI) has lost the patches, so it is upgraded again with the
// chart and values it already has: the post-render comes back and the pin still
// keeps out any change to the values.
func (p *Provider) holdPinnedRelease(ctx context.Context, actionConfig *action.Configuration, ch *chart.Chart, rel *release.Release, options *RenderOptionsParams, postRenderer helmPostRenderer, upgradeLabels map[string]string, postRenderHash string, velaCtx *ContextParams) (*release.Release, error) {
	if postRenderHash == "" || renderedByVela(rel) {
		klog.V(2).Infof("Helm provider [%s]: Release %s held by publishVersion pin %q, skipping upgrade",
			velaContextStr(velaCtx), rel.Name, velaCtx.PublishVersion)
		return rel, nil
	}
	klog.Infof("Helm provider [%s]: Release %s held by publishVersion pin %q was changed outside KubeVela, re-applying the post-render with its pinned values",
		velaContextStr(velaCtx), rel.Name, velaCtx.PublishVersion)
	// The fetched chart, not rel.Chart: Helm does not store a chart's subcharts
	// in the release, so rel.Chart would render without them and prune their
	// resources. The pin keeps the fetched chart at the same version, though not the
	// same content: a chart published again under that version brings its changes.
	return p.performUpgrade(ctx, actionConfig, ch, rel.Name, rel.Namespace, rel.Config, options, postRenderer, upgradeLabels, velaCtx)
}

// chartName is the chart's name, or "" when it has no metadata.
func chartName(ch *chart.Chart) string {
	if ch == nil || ch.Metadata == nil {
		return ""
	}
	return ch.Metadata.Name
}

// credentialPatterns match credentials that can appear in error text: the
// userinfo of a URL, and token-like query parameters.
var credentialPatterns = []struct {
	re   *regexp.Regexp
	repl string
}{
	{regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*://)[^/\s@"']+@`), "${1}***@"},
	{regexp.MustCompile(`(?i)([?&](?:access_token|token|password|passwd|secret|sig|signature|x-amz-signature|x-amz-credential)=)[^&\s"']+`), "${1}***"},
}

// redactCredentials removes credentials from free text before it is returned or
// logged.
func redactCredentials(s string) string {
	for _, p := range credentialPatterns {
		s = p.re.ReplaceAllString(s, p.repl)
	}
	return s
}
