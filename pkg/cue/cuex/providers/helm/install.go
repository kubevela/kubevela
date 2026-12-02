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

// Helm install action with retry-on-orphaned-state and the install-side option applier.

import (
	"context"
	"strings"
	"time"

	"github.com/pkg/errors"
	"helm.sh/helm/v3/pkg/action"
	"helm.sh/helm/v3/pkg/chart"
	"helm.sh/helm/v3/pkg/release"
	"k8s.io/klog/v2"
)

// freshInstall performs a helm install with retry logic for orphaned/corrupted state.
func (p *Provider) freshInstall(ctx context.Context, actionConfig *action.Configuration, ch *chart.Chart, releaseName, releaseNamespace string, values map[string]interface{}, options *RenderOptionsParams, postRenderer helmPostRenderer, releaseLabels map[string]string, velaCtx *ContextParams) (*release.Release, error) {
	install := p.newInstallAction(actionConfig, releaseName, releaseNamespace, options, postRenderer, releaseLabels)

	klog.Infof("Helm provider [%s]: Installing release %s in namespace %s", velaContextStr(velaCtx), releaseName, releaseNamespace)
	rel, err := install.RunWithContext(ctx, ch, values)
	if err == nil {
		return rel, nil
	}

	// If install fails due to corrupted/orphaned release secrets or ownership
	// conflicts, clean up the broken state, mark the objects this component
	// already owns for adoption, and retry once.
	if !isRetryableInstallError(err) {
		return nil, errors.Wrapf(err, "failed to install helm release %s", releaseName)
	}

	klog.Warningf("Helm provider [%s]: Install failed for %s due to orphaned state (%v), cleaning up and retrying", velaContextStr(velaCtx), releaseName, err)
	if cleanErr := p.cleanOrphanedReleaseSecrets(ctx, releaseName, releaseNamespace, velaCtx); cleanErr != nil {
		klog.Warningf("Helm provider [%s]: Failed to clean orphaned secrets for %s: %v", velaContextStr(velaCtx), releaseName, cleanErr)
		return nil, errors.Wrapf(err, "failed to install helm release %s (cleanup also failed: %v)", releaseName, cleanErr)
	}

	if claimErr := p.claimOwnedResources(ctx, actionConfig, ch, releaseName, releaseNamespace, values, options, velaCtx); claimErr != nil {
		// Not logged verbatim: the error can carry rendered chart values, credentials included.
		klog.Warningf("Helm provider [%s]: Failed to mark existing objects for adoption by %s", velaContextStr(velaCtx), releaseName)
	}

	retry := p.newInstallAction(actionConfig, releaseName, releaseNamespace, options, postRenderer, releaseLabels)
	klog.Infof("Helm provider [%s]: Retrying install for release %s after cleanup", velaContextStr(velaCtx), releaseName)
	rel, err = retry.RunWithContext(ctx, ch, values)
	if err != nil {
		return nil, errors.Wrapf(err, "failed to install helm release %s after cleanup retry", releaseName)
	}
	return rel, nil
}

// newInstallAction creates a configured helm install action.
func (p *Provider) newInstallAction(actionConfig *action.Configuration, releaseName, releaseNamespace string, options *RenderOptionsParams, postRenderer helmPostRenderer, releaseLabels map[string]string) *action.Install {
	install := action.NewInstall(actionConfig)
	install.ReleaseName = releaseName
	install.Namespace = releaseNamespace
	install.DryRun = false
	install.ClientOnly = false
	install.PostRenderer = postRenderer
	install.CreateNamespace = true
	install.Labels = releaseLabels
	install.Description = velaInstallDescription
	applyCommonInstallOptions(install, options)
	// An Application that may not create the namespace installs into its own, which exists.
	if install.CreateNamespace && postRenderer != nil && !mayCreateNamespace(context.Background(), postRenderer.context, releaseNamespace) {
		install.CreateNamespace = false
	}
	return install
}

// applyCommonInstallOptions wires user-facing options onto action.Install.
// Helm SDK v3.14.4 does not expose MaxHistory, CleanupOnFail, or Recreate on
// action.Install; those take effect only on upgrade. The asymmetry between
// this applier and applyCommonUpgradeOptions in upgrade.go is the SDK's by
// design: a fresh install has no prior state to clean, no history to bound,
// and no pods to recreate.
func applyCommonInstallOptions(install *action.Install, opts *RenderOptionsParams) {
	if opts == nil {
		return
	}
	if opts.IncludeCRDs != nil {
		install.SkipCRDs = !*opts.IncludeCRDs
	}
	if opts.Force {
		install.Force = true
	}
	if opts.Atomic {
		install.Atomic = true
	}
	if opts.Wait || opts.Atomic {
		install.Wait = true
	}
	if opts.Timeout != "" {
		if d, err := time.ParseDuration(opts.Timeout); err == nil {
			install.Timeout = d
		}
	}
	if opts.CreateNamespace != nil {
		install.CreateNamespace = *opts.CreateNamespace
	}
	if opts.SkipHooks != nil {
		install.DisableHooks = *opts.SkipHooks
	}
}

// isRetryableInstallError returns true if the error indicates orphaned state
// that can be fixed by cleaning up and retrying. The "cannot reuse a name"
// variant fires when an old release record blocks reuse of a release name
// even though the underlying resources have been cleaned up externally; the
// dash-hyphen alternative covers Helm SDK versions that emit "re-use" instead
// of "reuse".
func isRetryableInstallError(err error) bool {
	msg := err.Error()
	return strings.Contains(msg, "cannot be imported") ||
		strings.Contains(msg, "invalid ownership metadata") ||
		strings.Contains(msg, "no revision for release") ||
		strings.Contains(msg, "release: already exists") ||
		strings.Contains(msg, "cannot reuse a name that is still in use") ||
		strings.Contains(msg, "cannot re-use a name that is still in use")
}
