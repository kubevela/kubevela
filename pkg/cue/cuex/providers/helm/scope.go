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

import (
	"bytes"
	"context"
	stderrors "errors"
	"fmt"
	"io"

	"github.com/kubevela/pkg/util/singleton"
	"github.com/pkg/errors"
	"helm.sh/helm/v3/pkg/postrender"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	kyaml "k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/utils/ptr"

	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/oam/renderscope"
)

// Helm installs a chart itself, through the Helm SDK, while the template
// renders, so the checks the controller applies when it dispatches objects
// never see what a release writes. release_admission.go applies the
// admission flags to a release; this file applies the tenant rule: a release
// rendered by a definition installed outside the system definition namespace
// goes to the Application's namespace or one whose write grant lists it,
// creates no namespace, and contains no cluster-scoped object, no object in
// another namespace and none of the built-in write exclusions
// (renderscope.CheckWrite). The rendered chart is checked in the
// post-renderer, before Helm applies anything.

// releaseGroupKind names a release in messages and grant except lists.
var releaseGroupKind = schema.GroupKind{Group: "helm.sh", Kind: "Release"}

// scopedAppNamespace returns the Application namespace the render records,
// refusing a template whose context names another one: the context decides
// whose credentials and values are read and whose user the release installs
// as.
func scopedAppNamespace(ctx context.Context, velaCtx *ContextParams) (string, bool, error) {
	s, ok := renderscope.From(ctx)
	if !ok || s.AppNamespace == "" {
		return "", false, nil
	}
	if velaCtx != nil && velaCtx.AppNamespace != "" && velaCtx.AppNamespace != s.AppNamespace {
		return "", true, errors.Errorf("the helm render's context names Application namespace %q, but it renders for an Application in %q",
			velaCtx.AppNamespace, s.AppNamespace)
	}
	return s.AppNamespace, true, nil
}

// scopedRenderNamespace is the Application namespace a render acts for: the
// one the render scope records, else fallback.
func scopedRenderNamespace(ctx context.Context, velaCtx *ContextParams, fallback string) (string, error) {
	ns, scoped, err := scopedAppNamespace(ctx, velaCtx)
	if err != nil || !scoped {
		return fallback, err
	}
	return ns, nil
}

// tenantRender reports whether ctx records a render by a tenant-tier
// definition. A call with no render scope renders no definition (a test, a
// tool) and is not confined by tier.
func tenantRender(ctx context.Context) bool {
	s, ok := renderscope.From(ctx)
	return ok && s.Tier != renderscope.TierPlatform
}

// checkReleaseScope decides where the release itself may go, before anything
// is fetched or installed, and turns off namespace creation for a tenant-tier
// release that did not ask for it.
func checkReleaseScope(ctx context.Context, releaseName, releaseNamespace string, options **RenderOptionsParams) error {
	if !tenantRender(ctx) {
		return nil
	}
	if err := renderscope.CheckWrite(ctx, renderscope.Target{
		Cluster: clusterFrom(ctx), Namespace: releaseNamespace, Name: releaseName, GroupKind: releaseGroupKind, Namespaced: true,
	}); err != nil {
		return err
	}
	createNamespace := func() error {
		return renderscope.LegacyCrossNamespaceWrites.Check(ctx, nil, nil, renderscope.FlagCrossNamespaceWrites,
			fmt.Sprintf("helm release %s/%s may not create its namespace: a definition installed outside %s cannot create namespaces",
				releaseNamespace, releaseName, oam.SystemDefinitionNamespace))
	}
	if renderscope.LegacyCrossNamespaceWrites.Allows() {
		// The old behaviour: the release creates its namespace unless told not
		// to. That use is still reported (audit logs it, on is silent).
		if opts := *options; opts == nil || opts.CreateNamespace == nil || *opts.CreateNamespace {
			return createNamespace()
		}
		return nil
	}
	if *options == nil {
		*options = &RenderOptionsParams{}
	}
	switch opts := *options; {
	case opts.CreateNamespace == nil:
		// The install default is to create the namespace; a Namespace is
		// cluster-scoped, so a tenant-tier release never creates one.
		opts.CreateNamespace = ptr.To(false)
	case *opts.CreateNamespace:
		return createNamespace()
	}
	return nil
}

// withScopeCheck runs next and then checks what it produced: the last step of
// the post-render chain, so it sees exactly what Helm will apply.
func withScopeCheck(ctx context.Context, next postrender.PostRenderer, releaseNamespace string) postrender.PostRenderer {
	return &compositePostRenderer{renderers: []postrender.PostRenderer{next,
		&scopePostRenderer{ctx: ctx, releaseNamespace: releaseNamespace}}}
}

// scopePostRenderer checks every object of the rendered chart and passes the
// manifests through unchanged.
type scopePostRenderer struct {
	ctx              context.Context
	releaseNamespace string
}

// Run implements helmPostRenderer.
func (r *scopePostRenderer) Run(renderedManifests *bytes.Buffer) (*bytes.Buffer, error) {
	if !tenantRender(r.ctx) {
		return renderedManifests, nil
	}
	cli := singleton.KubeClient.Get()
	decoder := kyaml.NewYAMLOrJSONDecoder(bytes.NewReader(renderedManifests.Bytes()), 4096)
	for {
		obj := &unstructured.Unstructured{}
		if err := decoder.Decode(obj); err != nil {
			if stderrors.Is(err, io.EOF) {
				break
			}
			return nil, errors.Wrap(err, "post-renderer: failed to decode manifest")
		}
		if len(obj.Object) == 0 {
			continue
		}
		// Helm's Build creates a List's items one by one, so each item is checked.
		items, err := listItems(obj)
		if err != nil {
			return nil, err
		}
		for _, item := range items {
			t := renderscope.TargetOf(cli, clusterFrom(r.ctx), item)
			if t.Namespaced && t.Namespace == "" {
				t.Namespace = r.releaseNamespace // as Helm installs it
			}
			if cluster := item.GetLabels()[oam.LabelAppCluster]; cluster != "" {
				if err := renderscope.LegacyCrossNamespaceWrites.Check(r.ctx, nil, nil, renderscope.FlagCrossNamespaceWrites,
					fmt.Sprintf("%s %s in the helm chart may not carry %s", item.GetKind(), item.GetName(), oam.LabelAppCluster)); err != nil {
					return nil, err
				}
			}
			if err := renderscope.CheckWrite(r.ctx, t); err != nil {
				return nil, errors.WithMessage(err, "helm chart")
			}
		}
	}
	return renderedManifests, nil
}

// compositePostRenderer runs renderers in order, each on the previous one's
// output.
type compositePostRenderer struct {
	renderers []postrender.PostRenderer
}

// Run implements postrender.PostRenderer.
func (r *compositePostRenderer) Run(renderedManifests *bytes.Buffer) (*bytes.Buffer, error) {
	buf := renderedManifests
	for _, rdr := range r.renderers {
		var err error
		if buf, err = rdr.Run(buf); err != nil {
			return nil, err
		}
	}
	return buf, nil
}

// checkRelease applies the admission flags (release_admission.go) and the
// tenant rule to where a release goes.
func checkRelease(ctx context.Context, releaseName, releaseNamespace, appNamespace string, options **RenderOptionsParams) error {
	if err := checkReleaseNamespace(ctx, releaseName, releaseNamespace, appNamespace); err != nil {
		return err
	}
	return checkReleaseScope(ctx, releaseName, releaseNamespace, options)
}
