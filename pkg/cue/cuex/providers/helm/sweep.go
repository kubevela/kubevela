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

// Removes hub releases an Application's components have left behind on the hub.

import (
	"context"
	"fmt"
	"strings"

	pkgmulticluster "github.com/kubevela/pkg/multicluster"
	"github.com/pkg/errors"
	"helm.sh/helm/v3/pkg/action"
	"helm.sh/helm/v3/pkg/release"
	"helm.sh/helm/v3/pkg/storage/driver"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	kerrors "k8s.io/apimachinery/pkg/util/errors"
	"k8s.io/klog/v2"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/auth"
	"github.com/oam-dev/kubevela/pkg/legacy"
	"github.com/oam-dev/kubevela/pkg/resourcekeeper"
)

// releaseSecretPrefix is the name prefix of every Helm release Secret.
const releaseSecretPrefix = "sh.helm.release.v1."

// ComponentResourceLister is the part of a resource keeper the sweep reads: what the current
// ResourceTracker holds for a component.
type ComponentResourceLister interface {
	ComponentResources(component string) []v1beta1.ManagedResource
	GetAppliedResources() []common.ClusterObjectReference
}

// SweepHubReleases uninstalls the hub releases of an Application's components that its
// ResourceTracker places only on managed clusters. 1.11 installed a helmchart component on the
// hub whatever its placement; that copy is left running once the release is installed where
// the component is placed. Call it once a workflow run has succeeded, when every placement has
// been dispatched and recorded.
func SweepHubReleases(ctx context.Context, app *v1beta1.Application, keeper ComponentResourceLister) error {
	if !tracksManagedClusterRelease(keeper.GetAppliedResources()) {
		return nil
	}
	return NewProvider().sweepHubReleases(ctx, app, func(component string) (bool, bool) {
		var onHub, elsewhere bool
		for _, mr := range keeper.ComponentResources(component) {
			if pkgmulticluster.IsLocal(mr.Cluster) {
				onHub = true
			} else {
				elsewhere = true
			}
		}
		return onHub, elsewhere
	})
}

// tracksManagedClusterRelease reports whether any Helm release Secret is tracked on a managed
// cluster, the only case with a hub copy to sweep.
func tracksManagedClusterRelease(refs []common.ClusterObjectReference) bool {
	for _, ref := range refs {
		if ref.Kind == "Secret" && strings.HasPrefix(ref.Name, releaseSecretPrefix) && !pkgmulticluster.IsLocal(ref.Cluster) {
			return true
		}
	}
	return false
}

// sweepHubReleases uninstalls each hub release labelled for the Application whose component
// placement reports as rendered elsewhere and not on the hub. A component with no tracked
// resources is left alone: there is nothing to judge its placement by.
// Releases are found as the controller and uninstalled as the Application's user, as they were
// installed.
func (p *Provider) sweepHubReleases(ctx context.Context, app *v1beta1.Application, placement func(component string) (onHub, elsewhere bool)) error {
	appName, appNamespace := app.Name, app.Namespace
	ctx = pkgmulticluster.WithCluster(ctx, pkgmulticluster.Local)
	userCtx := auth.ContextWithUserInfo(ctx, app)
	ctx = auth.ContextClearUserInfo(ctx)
	clientset, err := p.kubeClientFactory(ctx)
	if err != nil {
		return err
	}
	secrets, err := clientset.CoreV1().Secrets(metav1.NamespaceAll).List(ctx, metav1.ListOptions{
		LabelSelector: fmt.Sprintf("owner=helm,app.oam.dev/name=%s,app.oam.dev/namespace=%s", appName, appNamespace),
	})
	if err != nil {
		return errors.Wrap(err, "failed to list hub release secrets")
	}
	type releaseKey struct{ namespace, name, component string }
	releases := map[releaseKey]bool{}
	for _, s := range secrets.Items {
		releases[releaseKey{s.Namespace, s.Labels["name"], s.Labels["app.oam.dev/component"]}] = true
	}
	var errs []error
	for r := range releases {
		if onHub, elsewhere := placement(r.component); onHub || !elsewhere {
			continue
		}
		cfg, err := p.actionConfigFactory(userCtx, r.namespace)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		err = p.uninstallLocked(ctx, cfg, r.namespace, r.name, appNamespace)
		if err != nil && !errors.Is(err, driver.ErrReleaseNotFound) {
			errs = append(errs, errors.Wrapf(err, "failed to uninstall hub release %s/%s", r.namespace, r.name))
			continue
		}
		klog.Infof("Helm provider [app=%s/%s component=%s]: Uninstalled hub release %s/%s, which the component no longer places on the hub",
			appNamespace, appName, r.component, r.namespace, r.name)
	}
	return kerrors.NewAggregate(errs)
}

// uninstallLocked uninstalls a hub release under its release lock and an operation slot, as an
// install or upgrade runs: the sweep stops waiting when its context ends, and an uninstall that
// is still running (a stuck hook, say) keeps the release locked and its slot taken until it
// finishes, a panic included.
//
// Under the admission flags a release installed before they were tightened can carry delete
// hooks they refuse; its uninstall then runs without hooks rather than create those objects.
func (p *Provider) uninstallLocked(ctx context.Context, cfg *action.Configuration, namespace, name, ownerNamespace string) error {
	key := releaseCacheKey(pkgmulticluster.Local, namespace, name)
	unlock, err := p.releaseLocks.acquire(ctx, key)
	if err != nil {
		return err
	}
	freeSlot, err := acquireSlot(ctx, helmOperationSlots, "helm uninstall of release "+key)
	if err != nil {
		unlock()
		return err
	}
	uninstall := action.NewUninstall(cfg)
	if uninstall.DisableHooks, err = p.uninstallHooks(ctx, cfg, namespace, name, ownerNamespace); err != nil {
		freeSlot()
		unlock()
		return err
	}
	_, err = runBounded(ctx, "helm uninstall of release "+key, func() { freeSlot(); unlock() }, func() (*release.UninstallReleaseResponse, error) {
		return uninstall.Run(name)
	})
	return err
}

// uninstallHooks reports whether an uninstall of a release must run without its delete hooks:
// under the admission flags, when they refuse one of those hooks, or when the release cannot be
// read to check them (fail closed). An error means the flags could not be evaluated (the
// cluster's kinds could not be read); the uninstall then waits for a later sweep rather than
// skip hooks that may be allowed. An audited use is reported on the Application ctx carries.
func (p *Provider) uninstallHooks(ctx context.Context, cfg *action.Configuration, namespace, name, ownerNamespace string) (bool, error) {
	if !resourcekeeper.AdmissionRestricted() {
		return false, nil
	}
	rel, err := cfg.Releases.Last(name)
	if err != nil {
		klog.Warningf("Helm provider: uninstalling release %s/%s without its delete hooks, as it cannot be read to check them: %v", namespace, name, err)
		return true, nil
	}
	admission := &releaseAdmission{ownerNamespace: ownerNamespace, releaseNamespace: namespace,
		subject: legacy.WithSubjectOf(context.Background(), ctx),
		mapper:  func() (meta.RESTMapper, error) { return defaultRESTMapperFor(cfg) }}
	err = admission.checkDeleteHooks(rel)
	var unavailable *admissionUnavailableError
	switch {
	case err == nil:
		return false, nil
	case errors.As(err, &unavailable):
		return false, errors.Wrapf(err, "not uninstalling release %s/%s yet", namespace, name)
	default:
		klog.Warningf("Helm provider: uninstalling release %s/%s without its delete hooks, which the admission flags refuse: %v", namespace, name, err)
		return true, nil
	}
}
