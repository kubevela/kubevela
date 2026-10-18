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
	"encoding/json"
	"fmt"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/pkg/errors"
	"helm.sh/helm/v3/pkg/action"
	"helm.sh/helm/v3/pkg/chart"
	"helm.sh/helm/v3/pkg/chartutil"
	"helm.sh/helm/v3/pkg/release"
	"k8s.io/apimachinery/pkg/version"
	"k8s.io/client-go/discovery"
)

// kubeVersionTimeout bounds the one request a dry-run makes, for the target cluster's version, so
// an unreachable cluster cannot hold an admission request open.
const kubeVersionTimeout = 5 * time.Second

// dryRunRender performs a client-only Helm template render that installs
// nothing. Used during webhook validation and vela dry-run to verify the chart
// can be fetched, values are valid, and templates render without errors,
// without blocking on real resource creation, hooks, or waiting. Its only
// request is for the target cluster's Kubernetes version.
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
	// Charts and templates see the target cluster's Kubernetes version, or the
	// version this build of client-go targets when it cannot be read; the real
	// install during reconciliation reads the cluster's own. Asked once the render
	// has its slot, so a full pool does not let the version requests pile up.
	if kv := p.getKubeVersion(ctx); kv != nil {
		install.KubeVersion = kv
	} else if kv := fallbackKubeVersion(); kv != nil {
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

// getKubeVersion queries the Kubernetes version of the cluster being rendered
// for, for use in dry-run rendering. Returns nil if it cannot be read.
func (p *Provider) getKubeVersion(ctx context.Context) *chartutil.KubeVersion {
	getter, err := p.restClientGetter(ctx)
	if err != nil {
		return nil
	}
	cfg, err := getter.ToRESTConfig()
	if err != nil {
		return nil
	}
	cfg.Timeout = kubeVersionTimeout
	dc, err := discovery.NewDiscoveryClientForConfig(cfg)
	if err != nil {
		return nil
	}
	// dc.ServerVersion takes no context, so the request is made here to honour ctx's cancellation.
	body, err := dc.RESTClient().Get().AbsPath("/version").Do(ctx).Raw()
	if err != nil {
		return nil
	}
	info := &version.Info{}
	if err := json.Unmarshal(body, info); err != nil {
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

// fallbackKubeVersion is the Kubernetes version this build's client-go targets,
// or nil when the build records no module versions.
var fallbackKubeVersion = sync.OnceValue(func() *chartutil.KubeVersion {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return nil
	}
	return clientGoKubeVersion(info)
})

// clientGoKubeVersion is the Kubernetes version the build's client-go targets
// (client-go v0.X.Y ships with Kubernetes v1.X.Y), or nil when info records no
// client-go version.
func clientGoKubeVersion(info *debug.BuildInfo) *chartutil.KubeVersion {
	for _, dep := range info.Deps {
		if dep.Path != "k8s.io/client-go" {
			continue
		}
		parts := strings.SplitN(strings.TrimPrefix(dep.Version, "v0."), ".", 2)
		if len(parts) != 2 || !strings.HasPrefix(dep.Version, "v0.") {
			return nil
		}
		patch, _, _ := strings.Cut(parts[1], "-")
		return &chartutil.KubeVersion{Version: fmt.Sprintf("v1.%s.%s", parts[0], patch), Major: "1", Minor: parts[0]}
	}
	return nil
}
