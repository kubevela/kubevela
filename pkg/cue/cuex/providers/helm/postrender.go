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
	stderrors "errors"
	"io"
	"strings"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/cuecontext"
	cueparser "cuelang.org/go/cue/parser"
	"github.com/kubevela/workflow/pkg/cue/model/sets"
	"github.com/pkg/errors"
	"helm.sh/helm/v3/pkg/action"
	"helm.sh/helm/v3/pkg/release"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/json"
	kyaml "k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/klog/v2"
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

// postRenderHashLabel records a digest of the post-render configuration on the
// Helm release Secret.
const postRenderHashLabel = "app.oam.dev/postRenderHash"

// postRenderFingerprintUnavailable stands in for a digest that could not be
// computed. It must never be "", which means "no post-rendering configured", and
// it has to be a valid label value just like a real digest.
const postRenderFingerprintUnavailable = "unfingerprintable"

// helmLabelDelete is Helm's sentinel for removing a release label on upgrade.
// action.Upgrade merges the supplied labels over the previous release's, so an
// omitted key is carried forward rather than dropped; only this value deletes.
// action.Install stores labels verbatim and does not honor it, which is why it
// must never appear on the install path.
const helmLabelDelete = "null"

// effectivePostRender returns the post-render configuration that will actually
// change the rendered output, or nil when post-rendering would be a no-op.
//
// newPostRenderer and postRenderFingerprint both go through this, so the
// renderer and the change detection can never disagree about what is active.
// Fingerprinting configuration that no renderer acts on would bump the release
// fingerprint and force an upgrade that produces byte-identical manifests,
// which is the spurious revision bump the dedup check exists to prevent.
func effectivePostRender(postRender *PostRenderParams) *PostRenderParams {
	if postRender == nil || postRender.CUE == nil || strings.TrimSpace(postRender.CUE.Template) == "" {
		return nil
	}
	if !templateCanPatch(postRender.CUE.Template) {
		// Non-blank is not the same as doing something. A template that is all
		// comments, or that declares anything other than patch, leaves every
		// resource untouched in patchResource, so fingerprinting it would force
		// an upgrade that renders byte-identical manifests.
		return nil
	}
	// Only the CUE flavor is wired into newPostRenderer. Kustomize and Exec are
	// declared in the params but reach no renderer, so including them here would
	// fingerprint settings that cannot affect the output. Extend this alongside
	// newPostRenderer when another flavor is implemented.
	return &PostRenderParams{CUE: postRender.CUE}
}

// templateCanPatch reports whether a post-render template could ever produce a
// patch, which is the only thing that makes it do any work: patchResource
// returns the resource untouched when the template has no patch field.
//
// Decided on the syntax, not on an evaluation, because whether a patch is
// actually produced depends on the resource. A patch guarded by
// `if context.resource.kind == "Deployment"` counts as active even for a chart
// that renders no Deployment: the alternative is calling it a no-op and then
// silently skipping the upgrade for a chart that does render one.
//
// A template that does not parse counts as active. The renderer will reject it
// at run time, and the upgrade has to go ahead for that error to surface rather
// than being deduped away.
func templateCanPatch(template string) bool {
	f, err := cueparser.ParseFile("-", template, cueparser.ParseComments)
	if err != nil || f == nil {
		return true
	}
	return declaresPatch(f.Decls)
}

// declaresPatch looks for a patch field among declarations that sit at the
// template's top level, descending into `if`/`for` bodies and embeddings since
// a field inside one is still a top-level field once evaluated.
func declaresPatch(decls []ast.Decl) bool {
	for _, decl := range decls {
		switch d := decl.(type) {
		case *ast.Field:
			if patchLabel(d.Label) {
				return true
			}
		case *ast.Comprehension:
			if st, ok := d.Value.(*ast.StructLit); ok && declaresPatch(st.Elts) {
				return true
			}
		case *ast.EmbedDecl:
			if st, ok := d.Expr.(*ast.StructLit); ok && declaresPatch(st.Elts) {
				return true
			}
		}
	}
	return false
}

func patchLabel(label ast.Label) bool {
	switch v := label.(type) {
	case *ast.Ident:
		return v.Name == cuePatchFieldName
	case *ast.BasicLit:
		return strings.Trim(v.Value, `"`) == cuePatchFieldName
	}
	return false
}

// postRenderFingerprint digests the post-render configuration so a change to it
// can be detected on a later reconcile.
//
// The release dedup check in installOrUpgradeChart compares the desired chart
// and values against those recorded on the live release, but post-render
// configuration is not part of either: it never reaches Helm's stored values.
// Editing only a post-render template would therefore leave both sides of that
// comparison identical and the upgrade would be skipped, leaving the previously
// rendered manifests in place. Stamping this digest onto the release lets the
// dedup check see the change, in the same way the publishVersion pin is carried.
//
// Returns "" when post-rendering is a no-op, so releases that use none keep
// matching the absent label on releases installed before this existed.
//
// Every non-empty return lands in postRenderHashLabel, so it has to satisfy
// validation.IsValidLabelValue: at most 63 characters, alphanumeric at both
// ends. Anything wider and the API server rejects the release Secret outright.
func postRenderFingerprint(postRender *PostRenderParams) string {
	effective := effectivePostRender(postRender)
	if effective == nil {
		return ""
	}
	data, err := json.Marshal(effective)
	if err != nil {
		// A params struct that will not marshal cannot be fingerprinted; return
		// a sentinel rather than "" so it never compares equal to "unset" and
		// the upgrade goes ahead instead of being wrongly skipped.
		klog.Warningf("Helm provider: failed to fingerprint post-render config, forcing upgrade: %v", err)
		return postRenderFingerprintUnavailable
	}
	h := sha256.Sum256(data)
	// Truncated to 8 bytes because the digest is stored as a label value, and
	// those cap at 63 characters: the full hex digest is 64, so the release
	// Secret was rejected on every install that used post-rendering. 64 bits is
	// ample for spotting a configuration change, and 16 hex characters is the
	// width oam.dev/render-hash already uses.
	return hex.EncodeToString(h[:8])
}

// helmPostRenderer is satisfied by any post-renderer in this package. It matches
// helm.sh/helm/v3/pkg/postrender.PostRenderer structurally, so values can be
// assigned to action.Install.PostRenderer without importing that package here.
type helmPostRenderer interface {
	Run(*bytes.Buffer) (*bytes.Buffer, error)
}

// cuePatchFieldName is the field a post-render template must produce. It mirrors
// the trait authoring model, where a trait patches its workload via `patch: {...}`.
const cuePatchFieldName = "patch"

// cuePostRenderer applies a user-supplied CUE template to every rendered
// resource. The template is evaluated once per resource with that resource bound
// to context.resource, and its patch field is merged back into the resource.
//
// The context.Context is carried on the struct because helm's PostRenderer
// interface has no ctx parameter, and CUE evaluation needs one to stay
// cancellable alongside the surrounding install/upgrade.
type cuePostRenderer struct {
	ctx     context.Context
	params  *CUEParams
	velaCtx *ContextParams
}

// Run implements helmPostRenderer. Resources whose template produces no patch
// field pass through untouched, which is how a template scopes itself to a
// subset of kinds (a bare `if context.resource.kind == "Deployment"` guard
// leaves patch undefined for everything else).
func (r *cuePostRenderer) Run(renderedManifests *bytes.Buffer) (*bytes.Buffer, error) {
	if r.params == nil || strings.TrimSpace(r.params.Template) == "" || renderedManifests.Len() == 0 {
		return renderedManifests, nil
	}

	// Checked before compiling, not just per resource below: compilation is the
	// most expensive single step here, and a webhook request that has already
	// been cancelled should not pay for it.
	if err := r.ctx.Err(); err != nil {
		return nil, errors.Wrap(err, "cue post-renderer: cancelled")
	}

	// A post-render template is evaluated as plain CUE rather than through a
	// cuex compiler. It is a pure data transform over an already-rendered
	// resource, so it needs no vela provider packages, and reaching for one
	// would both re-enter the helm provider that is mid-render and drag in the
	// kube client singleton, which hard-exits the process when no kubeconfig is
	// present. The full CUE standard library (strings, list, regexp, ...)
	// remains available.
	//
	// The template is parsed and compiled once for the whole bundle, then bound
	// to each resource in turn below. Charts routinely render dozens of
	// resources, and compiling per resource made this scale linearly in parse
	// work for a template that never changes between them. `context` is declared
	// as a hole here so the template's references to it resolve at compile time;
	// each resource fills it with a concrete value.
	cctx := cuecontext.New()
	tmpl := cctx.CompileString(strings.Join([]string{r.params.Template, "context: _"}, "\n"))
	if err := tmpl.Err(); err != nil {
		return nil, errors.Wrap(err, "cue post-renderer: invalid template")
	}

	out := &bytes.Buffer{}
	decoder := kyaml.NewYAMLOrJSONDecoder(bytes.NewReader(renderedManifests.Bytes()), 4096)

	for {
		obj := &unstructured.Unstructured{}
		if err := decoder.Decode(obj); err != nil {
			if stderrors.Is(err, io.EOF) {
				break
			}
			return nil, errors.Wrap(err, "cue post-renderer: failed to decode manifest")
		}
		if len(obj.Object) == 0 {
			continue
		}

		patched, err := r.patchResource(cctx, tmpl, obj.Object)
		if err != nil {
			return nil, err
		}

		data, err := yaml.Marshal(patched)
		if err != nil {
			return nil, errors.Wrapf(err, "cue post-renderer: failed to marshal %s/%s", obj.GetKind(), obj.GetName())
		}
		out.WriteString("---\n")
		out.Write(data)
	}

	return out, nil
}

// patchResource evaluates the user template against a single resource and
// returns the merged result, or the resource unchanged when the template
// produces no patch for it.
func (r *cuePostRenderer) patchResource(cctx *cue.Context, tmpl cue.Value, resource map[string]interface{}) (map[string]interface{}, error) {
	kind, _ := resource["kind"].(string)

	if err := r.ctx.Err(); err != nil {
		return nil, errors.Wrap(err, "cue post-renderer: cancelled")
	}

	val := tmpl.FillPath(cue.ParsePath("context"), r.templateContext(resource))
	if err := val.Err(); err != nil {
		return nil, errors.Wrapf(err, "cue post-renderer: invalid template for %s", kind)
	}

	patcher := val.LookupPath(cue.ParsePath(cuePatchFieldName))
	if !patcher.Exists() {
		return resource, nil
	}
	if err := patcher.Err(); err != nil {
		return nil, errors.Wrapf(err, "cue post-renderer: invalid patch for %s", kind)
	}

	base := cctx.Encode(resource)
	if err := base.Err(); err != nil {
		return nil, errors.Wrapf(err, "cue post-renderer: failed to encode %s", kind)
	}

	merged, err := sets.StrategyUnify(base, patcher, sets.CreateUnifyOptionsForPatcher(patcher)...)
	if err != nil {
		return nil, errors.Wrapf(err, "cue post-renderer: failed to merge patch into %s", kind)
	}

	data, err := merged.MarshalJSON()
	if err != nil {
		return nil, errors.Wrapf(err, "cue post-renderer: patched %s is incomplete", kind)
	}
	// Decode with the apimachinery decoder rather than encoding/json: it keeps
	// integral values as int64 instead of widening them to float64, so fields
	// like spec.replicas survive the round-trip as integers.
	patched := map[string]interface{}{}
	if err := json.Unmarshal(data, &patched); err != nil {
		return nil, errors.Wrapf(err, "cue post-renderer: failed to decode patched %s", kind)
	}
	return patched, nil
}

// templateContext builds the `context` struct visible to the user template. It
// carries the resource under evaluation plus the KubeVela identifiers already
// available elsewhere in definition templates, so a post-render template can
// stamp application-derived values without threading them through values.
func (r *cuePostRenderer) templateContext(resource map[string]interface{}) map[string]interface{} {
	ctxData := map[string]interface{}{"resource": resource}
	if r.velaCtx != nil {
		ctxData["appName"] = r.velaCtx.AppName
		ctxData["appNamespace"] = r.velaCtx.AppNamespace
		ctxData["name"] = r.velaCtx.Name
		ctxData["namespace"] = r.velaCtx.Namespace
	}
	return ctxData
}

// compositePostRenderer chains post-renderers in order, feeding each renderer's
// output as the next one's input.
type compositePostRenderer struct {
	renderers []helmPostRenderer
}

// Run implements helmPostRenderer.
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

// newPostRenderer builds the post-render chain for a release. User-supplied
// transformations run first and velaLabelPostRenderer runs last, so ownership
// labels and Helm adoption annotations are stamped on the final resource set and
// cannot be patched away by a user template. When no post-rendering is
// configured the bare vela renderer is returned unchanged.
func newPostRenderer(ctx context.Context, postRender *PostRenderParams, velaCtx *ContextParams, releaseName, releaseNamespace string) helmPostRenderer {
	velaRenderer := &velaLabelPostRenderer{
		context:          velaCtx,
		releaseName:      releaseName,
		releaseNamespace: releaseNamespace,
	}
	effective := effectivePostRender(postRender)
	if effective == nil {
		return velaRenderer
	}
	return &compositePostRenderer{
		renderers: []helmPostRenderer{
			&cuePostRenderer{ctx: ctx, params: effective.CUE, velaCtx: velaCtx},
			velaRenderer,
		},
	}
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
