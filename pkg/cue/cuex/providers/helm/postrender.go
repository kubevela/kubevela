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
	"fmt"
	"io"
	"strings"
	"time"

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
	"sigs.k8s.io/kustomize/api/krusty"
	"sigs.k8s.io/kustomize/api/resmap"
	"sigs.k8s.io/kustomize/kyaml/filesys"
	"sigs.k8s.io/yaml"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/cue/nesting"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/utils/subproc"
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
	// ctx bounds the kustomize run, as cuePostRenderer's does its evaluation.
	ctx    context.Context
	params *KustomizeParams
}

// runKustomize runs krusty over the kustomization in fs. A variable so a test
// can stand in a run that does not finish.
var runKustomize = func(fs filesys.FileSystem) (resmap.ResMap, error) {
	return krusty.MakeKustomizer(krusty.MakeDefaultOptions()).Run(fs, ".")
}

// kustomizeSlots bounds how many kustomize runs go on at once, for the same
// reason as cueEvalSlots: a run given up on cannot be stopped.
var kustomizeSlots = make(chan struct{}, 4)

// Run implements helmPostRenderer. It writes the rendered manifests to an
// in-memory filesystem, builds a kustomization.yaml from KustomizeParams,
// and runs krusty to produce the patched manifest bundle.
func (r *kustomizePostRenderer) Run(renderedManifests *bytes.Buffer) (*bytes.Buffer, error) {
	if renderedManifests.Len() == 0 {
		return renderedManifests, nil
	}
	if err := checkPatchEntries("patches", r.params.Patches); err != nil {
		return nil, err
	}
	if err := checkPatchEntries("patchesJson6902", r.params.PatchesJson6902); err != nil {
		return nil, err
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

	// The patches are inline (checkPatchEntries), so the run reads nothing but
	// fs; it is bounded like a CUE post-render step all the same.
	ctx := r.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	output, err := boundedStep(ctx, kustomizeStep, kustomizeSlots, "the manifests", func() ([]byte, error) {
		resMap, err := runKustomize(fs)
		if err != nil {
			return nil, errors.Wrap(err, "kustomize post-renderer: kustomize run failed")
		}
		output, err := resMap.AsYaml()
		if err != nil {
			return nil, errors.Wrap(err, "kustomize post-renderer: serialize resources")
		}
		return output, nil
	})
	if err != nil {
		return nil, err
	}
	return bytes.NewBuffer(output), nil
}

// patchEntryFields are the fields a patches or patchesJson6902 entry may set. Kustomize
// also reads a patch from a path, and loads a path that is an http(s) URL, so any other
// field could make vela-core fetch an address the Application's author chose.
var patchEntryFields = map[string]bool{"patch": true, "target": true, "options": true}

// checkPatchEntries refuses entries that are not an inline patch. It runs in the
// provider rather than the definition, so custom definitions calling vela/helm are
// covered too.
func checkPatchEntries(field string, entries []interface{}) error {
	for i, entry := range entries {
		m, ok := entry.(map[string]interface{})
		if !ok {
			return errors.Errorf("kustomize post-renderer: %s[%d]: must be an object with an inline patch", field, i)
		}
		for key := range m {
			if !patchEntryFields[key] {
				return errors.Errorf("kustomize post-renderer: %s[%d]: %q is not allowed, only patch, target and options", field, i, key)
			}
		}
		if patch, _ := m["patch"].(string); strings.TrimSpace(patch) == "" {
			return errors.Errorf("kustomize post-renderer: %s[%d]: %q must be a non-empty string", field, i, "patch")
		}
	}
	return nil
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
	// inChild is set in the isolated evaluator's child, whose budget bounds
	// the evaluation, so it runs its steps directly.
	inChild bool
}

// Run implements helmPostRenderer. Resources whose template produces no patch
// field pass through untouched, which is how a template scopes itself to a
// subset of kinds (a bare `if context.resource.kind == "Deployment"` guard
// leaves patch undefined for everything else).
func (r *cuePostRenderer) Run(renderedManifests *bytes.Buffer) (*bytes.Buffer, error) {
	if r.params == nil || strings.TrimSpace(r.params.Template) == "" || renderedManifests.Len() == 0 {
		return renderedManifests, nil
	}
	return r.evaluate(renderedManifests)
}

// cueEvalTimeout bounds each step of a post-render: compiling the template, and
// applying it to each resource. Bounding each step rather than the whole release
// keeps a large chart with a valid template from running out of time. The template
// comes from whoever writes the Application and runs in the controller and in
// admission, so a template that never finishes must not hold either.
var cueEvalTimeout = 5 * time.Second

// cueEvalSlots bounds how many steps evaluate at once. CUE cannot be stopped partway
// through an evaluation, so one past its deadline runs on until it finishes. The slot
// it holds until then keeps a template that never finishes from starting another
// evaluation on every retry. With the isolated evaluator on (evaluateIsolated), a
// template is evaluated in-process only once a child has finished it within its
// budget, so the slots and the deadline are a backstop there; without it they are
// the bound.
var cueEvalSlots = make(chan struct{}, 4)

type cueEvalResult[T any] struct {
	out T
	err error
}

// stepKind names a post-render step in its errors.
type stepKind struct {
	renderer string // the error prefix
	slot     string // what the slot is for
	subject  string // what runs in the step
	others   string // what else may be holding the slots
}

var (
	cueStep       = stepKind{renderer: "cue post-renderer", slot: "CUE post-render", subject: "the template", others: "templates"}
	kustomizeStep = stepKind{renderer: "kustomize post-renderer", slot: "kustomize post-render", subject: "the kustomization", others: "kustomizations"}
)

// boundedStep runs eval in one of slots within cueEvalTimeout of render, the
// render's own context, and gives up on it when that ends. what names the step
// in the error.
func boundedStep[T any](render context.Context, kind stepKind, slots chan struct{}, what string, eval func() (T, error)) (T, error) {
	var zero T
	ctx, cancel := context.WithTimeout(render, cueEvalTimeout)
	defer cancel()
	select {
	case slots <- struct{}{}:
	case <-ctx.Done():
		return zero, stopped(render, kind, fmt.Sprintf("no %s slot was free within %s for %s, other %s are still running", kind.slot, cueEvalTimeout, what, kind.others))
	}
	done := make(chan cueEvalResult[T], 1)
	go func() {
		defer func() {
			if p := recover(); p != nil {
				done <- cueEvalResult[T]{err: errors.Errorf("%s: evaluation panicked: %v", kind.renderer, p)}
			}
			<-slots
		}()
		out, err := eval()
		done <- cueEvalResult[T]{out: out, err: err}
	}()
	select {
	case res := <-done:
		return res.out, res.err
	case <-ctx.Done():
		return zero, stopped(render, kind, fmt.Sprintf("%s did not finish within %s for %s", kind.subject, cueEvalTimeout, what))
	}
}

// bounded runs one step of the post-render within cueEvalTimeout, or directly
// in the isolated evaluator's child.
func bounded[T any](r *cuePostRenderer, what string, eval func() (T, error)) (T, error) {
	if r.inChild {
		return eval()
	}
	return boundedStep(r.ctx, cueStep, cueEvalSlots, what, eval)
}

// stopped is the error for a step given up on: cancelled when the render itself
// was, and otherwise the reason it ran out of time.
func stopped(render context.Context, kind stepKind, reason string) error {
	if err := render.Err(); err != nil {
		return errors.Wrap(err, kind.renderer+": cancelled")
	}
	return errors.New(kind.renderer + ": " + reason)
}

// maxPostRenderTemplateBytes bounds a post-render template. Templates are a
// few lines; the bound keeps the nesting check and the parse of one that is
// not cheap.
const maxPostRenderTemplateBytes = 128 << 10

// checkPostRenderTemplate refuses a template before anything parses it: one
// over maxPostRenderTemplateBytes, or nested deeper than nesting.MaxDepth,
// since CUE's parser recurses once per level and a deep enough template would
// overflow the stack, which no recover catches.
func checkPostRenderTemplate(template string) error {
	if len(template) > maxPostRenderTemplateBytes {
		return fmt.Errorf("the template is %d bytes, more than the %d a post-render template may have", len(template), maxPostRenderTemplateBytes)
	}
	return nesting.Check(template, nesting.MaxDepth)
}

// opCUEPostRender evaluates a post-render in the isolated evaluator's child.
const opCUEPostRender = "helm/cue-post-render"

// isolatedPostRender is what the child needs to evaluate a post-render: the
// template, the manifests and the context fields the template can read.
type isolatedPostRender struct {
	Template  string         `json:"template"`
	Manifests []byte         `json:"manifests"`
	Context   *ContextParams `json:"context,omitempty"`
}

func init() {
	// The template is written by whoever writes the Application, so it takes
	// turns with Application admission renders, not with definitions. The
	// evaluation is plain CUE over its payload (no providers, no cluster, no
	// clock), so a success is remembered and a dry-run repeated on the same
	// chart, values and template spawns no child. The child sends back the
	// post-rendered manifests, so a first evaluation is done once, not again
	// in-process.
	subproc.RegisterOutput(opCUEPostRender, subproc.Options{Slot: subproc.ApplicationSlot, Deterministic: true}, func(raw []byte) ([]byte, error) {
		var p isolatedPostRender
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, fmt.Errorf("malformed payload: %w", err)
		}
		r := &cuePostRenderer{ctx: context.Background(), params: &CUEParams{Template: p.Template}, velaCtx: p.Context, inChild: true}
		out, err := r.evaluate(bytes.NewBuffer(p.Manifests))
		if err != nil {
			return nil, err
		}
		return out.Bytes(), nil
	})
}

// evaluateIsolated evaluates the post-render in a child under the admission
// evaluator's budget (subproc.DefaultLimits) when this process has one
// (subproc.Enabled). A child past its budget is killed, and the error says
// so. A child that succeeds sends back the post-rendered manifests, which are
// returned: the same evaluation of the same template, manifests and context
// fields in-process would give exactly them. With no manifests back (a child
// that failed with an error, which the caller repeats in-process so the error
// is exactly the in-process one; a success remembered from before, which
// spawns nothing; or an output too large to send), it returns nil and the
// caller evaluates in-process, which the child has shown fits.
func (r *cuePostRenderer) evaluateIsolated(renderedManifests *bytes.Buffer) (*bytes.Buffer, error) {
	if r.inChild || !subproc.Enabled() {
		return nil, nil
	}
	p := isolatedPostRender{Template: r.params.Template, Manifests: renderedManifests.Bytes()}
	if c := r.velaCtx; c != nil {
		// Only what templateContext reads, so nothing else changes the payload.
		p.Context = &ContextParams{AppName: c.AppName, AppNamespace: c.AppNamespace, Name: c.Name, Namespace: c.Namespace}
	}
	payload, err := json.Marshal(p)
	if err != nil {
		return nil, errors.Wrap(err, "cue post-renderer: cannot encode the post-render for isolated evaluation")
	}
	out, err := subproc.RunOutput(r.ctx, opCUEPostRender, payload, subproc.DefaultLimits())
	var opErr *subproc.OpError
	var budget *subproc.ErrBudgetExceeded
	switch {
	case err == nil && out != nil:
		return bytes.NewBuffer(out), nil
	case err == nil || stderrors.As(err, &opErr):
		return nil, nil
	case stderrors.As(err, &budget) && budget.Kind == subproc.KindMemory:
		return nil, errors.Errorf("cue post-renderer: the template used more than %dMiB in the isolated evaluator and was stopped", budget.Limits.Memory>>20)
	case stderrors.As(err, &budget):
		return nil, errors.Errorf("cue post-renderer: the template did not finish within %s in the isolated evaluator and was stopped", budget.Limits.Timeout)
	case r.ctx.Err() != nil:
		return nil, errors.Wrap(r.ctx.Err(), "cue post-renderer: cancelled")
	default:
		return nil, errors.Wrap(err, "cue post-renderer")
	}
}

// evaluate applies the template to every resource in renderedManifests.
func (r *cuePostRenderer) evaluate(renderedManifests *bytes.Buffer) (*bytes.Buffer, error) {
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
	//
	// Only syntax is checked here. A guard at the top level of the template
	// (`if context.resource.kind == ...`) cannot be evaluated until a resource
	// fills context, so evaluation errors are reported per resource instead.
	if err := checkPostRenderTemplate(r.params.Template); err != nil {
		return nil, errors.Wrap(err, "cue post-renderer: invalid template")
	}
	// Evaluated first where it can be killed, so a template that does not
	// finish holds no in-process slot past its deadline.
	if out, err := r.evaluateIsolated(renderedManifests); err != nil || out != nil {
		return out, err
	}
	f, err := cueparser.ParseFile("post-render", strings.Join([]string{r.params.Template, "context: _"}, "\n"), cueparser.ParseComments)
	if err != nil {
		return nil, errors.Wrap(err, "cue post-renderer: invalid template")
	}
	type compiled struct {
		cctx *cue.Context
		tmpl cue.Value
	}
	c, err := bounded(r, "the template", func() (compiled, error) {
		cctx := cuecontext.New()
		return compiled{cctx: cctx, tmpl: cctx.BuildFile(f)}, nil
	})
	if err != nil {
		return nil, err
	}
	cctx, tmpl := c.cctx, c.tmpl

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

		// A step given up on leaves its goroutine using cctx, so the loop stops at
		// the first error and never touches cctx again.
		patched, err := bounded(r, obj.GetKind()+" "+obj.GetName(), func() (map[string]interface{}, error) {
			return r.patchResource(cctx, tmpl, obj.Object)
		})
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

// Release descriptions KubeVela sets on the revisions it writes. Unlike labels,
// which Helm carries forward to the next revision, a description belongs to one
// revision, so it tells whether KubeVela rendered the latest one.
const (
	velaInstallDescription = "Install complete by KubeVela"
	velaUpgradeDescription = "Upgrade complete by KubeVela"
)

// renderedByVela reports whether KubeVela wrote the release's latest revision.
// A `helm upgrade` or `helm rollback` from the CLI renders without KubeVela's
// post-renderer but keeps its labels, so only the description shows that the
// post-render patches are gone.
func renderedByVela(rel *release.Release) bool {
	if rel == nil || rel.Info == nil {
		return false
	}
	return rel.Info.Description == velaInstallDescription || rel.Info.Description == velaUpgradeDescription
}

// helmLabelDelete is Helm's sentinel for removing a release label on upgrade.
// action.Upgrade merges the supplied labels over the previous release's, so an
// omitted key is carried forward; only this value deletes it. action.Install
// stores labels verbatim, so the sentinel must stay off the install path.
const helmLabelDelete = "null"

// activeKustomize returns the kustomize settings when they would change the
// rendered output, or nil.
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

// activeCUE returns the CUE settings when the template could patch anything, or
// nil. A blank template, or one that never declares a patch field, leaves every
// resource untouched.
func activeCUE(postRender *PostRenderParams) *CUEParams {
	if postRender == nil || postRender.CUE == nil || strings.TrimSpace(postRender.CUE.Template) == "" {
		return nil
	}
	if !templateCanPatch(postRender.CUE.Template) {
		return nil
	}
	return postRender.CUE
}

// effectivePostRender returns the post-render configuration that would change
// the rendered output, or nil when post-rendering is a no-op. newPostRenderer
// and postRenderFingerprint both use it, so the renderer chain and the change
// detection always agree. Fingerprinting settings no renderer acts on would
// force upgrades that render byte-identical manifests.
func effectivePostRender(postRender *PostRenderParams) *PostRenderParams {
	kustomize, cueParams := activeKustomize(postRender), activeCUE(postRender)
	if kustomize == nil && cueParams == nil {
		return nil
	}
	return &PostRenderParams{Kustomize: kustomize, CUE: cueParams}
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
//
// A template checkPostRenderTemplate refuses is not parsed, and counts as
// active for the same reason.
func templateCanPatch(template string) bool {
	if checkPostRenderTemplate(template) != nil {
		return true
	}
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

// postRenderFingerprint digests the effective post-render configuration. It is
// 16 hex characters, like the other KubeVela hash labels, so it fits in a label
// value. It returns "" when nothing is post-rendered, so releases without a
// post-render keep matching the absent label.
func postRenderFingerprint(postRender *PostRenderParams) string {
	effective := effectivePostRender(postRender)
	if effective == nil {
		return ""
	}
	data, err := json.Marshal(effective)
	if err != nil {
		// Never compare equal to "unset", so the upgrade goes ahead.
		klog.Warningf("Helm provider: failed to fingerprint post-render config, forcing upgrade: %v", err)
		return "unfingerprintable"
	}
	h := sha256.Sum256(data)
	return hex.EncodeToString(h[:8])
}

// newPostRenderer builds the post-render chain for a release. With an effective
// post-render it returns a compositePostRenderer that defaults the release
// namespace, runs the kustomize patches, runs the CUE template, and then injects
// the KubeVela ownership labels, so user patches can never override them.
// Otherwise only the velaLabelPostRenderer is returned.
//
// ctx bounds CUE template evaluation, since Helm's PostRenderer interface has
// no ctx parameter.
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
	// Default the release namespace first, so a kustomize target or a CUE
	// template that reads metadata.namespace sees it on every namespaced resource.
	renderers := []helmPostRenderer{&velaLabelPostRenderer{releaseNamespace: releaseNamespace}}
	if effective.Kustomize != nil {
		renderers = append(renderers, &kustomizePostRenderer{ctx: ctx, params: effective.Kustomize})
	}
	if effective.CUE != nil {
		renderers = append(renderers, &cuePostRenderer{ctx: ctx, params: effective.CUE, velaCtx: velaCtx})
	}
	return &compositePostRenderer{renderers: append(renderers, velaRenderer)}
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
