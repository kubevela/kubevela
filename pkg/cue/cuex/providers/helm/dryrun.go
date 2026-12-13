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

// Client-only dry-run renderer used by webhook validation, plus the cluster Kubernetes-version lookup.

import (
	"context"
	"fmt"

	"github.com/pkg/errors"
	"helm.sh/helm/v3/pkg/action"
	"helm.sh/helm/v3/pkg/chart"
	"helm.sh/helm/v3/pkg/chartutil"
	"helm.sh/helm/v3/pkg/release"
	"k8s.io/client-go/kubernetes"
)

// dryRunRender performs a client-only Helm template render without touching the
// cluster. Used during webhook validation to verify the chart can be fetched,
// values are valid, and templates render without errors — without blocking on
// real resource creation, hooks, or waiting.
func (p *Provider) dryRunRender(ctx context.Context, ch *chart.Chart, releaseName, releaseNamespace string, values map[string]interface{}, options *RenderOptionsParams, velaCtx *ContextParams) (string, string, error) {
	install := action.NewInstall(&action.Configuration{})
	install.ReleaseName = releaseName
	install.Namespace = releaseNamespace
	install.DryRun = true
	install.ClientOnly = true

	install.PostRenderer = withScopeCheck(ctx, &velaLabelPostRenderer{
		context:          velaCtx,
		releaseName:      releaseName,
		releaseNamespace: releaseNamespace,
	}, releaseNamespace)

	if options != nil {
		if options.SkipHooks != nil {
			install.DisableHooks = *options.SkipHooks
		}
	}

	// Helm renders without consulting a context, so the render runs on its own and is
	// abandoned (still holding its slot) when the caller's context or dryRunRenderTimeout ends.
	// The wait for a slot has its own bound, as some callers pass a context with no deadline;
	// the render's time starts once it has a slot.
	slotCtx, cancelSlot := context.WithTimeout(ctx, dryRunRenderTimeout)
	slotNamespace := dryRunSlotNamespace(ctx, releaseNamespace, velaCtx)
	freeSlot, err := acquireDryRunSlot(slotCtx, slotNamespace, "a dry-run render of chart "+ch.Name())
	cancelSlot()
	if err != nil {
		return "", "", err
	}
	// Set Kubernetes version capabilities so charts with kubeVersion constraints
	// don't fail against Helm's default v1.20.0. We query the real cluster version
	// via the REST config. If unreachable, the kubeVersion check is skipped (the
	// real install during reconciliation will validate it). Asked once the render
	// has its slot, so a full pool does not let the version requests pile up.
	if kv := p.getKubeVersion(); kv != nil {
		install.KubeVersion = kv
	}
	// The lookup can outlast the caller; do not start a render nobody waits for.
	if err := context.Cause(ctx); err != nil {
		freeSlot()
		return "", "", errors.Wrapf(err, "not starting the dry-run render of chart %s", ch.Name())
	}
	ctx, cancel := context.WithTimeout(ctx, dryRunRenderTimeout)
	defer cancel()
	rel, err := runBounded(ctx, "dry-run render of chart "+ch.Name(), freeSlot, func() (*release.Release, error) {
		// The caller may have ended between the check above and this goroutine starting.
		if err := context.Cause(ctx); err != nil {
			return nil, err
		}
		dryRunRenderStarted(slotNamespace)
		return install.Run(ch, values)
	})
	if err != nil {
		return "", "", errors.Wrapf(err, "dry-run render failed for chart %s", ch.Name())
	}

	return rel.Manifest, rel.Info.Notes, nil
}

// dryRunSlotNamespace is the namespace whose share of the dry-run slots a render takes: the
// Application's, as the controller or webhook recorded it, and otherwise the one the template's
// context names or the release's (a CLI dry-run, which records nothing). Not the release's first:
// where cross-namespace releases are allowed the author chooses it, and could spread renders
// over namespaces to take more than one share.
func dryRunSlotNamespace(ctx context.Context, releaseNamespace string, velaCtx *ContextParams) string {
	if app, err := renderApplication(ctx, nil); err == nil && app.namespace != "" {
		return app.namespace
	}
	if velaCtx != nil && velaCtx.AppNamespace != "" {
		return velaCtx.AppNamespace
	}
	return releaseNamespace
}

// getKubeVersion queries the cluster's Kubernetes version for use in dry-run
// rendering. Returns nil if the cluster is unreachable — Helm will then skip
// the kubeVersion constraint check, deferring it to the real install.
func (p *Provider) getKubeVersion() *chartutil.KubeVersion {
	cfg, err := p.helmClient.RESTClientGetter().ToRESTConfig()
	if err != nil {
		return nil
	}
	clientset, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil
	}
	info, err := clientset.Discovery().ServerVersion()
	if err != nil {
		return nil
	}
	// Prefer the full GitVersion (e.g. "v1.31.4") so charts with patch-level
	// kubeVersion constraints validate correctly. Fall back to "vMAJOR.MINOR"
	// only if GitVersion is empty.
	version := info.GitVersion
	if version == "" {
		version = fmt.Sprintf("v%s.%s", info.Major, info.Minor)
	}
	return &chartutil.KubeVersion{
		Version: version,
		Major:   info.Major,
		Minor:   info.Minor,
	}
}
