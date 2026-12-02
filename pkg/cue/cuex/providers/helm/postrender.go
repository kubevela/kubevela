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

// Helm post-renderer that injects KubeVela ownership labels and Helm release annotations on every rendered resource.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	stderrors "errors"
	"fmt"
	"io"

	"github.com/pkg/errors"
	"helm.sh/helm/v3/pkg/action"
	"helm.sh/helm/v3/pkg/release"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	kyaml "k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/klog/v2"
	"sigs.k8s.io/kustomize/api/krusty"
	"sigs.k8s.io/kustomize/kyaml/filesys"
	"sigs.k8s.io/yaml"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/oam"
)

// getActionConfig initializes a Helm action.Configuration with a real Kubernetes
// REST client for a render's cluster and user, and a secrets-based storage
// driver, so that releases persist in the cluster they are installed into.
func (p *Provider) getActionConfig(ctx context.Context, namespace string) (*action.Configuration, error) {
	getter, err := p.restClientGetter(ctx)
	if err != nil {
		return nil, err
	}
	actionConfig := &action.Configuration{}
	if err := actionConfig.Init(
		inReleaseNamespace(getter, namespace),
		namespace,
		"secret",
		klog.Infof,
	); err != nil {
		return nil, errors.Wrap(err, "failed to initialize helm action configuration")
	}
	return actionConfig, nil
}

// velaLabelPostRenderer implements postrender.PostRenderer.
// It injects KubeVela ownership labels and annotations into every resource
// before Helm deploys them, enabling KubeVela to adopt the resources.
// It also injects Helm ownership annotations (meta.helm.sh/release-name and
// meta.helm.sh/release-namespace) so that resources re-applied from
// KubeVela's ResourceTracker can be adopted by a subsequent helm install.
type velaLabelPostRenderer struct {
	context          *ContextParams
	releaseName      string
	releaseNamespace string
}

// Run implements postrender.PostRenderer. It parses each YAML document in the
// rendered manifests, injects KubeVela ownership labels/annotations, defaults
// the namespace for namespaced kinds that omitted it, and returns the modified
// manifests. The namespace defaulting runs even when the KubeVela ownership
// context is absent, since direct callers (tests, CLI tooling) can still
// supply a release namespace and benefit from the defaulting fix.
func (r *velaLabelPostRenderer) Run(renderedManifests *bytes.Buffer) (*bytes.Buffer, error) {
	if r.context == nil && r.releaseNamespace == "" && r.releaseName == "" {
		// Nothing to inject and no namespace to default — return unchanged.
		return renderedManifests, nil
	}

	out := &bytes.Buffer{}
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

		// Inject KubeVela ownership labels when context is available.
		if r.context != nil {
			labels := obj.GetLabels()
			if labels == nil {
				labels = make(map[string]string)
			}
			labels["app.oam.dev/name"] = r.context.AppName
			labels["app.oam.dev/namespace"] = r.context.AppNamespace
			labels["app.oam.dev/component"] = r.context.Name
			// Chart resources are applied by Helm, not the resource keeper, so they get the
			// owner.oam.dev/* labels every resource an Application owns carries here.
			for k, v := range applicationOwnerLabels(r.context) {
				labels[k] = v
			}
			obj.SetLabels(labels)
		}

		// Default metadata.namespace for namespaced rendered resources whose
		// template omitted it. Upstream charts (Bitnami, podinfo, ...)
		// typically rely on `helm install --namespace` for placement instead
		// of templating metadata.namespace. Helm's kube client places them in
		// the release namespace (see inReleaseNamespace), but the outputs
		// KubeVela's resource tracker re-applies carry only what is stamped
		// here. Cluster-scoped kinds (CRDs, ClusterRoles,
		// Namespaces, ...) are left as-is so the API server does not reject
		// them.
		if r.releaseNamespace != "" && obj.GetNamespace() == "" && !isClusterScopedGVK(obj.GroupVersionKind()) {
			obj.SetNamespace(r.releaseNamespace)
		}

		// Inject ownership annotations (both KubeVela and Helm). Helm ownership
		// annotations are stamped regardless of velaCtx so that resources
		// re-applied from KubeVela's ResourceTracker retain Helm adoption
		// metadata. Without these, a subsequent helm install would fail with:
		//   "cannot be imported into the current release: invalid ownership metadata"
		annotations := obj.GetAnnotations()
		if annotations == nil {
			annotations = make(map[string]string)
		}
		if r.context != nil {
			annotations["app.oam.dev/owner"] = "helm-provider"
		}
		if r.releaseName != "" {
			annotations["meta.helm.sh/release-name"] = r.releaseName
		}
		if r.releaseNamespace != "" {
			annotations["meta.helm.sh/release-namespace"] = r.releaseNamespace
		}
		obj.SetAnnotations(annotations)
		// Helm adopts an object only when it is labelled as managed by Helm, and refuses any other
		// value, so a chart's own value is replaced.
		if r.releaseName != "" {
			labels := obj.GetLabels()
			if labels == nil {
				labels = map[string]string{}
			}
			labels[helmManagedByLabel] = "Helm"
			obj.SetLabels(labels)
		}

		// Serialize back to YAML
		data, err := yaml.Marshal(obj.Object)
		if err != nil {
			return nil, errors.Wrap(err, "post-renderer: failed to marshal resource")
		}

		out.WriteString("---\n")
		out.Write(data)
	}

	return out, nil
}

// velaOwnerLabels returns KubeVela ownership labels suitable for embedding in Helm
// action Labels (which are written onto the Kubernetes release Secret). Returns nil
// when velaCtx is nil so callers can skip the label map safely.
func velaOwnerLabels(velaCtx *ContextParams) map[string]string {
	if velaCtx == nil {
		return nil
	}
	labels := map[string]string{
		"app.oam.dev/name":      velaCtx.AppName,
		"app.oam.dev/namespace": velaCtx.AppNamespace,
		"app.oam.dev/component": velaCtx.Name,
	}
	for k, v := range applicationOwnerLabels(velaCtx) {
		labels[k] = v
	}
	// Embed the publishVersion pin in the release labels so subsequent
	// reconciles can short-circuit when the App is at a stable pin and the
	// release was already installed at that pin.
	if velaCtx.PublishVersion != "" {
		labels["app.oam.dev/publishVersion"] = velaCtx.PublishVersion
	}
	return labels
}

// applicationOwnerLabels are the owner.oam.dev/* labels of the Application in velaCtx.
func applicationOwnerLabels(velaCtx *ContextParams) map[string]string {
	return map[string]string{
		oam.LabelOwnerKind:      v1beta1.ApplicationKind,
		oam.LabelOwnerName:      velaCtx.AppName,
		oam.LabelOwnerNamespace: velaCtx.AppNamespace,
	}
}

// helmPostRenderer is satisfied by any post-renderer in this package.
// It matches helm.sh/helm/v3/pkg/postrender.PostRenderer structurally so
// values can be assigned to action.Install.PostRenderer without importing
// the postrender package here.
type helmPostRenderer interface {
	Run(*bytes.Buffer) (*bytes.Buffer, error)
}

// kustomizePostRenderer applies user-supplied Kustomize patches to the
// Helm-rendered manifests via the Kustomize in-memory API.
type kustomizePostRenderer struct {
	params *KustomizeParams
}

// Run implements helmPostRenderer. It writes the rendered manifests to an
// in-memory filesystem, builds a kustomization.yaml from KustomizeParams,
// and runs krusty to produce the patched manifest bundle.
func (r *kustomizePostRenderer) Run(renderedManifests *bytes.Buffer) (*bytes.Buffer, error) {
	if renderedManifests.Len() == 0 {
		return renderedManifests, nil
	}

	fs := filesys.MakeFsInMemory()
	if err := fs.WriteFile("all.yaml", renderedManifests.Bytes()); err != nil {
		return nil, errors.Wrap(err, "kustomize post-renderer: failed to write manifests")
	}

	kustz := map[string]interface{}{
		"apiVersion": "kustomize.config.k8s.io/v1beta1",
		"kind":       "Kustomization",
		"resources":  []string{"all.yaml"},
	}

	// patchesStrategicMerge items from CUE arrive as map[string]interface{};
	// krusty expects them as YAML strings, so write each to its own file and
	// reference by filename.
	if len(r.params.PatchesStrategicMerge) > 0 {
		psmFiles := make([]string, 0, len(r.params.PatchesStrategicMerge))
		for i, p := range r.params.PatchesStrategicMerge {
			name := fmt.Sprintf("psm-%d.yaml", i)
			var data []byte
			if s, ok := p.(string); ok {
				data = []byte(s)
			} else {
				var err error
				data, err = yaml.Marshal(p)
				if err != nil {
					return nil, errors.Wrapf(err, "kustomize post-renderer: marshal patchesStrategicMerge[%d]", i)
				}
			}
			if err := fs.WriteFile(name, data); err != nil {
				return nil, errors.Wrapf(err, "kustomize post-renderer: write %s", name)
			}
			psmFiles = append(psmFiles, name)
		}
		kustz["patchesStrategicMerge"] = psmFiles
	}

	// patches and patchesJson6902 items are structured objects (patch/target fields)
	// that marshal correctly as inline YAML within kustomization.yaml.
	if len(r.params.Patches) > 0 {
		kustz["patches"] = r.params.Patches
	}
	if len(r.params.PatchesJson6902) > 0 {
		kustz["patchesJson6902"] = r.params.PatchesJson6902
	}
	if len(r.params.Images) > 0 {
		kustz["images"] = r.params.Images
	}
	if len(r.params.Replicas) > 0 {
		kustz["replicas"] = r.params.Replicas
	}

	kData, err := yaml.Marshal(kustz)
	if err != nil {
		return nil, errors.Wrap(err, "kustomize post-renderer: marshal kustomization.yaml")
	}
	if err := fs.WriteFile("kustomization.yaml", kData); err != nil {
		return nil, errors.Wrap(err, "kustomize post-renderer: write kustomization.yaml")
	}

	k := krusty.MakeKustomizer(krusty.MakeDefaultOptions())
	resMap, err := k.Run(fs, ".")
	if err != nil {
		return nil, errors.Wrap(err, "kustomize post-renderer: kustomize run failed")
	}
	output, err := resMap.AsYaml()
	if err != nil {
		return nil, errors.Wrap(err, "kustomize post-renderer: serialize resources")
	}
	return bytes.NewBuffer(output), nil
}

// compositePostRenderer chains multiple helmPostRenderer implementations in
// order, feeding each renderer's output as input to the next.
type compositePostRenderer struct {
	renderers []helmPostRenderer
}

// Run implements helmPostRenderer.
func (r *compositePostRenderer) Run(renderedManifests *bytes.Buffer) (*bytes.Buffer, error) {
	buf := renderedManifests
	for _, rdr := range r.renderers {
		var err error
		buf, err = rdr.Run(buf)
		if err != nil {
			return nil, err
		}
	}
	return buf, nil
}

// postRenderHashLabel records a digest of the post-render configuration on the
// Helm release Secret. Post-render settings never reach Helm's stored values, so
// without it the chart+values dedup check would skip the upgrade when only the
// post-render changes.
const postRenderHashLabel = "app.oam.dev/postRenderHash"

// helmLabelDelete is Helm's sentinel for removing a release label on upgrade.
// action.Upgrade merges the supplied labels over the previous release's, so an
// omitted key is carried forward; only this value deletes it. action.Install
// stores labels verbatim, so the sentinel must stay off the install path.
const helmLabelDelete = "null"

// activeKustomize returns the kustomize settings when they would change the
// rendered output, or nil. newPostRenderer and postRenderFingerprint both use
// it, so the renderer and the change detection always agree.
func activeKustomize(postRender *PostRenderParams) *KustomizeParams {
	if postRender == nil || postRender.Kustomize == nil {
		return nil
	}
	k := postRender.Kustomize
	if len(k.Patches) == 0 && len(k.PatchesJson6902) == 0 && len(k.PatchesStrategicMerge) == 0 &&
		len(k.Images) == 0 && len(k.Replicas) == 0 {
		return nil
	}
	return k
}

// postRenderFingerprint digests the active post-render configuration. It is
// 16 hex characters, like the other KubeVela hash labels, so it fits in a label
// value. It returns "" when nothing is post-rendered, so releases without a
// post-render keep matching the absent label.
func postRenderFingerprint(postRender *PostRenderParams) string {
	kustomize := activeKustomize(postRender)
	if kustomize == nil {
		return ""
	}
	data, err := json.Marshal(kustomize)
	if err != nil {
		// Never compare equal to "unset", so the upgrade goes ahead.
		klog.Warningf("Helm provider: failed to fingerprint post-render config, forcing upgrade: %v", err)
		return "unfingerprintable"
	}
	h := sha256.Sum256(data)
	return hex.EncodeToString(h[:8])
}

// newPostRenderer constructs the appropriate post-renderer for the given options.
// With active kustomize settings it returns a compositePostRenderer that defaults
// the release namespace, runs the kustomize patches, and then injects the
// KubeVela ownership labels, so user patches can never override them.
// Otherwise only the velaLabelPostRenderer is returned.
func newPostRenderer(postRender *PostRenderParams, velaCtx *ContextParams, releaseName, releaseNamespace string) helmPostRenderer {
	velaRenderer := &velaLabelPostRenderer{
		context:          velaCtx,
		releaseName:      releaseName,
		releaseNamespace: releaseNamespace,
	}
	if kustomize := activeKustomize(postRender); kustomize != nil {
		return &compositePostRenderer{
			renderers: []helmPostRenderer{
				// Default the release namespace first, so a patch target that names
				// the namespace also matches resources whose template omits it.
				&velaLabelPostRenderer{releaseNamespace: releaseNamespace},
				&kustomizePostRenderer{params: kustomize},
				velaRenderer,
			},
		}
	}
	return velaRenderer
}

// isOwnedByVela checks whether a Helm release was installed/managed by THIS
// KubeVela Application + component triple by comparing the release Secret's
// stored ownership labels against the current render context. Matching only
// on a non-empty app.oam.dev/name would let one Application's release pass
// as already owned when another Application's component happens to target
// the same release name in the same namespace; that path skips adoption and
// can corrupt cross-tenant ownership tracking. An external release (vanilla
// `helm install` on the CLI) carries no ownership labels at all and falls
// through to the adoption code path.
func isOwnedByVela(rel *release.Release, velaCtx *ContextParams) bool {
	if rel == nil || velaCtx == nil {
		return false
	}
	if rel.Labels == nil {
		return false
	}
	return rel.Labels["app.oam.dev/name"] == velaCtx.AppName &&
		rel.Labels["app.oam.dev/namespace"] == velaCtx.AppNamespace &&
		rel.Labels["app.oam.dev/component"] == velaCtx.Name
}
