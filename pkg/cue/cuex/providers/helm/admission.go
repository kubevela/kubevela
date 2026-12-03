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

// Holds a release to the rules the controller applies to every other resource of an Application:
// --allow-cross-namespace-resource, --allow-resource-types and --ref-objects-available-scope.
//
// Helm creates a chart's objects itself, while the component is rendered, so the resource
// keeper's admission check at dispatch comes after them. The rules are applied here instead, at
// the two places everything Helm does passes through: its kube client, which creates and updates
// every object (templates, hooks, crds/ and the release namespace), and the REST config its
// template engine reads the cluster with (lookup).

import (
	"context"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/pkg/errors"
	"helm.sh/helm/v3/pkg/action"
	"helm.sh/helm/v3/pkg/kube"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/rest"

	"github.com/oam-dev/kubevela/pkg/component"
	"github.com/oam-dev/kubevela/pkg/resourcekeeper"
)

// applicationNamespace is the namespace of the Application a render is for, "" when it is for none.
func applicationNamespace(velaCtx *ContextParams) string {
	if velaCtx == nil {
		return ""
	}
	return velaCtx.AppNamespace
}

// writesConfined is true when a flag limits what an Application may create.
func writesConfined() bool {
	return !resourcekeeper.AllowCrossNamespaceResource || resourcekeeper.AllowResourceTypes != ""
}

// readsConfined is true when a flag keeps an Application to its own namespace.
func readsConfined() bool {
	return !resourcekeeper.AllowCrossNamespaceResource ||
		component.RefObjectsAvailableScope == component.RefObjectsAvailableScopeNamespace
}

// checkReleaseNamespace refuses a release outside its Application's namespace when
// --allow-cross-namespace-resource is off.
func checkReleaseNamespace(velaCtx *ContextParams, releaseNamespace string) error {
	appNamespace := applicationNamespace(velaCtx)
	if appNamespace == "" || resourcekeeper.AllowCrossNamespaceResource || releaseNamespace == appNamespace {
		return nil
	}
	return errors.Errorf("forbidden release namespace: %s is outside the namespace of its Application (%s)", releaseNamespace, appNamespace)
}

// mayCreateNamespace reports whether the release's namespace is one the Application may create.
// Where it may not, the install does not try: the namespace is the Application's own and exists.
func mayCreateNamespace(ctx context.Context, velaCtx *ContextParams, releaseNamespace string) bool {
	appNamespace := applicationNamespace(velaCtx)
	if appNamespace == "" || !writesConfined() {
		return true
	}
	ns := &unstructured.Unstructured{}
	ns.SetGroupVersionKind(corev1.SchemeGroupVersion.WithKind("Namespace"))
	ns.SetName(releaseNamespace)
	return resourcekeeper.CheckAdmission(ctx, appNamespace, []*unstructured.Unstructured{ns}) == nil
}

// confine holds everything the action configuration does to the Application's rules. A render for
// no Application is held to none.
func confine(ctx context.Context, actionConfig *action.Configuration, velaCtx *ContextParams, releaseNamespace string) error {
	if err := checkReleaseNamespace(velaCtx, releaseNamespace); err != nil {
		return err
	}
	appNamespace := applicationNamespace(velaCtx)
	if appNamespace == "" {
		return nil
	}
	if writesConfined() && actionConfig.KubeClient != nil {
		actionConfig.KubeClient = &admittingKubeClient{Interface: actionConfig.KubeClient, ctx: ctx, namespace: appNamespace}
	}
	if readsConfined() && actionConfig.RESTClientGetter != nil {
		actionConfig.RESTClientGetter = &namespaceReadsGetter{RESTClientGetter: actionConfig.RESTClientGetter, namespace: appNamespace}
	}
	return nil
}

// admittingKubeClient is Helm's kube client, refusing to create or update what the Application's
// rules forbid. The optional interfaces Helm looks for are passed through to the client it wraps.
type admittingKubeClient struct {
	kube.Interface
	ctx       context.Context
	namespace string
}

var (
	_ kube.InterfaceExt                 = (*admittingKubeClient)(nil)
	_ kube.InterfaceThreeWayMerge       = (*admittingKubeClient)(nil)
	_ kube.InterfaceLogs                = (*admittingKubeClient)(nil)
	_ kube.InterfaceDeletionPropagation = (*admittingKubeClient)(nil)
	_ kube.InterfaceResources           = (*admittingKubeClient)(nil)
)

// admit applies the rules to the objects Helm is about to write.
func (c *admittingKubeClient) admit(resources kube.ResourceList) error {
	manifests := make([]*unstructured.Unstructured, 0, len(resources))
	for _, info := range resources {
		u := &unstructured.Unstructured{}
		switch {
		case info.Mapping != nil:
			u.SetGroupVersionKind(info.Mapping.GroupVersionKind)
		case info.Object != nil:
			u.SetGroupVersionKind(info.Object.GetObjectKind().GroupVersionKind())
		}
		u.SetName(info.Name)
		// empty for a cluster-scoped object, which is outside every namespace
		u.SetNamespace(info.Namespace)
		manifests = append(manifests, u)
	}
	return resourcekeeper.CheckAdmission(c.ctx, c.namespace, manifests)
}

// refused is what a write that was not admitted returns. Helm reads the result of a failed
// update, so it is never nil.
func refused(err error) (*kube.Result, error) { return &kube.Result{}, err }

// Create implements kube.Interface.
func (c *admittingKubeClient) Create(resources kube.ResourceList) (*kube.Result, error) {
	if err := c.admit(resources); err != nil {
		return refused(err)
	}
	return c.Interface.Create(resources)
}

// Update implements kube.Interface.
func (c *admittingKubeClient) Update(original, target kube.ResourceList, force bool) (*kube.Result, error) {
	if err := c.admit(target); err != nil {
		return refused(err)
	}
	return c.Interface.Update(original, target, force)
}

// UpdateThreeWayMerge implements kube.InterfaceThreeWayMerge.
func (c *admittingKubeClient) UpdateThreeWayMerge(original, target kube.ResourceList, force bool) (*kube.Result, error) {
	if err := c.admit(target); err != nil {
		return refused(err)
	}
	if inner, ok := c.Interface.(kube.InterfaceThreeWayMerge); ok {
		return inner.UpdateThreeWayMerge(original, target, force)
	}
	return c.Interface.Update(original, target, force)
}

// WaitForDelete implements kube.InterfaceExt.
func (c *admittingKubeClient) WaitForDelete(resources kube.ResourceList, timeout time.Duration) error {
	if inner, ok := c.Interface.(kube.InterfaceExt); ok {
		return inner.WaitForDelete(resources, timeout)
	}
	return nil
}

// DeleteWithPropagationPolicy implements kube.InterfaceDeletionPropagation.
func (c *admittingKubeClient) DeleteWithPropagationPolicy(resources kube.ResourceList, policy metav1.DeletionPropagation) (*kube.Result, []error) {
	if inner, ok := c.Interface.(kube.InterfaceDeletionPropagation); ok {
		return inner.DeleteWithPropagationPolicy(resources, policy)
	}
	return c.Interface.Delete(resources)
}

// GetPodList implements kube.InterfaceLogs.
func (c *admittingKubeClient) GetPodList(namespace string, listOptions metav1.ListOptions) (*corev1.PodList, error) {
	if inner, ok := c.Interface.(kube.InterfaceLogs); ok {
		return inner.GetPodList(namespace, listOptions)
	}
	return nil, errors.New("the kube client does not list pods")
}

// OutputContainerLogsForPodList implements kube.InterfaceLogs.
func (c *admittingKubeClient) OutputContainerLogsForPodList(podList *corev1.PodList, namespace string, writerFunc func(namespace, pod, container string) io.Writer) error {
	if inner, ok := c.Interface.(kube.InterfaceLogs); ok {
		return inner.OutputContainerLogsForPodList(podList, namespace, writerFunc)
	}
	return errors.New("the kube client does not read pod logs")
}

// Get implements kube.InterfaceResources.
func (c *admittingKubeClient) Get(resources kube.ResourceList, related bool) (map[string][]runtime.Object, error) {
	if inner, ok := c.Interface.(kube.InterfaceResources); ok {
		return inner.Get(resources, related)
	}
	return nil, errors.New("the kube client does not get resources")
}

// BuildTable implements kube.InterfaceResources.
func (c *admittingKubeClient) BuildTable(reader io.Reader, validate bool) (kube.ResourceList, error) {
	if inner, ok := c.Interface.(kube.InterfaceResources); ok {
		return inner.BuildTable(reader, validate)
	}
	return c.Interface.Build(reader, validate)
}

// namespaceReadsGetter is the getter Helm's template engine reads the cluster through (lookup),
// keeping those reads to one namespace.
type namespaceReadsGetter struct {
	action.RESTClientGetter
	namespace string
}

// ToRESTConfig implements action.RESTClientGetter.
func (g *namespaceReadsGetter) ToRESTConfig() (*rest.Config, error) {
	cfg, err := g.RESTClientGetter.ToRESTConfig()
	if err != nil {
		return nil, err
	}
	cfg = rest.CopyConfig(cfg)
	cfg.Wrap(func(rt http.RoundTripper) http.RoundTripper {
		return &namespaceReads{rt: rt, namespace: g.namespace}
	})
	return cfg, nil
}

// namespaceReads refuses a read of anything outside one namespace: an object in another
// namespace, a cluster-scoped object, or a list across namespaces.
type namespaceReads struct {
	rt        http.RoundTripper
	namespace string
}

// RoundTrip implements http.RoundTripper.
func (t *namespaceReads) RoundTrip(req *http.Request) (*http.Response, error) {
	if (req.Method == http.MethodGet || req.Method == http.MethodHead) && !readWithin(req.URL.Path, t.namespace) {
		return nil, errors.Errorf("forbidden read: %s is outside the namespace of the Application (%s)", req.URL.Path, t.namespace)
	}
	return t.rt.RoundTrip(req)
}

// readWithin reports whether an API server path reads only inside namespace. Paths that name no
// resource (discovery, version, OpenAPI) read no object and are within any.
func readWithin(path, namespace string) bool {
	segments := strings.Split(strings.Trim(path, "/"), "/")
	var resource []string
	switch {
	case segments[0] == "api" && len(segments) > 2: // /api/v1/...
		resource = segments[2:]
	case segments[0] == "apis" && len(segments) > 3: // /apis/<group>/<version>/...
		resource = segments[3:]
	default:
		return true
	}
	// /namespaces/<namespace>/<resource>[/<name>]; /namespaces/<namespace> alone is the
	// cluster-scoped Namespace object.
	return len(resource) >= 3 && resource[0] == "namespaces" && resource[1] == namespace
}
