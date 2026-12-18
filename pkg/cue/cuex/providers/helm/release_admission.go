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

// The controller's admission flags applied to Helm releases.
//
// --allow-cross-namespace-resource=false and --allow-resource-types confine what an
// Application may own, and the controller enforces them on what it dispatches. A Helm release
// is created by Helm during rendering, before dispatch, so it is checked here instead: the
// release namespace must be the Application's, Helm may not create a namespace, and every
// object the release will create (manifests, every hook, crds/) must pass the same rules
// before Helm creates any of them.
//
// Helm stores the pending release record, which holds the full manifest and every hook, before
// it runs a hook or creates an object; only crds/ (installed before rendering) and
// CreateNamespace come earlier. So the release is checked when Helm stores that record, through
// a wrapper around the storage driver, and crds/ are checked before Helm starts.

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"strings"

	"github.com/kubevela/pkg/util/singleton"
	"github.com/pkg/errors"
	"helm.sh/helm/v3/pkg/action"
	"helm.sh/helm/v3/pkg/chart"
	"helm.sh/helm/v3/pkg/release"
	"helm.sh/helm/v3/pkg/releaseutil"
	"helm.sh/helm/v3/pkg/storage"
	"helm.sh/helm/v3/pkg/storage/driver"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/yaml"

	"github.com/oam-dev/kubevela/pkg/component"
	"github.com/oam-dev/kubevela/pkg/legacy"
	"github.com/oam-dev/kubevela/pkg/oam/renderscope"
	"github.com/oam-dev/kubevela/pkg/resourcekeeper"
	"github.com/oam-dev/kubevela/pkg/scopeconfine"
)

// admittedActionConfig returns the action config to install or upgrade a release with: under
// the admission flags, or for a tenant-tier render, one whose storage checks the release before
// Helm creates anything (and when installing, crds/ checked now unless skipped: Helm creates
// them only on install, before it renders); under namespace confinement, one whose lookups keep
// to the Application's namespace.
func (p *Provider) admittedActionConfig(ctx context.Context, cfg *action.Configuration, ch *chart.Chart, releaseName, releaseNamespace string, options *RenderOptionsParams, velaCtx *ContextParams, installing bool) (*action.Configuration, error) {
	ownerNamespace := releaseNamespace
	if velaCtx != nil && velaCtx.AppNamespace != "" {
		ownerNamespace = velaCtx.AppNamespace
	}
	// A tenant-tier render's chart is checked here too: the post-renderer sees only the
	// manifest, not hooks or crds/, which Helm renders and creates on its own.
	tenant := tenantRender(ctx)
	if resourcekeeper.AdmissionRestricted() || tenant {
		shared := cfg
		admission := &releaseAdmission{ownerNamespace: ownerNamespace, releaseNamespace: releaseNamespace,
			// The Application an audited use is reported on.
			subject: legacy.WithSubjectOf(context.Background(), ctx),
			// Install and upgrade hooks do not run under skipHooks (delete hooks still do).
			skipHooks: options != nil && options.SkipHooks != nil && *options.SkipHooks,
			mapper:    func() (meta.RESTMapper, error) { return p.restMapperFor(shared) }}
		if tenant {
			admission.tenant = ctx
		}
		admission.crds = chartCRDs(ch)
		if installing && (options == nil || options.IncludeCRDs == nil || *options.IncludeCRDs) {
			if err := admission.checkCRDs(ch); err != nil {
				return nil, errors.Wrapf(err, "refusing helm release %s/%s", releaseNamespace, releaseName)
			}
		}
		cfg = withAdmission(cfg, admission)
	}
	if confineLookups() {
		// The Application's namespace, not the release's: the release namespace is the
		// author's to choose (where cross-namespace releases are allowed), so it is no grant
		// to read there. Without an Application namespace lookups reach only discovery, as
		// Render reads no Secrets without one.
		lookupNamespace := ""
		if velaCtx != nil {
			lookupNamespace = velaCtx.AppNamespace
		}
		cfg = withConfinedLookups(cfg, lookupNamespace)
	}
	return cfg, nil
}

// checkReleaseNamespace refuses, under --allow-cross-namespace-resource=false, a release
// outside the Application's namespace: a release's objects land in its namespace. It also asks
// the controller's installed admission check about the record Helm stores the release in, a
// Secret in the release namespace, so a namespace the Application may not write into is refused
// before Helm writes anything there.
func checkReleaseNamespace(ctx context.Context, releaseName, releaseNamespace, appNamespace string) error {
	if !resourcekeeper.AllowCrossNamespaceResource && appNamespace != "" && releaseNamespace != appNamespace {
		return errors.Errorf("refusing helm release %s: release namespace %q is outside the Application's namespace %q, and --allow-cross-namespace-resource is false", releaseName, releaseNamespace, appNamespace)
	}
	record := &unstructured.Unstructured{}
	record.SetAPIVersion("v1")
	record.SetKind("Secret")
	record.SetNamespace(releaseNamespace)
	record.SetName("sh.helm.release.v1." + releaseName)
	// Only the Application an audited use concerns comes from ctx: the check is of the hub's
	// rules, whatever cluster ctx names.
	if err := resourcekeeper.RunAdmissionCheck(legacy.WithSubjectOf(context.Background(), ctx), appNamespace, []*unstructured.Unstructured{record}); err != nil {
		return errors.Wrapf(err, "refusing helm release %s/%s", releaseNamespace, releaseName)
	}
	return nil
}

// defaultRESTMapperFor is the mapper that tells a release's namespaced kinds from its
// cluster-scoped ones: the target cluster's, through the action config.
func defaultRESTMapperFor(cfg *action.Configuration) (meta.RESTMapper, error) {
	if cfg.RESTClientGetter == nil {
		return nil, errors.New("the Helm action config has no client to map kinds with")
	}
	return cfg.RESTClientGetter.ToRESTMapper()
}

// releaseAdmission checks Helm-rendered objects against the admission flags for an
// Application in ownerNamespace whose release is in releaseNamespace.
type releaseAdmission struct {
	ownerNamespace, releaseNamespace string
	// skipHooks: the install and upgrade hooks will not run, so they create nothing to check.
	skipHooks bool
	mapper    func() (meta.RESTMapper, error)
	// tenant is the render context of a tenant-tier definition, whose objects also follow the
	// tenant write rule; nil for any other render.
	tenant context.Context
	// subject carries the Application an audited use is reported on (legacy.WithSubject) and
	// nothing else.
	subject context.Context
	// crds are the chart's CustomResourceDefinitions. Helm creates them before it stores the
	// release, so the kinds they define are judged by them, not refused as unknown.
	crds []*unstructured.Unstructured
}

// check parses docs (Helm manifests, each possibly several YAML documents) and applies the
// admission flags to every object in them. A namespaced object with no namespace is placed in
// the release namespace, as Helm places it.
func (a *releaseAdmission) check(docs ...string) error {
	var objs []*unstructured.Unstructured
	for _, doc := range docs {
		for _, m := range releaseutil.SplitManifests(doc) {
			u := &unstructured.Unstructured{}
			if err := yaml.Unmarshal([]byte(m), &u.Object); err != nil {
				return errors.Wrap(err, "cannot read a rendered object to check it against the admission flags")
			}
			if len(u.Object) == 0 {
				continue
			}
			// Helm's Build creates a List's items one by one, so each item is checked.
			items, err := listItems(u)
			if err != nil {
				return err
			}
			objs = append(objs, items...)
		}
	}
	if len(objs) == 0 {
		return nil
	}
	if a.tenant != nil {
		cli := singleton.KubeClient.Get()
		for _, u := range objs {
			t := renderscope.TargetOf(cli, clusterFrom(a.tenant), u)
			if t.Namespaced && t.Namespace == "" {
				t.Namespace = a.releaseNamespace // as Helm installs it
			}
			if err := renderscope.CheckWrite(a.tenant, t); err != nil {
				return errors.WithMessage(err, "helm chart")
			}
		}
	}
	if !resourcekeeper.AllowCrossNamespaceResource {
		mapper, err := a.mapper()
		if err != nil {
			return &admissionUnavailableError{errors.Wrap(err, "cannot check the release against --allow-cross-namespace-resource")}
		}
		for _, u := range objs {
			gvk := u.GroupVersionKind()
			mapping, err := mapper.RESTMapping(gvk.GroupKind(), gvk.Version)
			if err != nil && !meta.IsNoMatchError(err) {
				return &admissionUnavailableError{errors.Wrapf(err, "cannot map %s %s to check it against --allow-cross-namespace-resource", gvk.Kind, u.GetName())}
			}
			if err != nil {
				return errors.Wrapf(err, "cannot tell whether %s %s is namespaced, so it is refused under --allow-cross-namespace-resource=false", gvk.Kind, u.GetName())
			}
			switch {
			case mapping.Scope.Name() == meta.RESTScopeNameRoot:
				u.SetNamespace("")
			case u.GetNamespace() == "":
				u.SetNamespace(a.releaseNamespace)
			}
		}
	}
	base := a.subject
	if base == nil {
		base = context.Background()
	}
	return resourcekeeper.CheckAdmission(scopeconfine.WithDefinedKinds(base, a.crds), a.ownerNamespace, objs)
}

// listItems returns u's items when it is a List (nested Lists flattened), or u itself.
func listItems(u *unstructured.Unstructured) ([]*unstructured.Unstructured, error) {
	// Not "return out, appendListItems(u, &out)": Go does not fix whether out is read before or
	// after the call, and read first it would be empty, checking nothing.
	var out []*unstructured.Unstructured
	if err := appendListItems(u, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// appendListItems appends u, or each item of u when it is a List, to out: one shared slice,
// so nested Lists cost no more than their items.
func appendListItems(u *unstructured.Unstructured, out *[]*unstructured.Unstructured) error {
	if !u.IsList() {
		*out = append(*out, u)
		return nil
	}
	list, err := u.ToList()
	if err != nil {
		return errors.Wrapf(err, "cannot read the items of %s %s to check them against the admission flags", u.GetKind(), u.GetName())
	}
	for i := range list.Items {
		if err := appendListItems(&list.Items[i], out); err != nil {
			return err
		}
	}
	return nil
}

// admissionUnavailableError is an admission check that could not be evaluated (the cluster's
// kinds could not be read), as opposed to one that refused.
type admissionUnavailableError struct{ err error }

func (e *admissionUnavailableError) Error() string { return e.err.Error() }
func (e *admissionUnavailableError) Unwrap() error { return e.err }

// checkRelease checks every object rel will create: its manifest and its hooks. Under
// skipHooks the install and upgrade hooks do not run, but Helm stores every hook and an
// uninstall runs the delete ones, so those are checked whatever skipHooks says.
func (a *releaseAdmission) checkRelease(rel *release.Release) error {
	docs := []string{rel.Manifest}
	for _, h := range rel.Hooks {
		if !a.skipHooks || isDeleteHook(h) {
			docs = append(docs, h.Manifest)
		}
	}
	return a.check(docs...)
}

// checkDeleteHooks checks the delete hooks of rel, which an uninstall runs.
func (a *releaseAdmission) checkDeleteHooks(rel *release.Release) error {
	var docs []string
	for _, h := range rel.Hooks {
		if isDeleteHook(h) {
			docs = append(docs, h.Manifest)
		}
	}
	return a.check(docs...)
}

func isDeleteHook(h *release.Hook) bool {
	for _, e := range h.Events {
		if e == release.HookPreDelete || e == release.HookPostDelete {
			return true
		}
	}
	return false
}

// checkCRDs checks the chart's crds/, which Helm installs before rendering anything.
func (a *releaseAdmission) checkCRDs(ch *chart.Chart) error {
	var docs []string
	for _, crd := range ch.CRDObjects() {
		docs = append(docs, string(crd.File.Data))
	}
	return a.check(docs...)
}

// admittingDriver checks a release record before Helm stores it, which Helm does before it
// creates any of the release's objects.
type admittingDriver struct {
	driver.Driver
	admission *releaseAdmission
}

func (d *admittingDriver) Create(key string, rls *release.Release) error {
	if err := d.admission.checkRelease(rls); err != nil {
		return err
	}
	return d.Driver.Create(key, rls)
}

// withAdmission returns a copy of cfg whose release storage checks each release before Helm
// stores it. cfg itself, which the factory may share, is left alone.
func withAdmission(cfg *action.Configuration, a *releaseAdmission) *action.Configuration {
	c := *cfg
	c.Releases = &storage.Storage{
		Driver:     &admittingDriver{Driver: cfg.Releases.Driver, admission: a},
		MaxHistory: cfg.Releases.MaxHistory,
		Log:        cfg.Releases.Log,
	}
	return &c
}

// namespaceCreationAdmitted reports whether Helm may create the release namespace: the
// Namespace is an object the Application would own, so it passes the admission flags like the
// rest (with cross-namespace objects refused, the namespace is the Application's, which exists).
func namespaceCreationAdmitted(namespace string) bool {
	ns := &unstructured.Unstructured{}
	ns.SetAPIVersion("v1")
	ns.SetKind("Namespace")
	ns.SetName(namespace)
	return resourcekeeper.CheckAdmission(context.Background(), "", []*unstructured.Unstructured{ns}) == nil &&
		resourcekeeper.AllowCrossNamespaceResource
}

// confineLookups reports whether a chart's template-time reads (lookup) must keep to the
// Application's namespace: under namespace confinement, whoever the render acts as. Both flags
// are platform rules, not grants a user's own rights can widen, as ref-objects reads also keep
// to the namespace under --ref-objects-available-scope=namespace.
func confineLookups() bool {
	return !resourcekeeper.AllowCrossNamespaceResource || component.RefObjectsAvailableScope == component.RefObjectsAvailableScopeNamespace
}

// withConfinedLookups returns a copy of cfg whose REST config reaches only namespace and API
// discovery. Helm builds lookup's client from cfg.RESTClientGetter's REST config; its writes go
// through cfg.KubeClient, which keeps its own client and is checked by withAdmission.
func withConfinedLookups(cfg *action.Configuration, namespace string) *action.Configuration {
	if cfg.RESTClientGetter == nil {
		// Without a client Helm renders lookup empty already.
		return cfg
	}
	c := *cfg
	c.RESTClientGetter = &confinedGetter{RESTClientGetter: cfg.RESTClientGetter, namespace: namespace}
	return &c
}

type confinedGetter struct {
	action.RESTClientGetter
	namespace string
}

func (g *confinedGetter) ToRESTConfig() (*rest.Config, error) {
	rc, err := g.RESTClientGetter.ToRESTConfig()
	if err != nil {
		return nil, err
	}
	rc = rest.CopyConfig(rc)
	// A managed cluster is reached through a cluster-gateway proxy path on the hub.
	prefix := ""
	if u, err := url.Parse(rc.Host); err == nil {
		prefix = strings.TrimSuffix(u.Path, "/")
	}
	rc.Wrap(func(rt http.RoundTripper) http.RoundTripper { return confineToNamespace(rt, prefix, g.namespace) })
	return rc, nil
}

// confineToNamespace lets through requests for objects in namespace, the namespace itself, and
// read-only API discovery, and refuses everything else without sending it.
func confineToNamespace(rt http.RoundTripper, prefix, namespace string) http.RoundTripper {
	return confinedTransport{rt: rt, prefix: prefix, namespace: namespace}
}

type confinedTransport struct {
	rt                http.RoundTripper
	prefix, namespace string
}

func (t confinedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if !t.allowed(req) {
		return nil, fmt.Errorf("helm lookup refused: %s is outside namespace %s", req.URL.Path, t.namespace)
	}
	return t.rt.RoundTrip(req)
}

func (t confinedTransport) allowed(req *http.Request) bool {
	p := req.URL.Path
	if path.Clean(p) != p || !strings.HasPrefix(p, t.prefix+"/") && p != t.prefix {
		return false
	}
	seg := strings.Split(strings.Trim(strings.TrimPrefix(p, t.prefix), "/"), "/")
	read := req.Method == http.MethodGet || req.Method == http.MethodHead
	switch {
	case len(seg) == 0 || seg[0] == "":
		return read
	case seg[0] == "version" || seg[0] == "openapi":
		return read
	case seg[0] == "api":
		// /api, /api/v1 are discovery; /api/v1/namespaces/<ns>[/...] is the namespace.
		if len(seg) <= 2 {
			return read
		}
		return inNamespace(seg[2:], t.namespace, read)
	case seg[0] == "apis":
		// /apis, /apis/<group>, /apis/<group>/<version> are discovery.
		if len(seg) <= 3 {
			return read
		}
		return inNamespace(seg[3:], t.namespace, read)
	}
	return false
}

// inNamespace reports whether seg, the path after the API version, is in namespace: anything
// under namespaces/<namespace>/, and reading the namespace itself.
func inNamespace(seg []string, namespace string, read bool) bool {
	if len(seg) < 2 || seg[0] != "namespaces" || seg[1] != namespace {
		return false
	}
	return len(seg) > 2 || read
}

// chartCRDs parses the CustomResourceDefinitions in ch's crds/. A document that does not parse
// is left out: checkCRDs reports it when the chart is installed.
func chartCRDs(ch *chart.Chart) []*unstructured.Unstructured {
	if ch == nil {
		return nil
	}
	var out []*unstructured.Unstructured
	for _, crd := range ch.CRDObjects() {
		for _, m := range releaseutil.SplitManifests(string(crd.File.Data)) {
			u := &unstructured.Unstructured{}
			if err := yaml.Unmarshal([]byte(m), &u.Object); err != nil || len(u.Object) == 0 {
				continue
			}
			out = append(out, u)
		}
	}
	return out
}
