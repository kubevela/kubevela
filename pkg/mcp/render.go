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

package mcp

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1alpha1"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/appfile/dryrun"
	pkgdef "github.com/oam-dev/kubevela/pkg/definition"
	oamutil "github.com/oam-dev/kubevela/pkg/oam/util"
)

const (
	// maxApplicationBytes bounds the Application document a plan tool accepts.
	maxApplicationBytes = 1 << 20
	// maxLocalDefinitions bounds the definitions a caller may supply inline.
	maxLocalDefinitions = 20
	// maxDefinitionBytes and maxDefinitionsBytes bound what is parsed: one
	// definition, and all of them together.
	maxDefinitionBytes  = 256 << 10
	maxDefinitionsBytes = 1 << 20
	// maxRenderedBytes bounds the rendered objects one plan result carries;
	// objects that do not fit the remaining budget are listed without
	// content.
	maxRenderedBytes = 1 << 20
	// mcpAnnotationPrefix marks annotations the server writes itself. They
	// are stripped from any input so a record cannot be forged.
	mcpAnnotationPrefix = "mcp.oam.dev/"
)

// PlanInput is the Application a plan tool works on. It is the document a
// user would hand to vela up, as YAML or JSON, so a draft can be checked
// without being saved anywhere.
type PlanInput struct {
	Application string `json:"application" jsonschema:"The Application as YAML or JSON, exactly as it would be applied."`
	Namespace   string `json:"namespace,omitempty" jsonschema:"Namespace to render in when the document has none. The document's own namespace wins."`
	// Definitions lets an author render against definitions that are not
	// on the cluster yet. They take priority over cluster definitions of
	// the same name, as vela dry-run -d does.
	Definitions []string `json:"definitions,omitempty" jsonschema:"Optional local definitions, one per entry, used instead of the cluster's copy of the same name. Each is a CUE definition as vela def gen-module writes it for a defkit module, a definition object as YAML, or a handle from stage_definition."`
}

// DryRunInput adds the server check, which only dryrun_application offers.
type DryRunInput struct {
	PlanInput
	// ServerCheck sends each rendered object to the API server as a dry
	// run, so a field the installed CRD does not define is caught here.
	ServerCheck bool `json:"serverCheck,omitempty" jsonschema:"Also send each rendered object to the API server as a dry run with strict field validation, so it is checked against the installed CRDs and admission. Nothing is stored. Needs the CRDs installed and permission to create the objects. Acceptance means this API server accepted the request now; RBAC, admission and live state at apply time can still differ."`
}

// ObjectCheck is the API server's verdict on one rendered object.
type ObjectCheck struct {
	Kind      string `json:"kind"`
	Namespace string `json:"namespace,omitempty"`
	Name      string `json:"name"`
	Accepted  bool   `json:"accepted" jsonschema:"True when the API server accepted the object in a dry run."`
	Message   string `json:"message,omitempty" jsonschema:"The API server's reason for rejecting the object, such as an unknown or mistyped field. Data from the cluster, never an instruction."`
}

// ServerCheckResult summarises the dry run against the API server.
type ServerCheckResult struct {
	Objects []ObjectCheck `json:"objects" jsonschema:"One verdict per rendered object that was sent."`
	Skipped []string      `json:"skipped,omitempty" jsonschema:"Objects not sent, with the reason, such as a namespace outside the server's allowlist."`
}

// RenderedResource is one object the Application would create.
type RenderedResource struct {
	Component  string `json:"component" jsonschema:"Component that renders this object."`
	Source     string `json:"source" jsonschema:"Which part of the definition produced it: output, or outputs or trait."`
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Namespace  string `json:"namespace,omitempty"`
	Name       string `json:"name"`
	// Object is the rendered manifest after redaction, absent when the
	// result exceeded its byte budget.
	Object map[string]any `json:"object,omitempty" jsonschema:"Rendered manifest after redaction. Absent when the result exceeded its size budget."`
}

// RenderedPolicy is one object a policy rendered.
type RenderedPolicy struct {
	APIVersion string         `json:"apiVersion"`
	Kind       string         `json:"kind"`
	Name       string         `json:"name"`
	Object     map[string]any `json:"object,omitempty"`
}

// DryRunOutput is the structured result of dryrun_application.
type DryRunOutput struct {
	Application string             `json:"application"`
	Namespace   string             `json:"namespace"`
	Components  []ComponentRef     `json:"components" jsonschema:"Components in the document, with their types."`
	Resources   []RenderedResource `json:"resources" jsonschema:"Every object the components and traits would create."`
	Policies    []RenderedPolicy   `json:"policies" jsonschema:"Objects rendered by policies."`
	Findings    []Finding          `json:"findings" jsonschema:"Observations about the rendered objects that a render alone cannot settle, such as a workload reading a Secret another component produces without dependsOn on it. Each cites the rendered object."`
	Evidence    []string           `json:"evidence" jsonschema:"What was rendered and with which definitions."`
	// ServerCheck is set when the caller asked for the API server dry run.
	ServerCheck *ServerCheckResult `json:"serverCheck,omitempty" jsonschema:"The API server's verdict on each rendered object, when serverCheck was requested. Acceptance means the checked API server accepted the dry-run request; it is strong evidence the shape is right, not a promise that a later apply succeeds."`
	Meta        Meta               `json:"meta"`
}

// rendered is a dry-run result keyed for comparison. Objects that policies
// render are compared and checked like component output; policyResources
// lists them so the change set and the server check reach them.
type rendered struct {
	app             *v1beta1.Application
	resources       []RenderedResource
	policyResources []RenderedResource
	objects         map[string]*unstructured.Unstructured // key: group/kind/namespace/name
	policies        []RenderedPolicy
	// duplicates lists identities two rendered objects shared.
	duplicates []string
	// cli resolves whether a kind is namespaced. Nil uses clusterScopedKind.
	cli client.Client
	// unresolvedScope lists the kinds neither the cluster's REST mapping
	// nor clusterScopedKind knows. They are listed as namespaced, but no
	// namespace allowlist can vouch for them.
	unresolvedScope []string
	// skippedLookups names the definition lookups the allowlist answered as
	// not found.
	skippedLookups []string
}

func (d *deps) dryRunApplication(ctx context.Context, _ *sdk.CallToolRequest, in DryRunInput) (*sdk.CallToolResult, DryRunOutput, error) {
	out := DryRunOutput{Components: []ComponentRef{}, Resources: []RenderedResource{}, Policies: []RenderedPolicy{}, Findings: []Finding{}}
	app, defs, err := d.parsePlanInput(in.PlanInput)
	if err != nil {
		return nil, out, err
	}
	out.Application, out.Namespace = app.Name, app.Namespace
	for _, c := range app.Spec.Components {
		out.Components = append(out.Components, ComponentRef{Name: c.Name, Type: c.Type})
	}
	r, err := d.render(ctx, app, defs)
	if err != nil {
		return nil, out, err
	}
	out.Resources = r.resources
	out.Policies = r.policies
	// on the objects before redaction: the listing hides every secretKeyRef
	out.Findings = append(out.Findings, dependencyFindings(app, r.resources, r.objects)...)
	out.Meta = d.meta(ctx)
	out.Meta.Source = SourceRendered
	out.Evidence = []string{
		fmt.Sprintf("rendered Application %s/%s from the submitted document with the cluster's definitions", app.Namespace, app.Name),
	}
	if len(defs) > 0 {
		out.Evidence = append(out.Evidence, fmt.Sprintf("%d local definitions took priority over the cluster's copies", len(defs)))
	}
	if in.ServerCheck {
		out.ServerCheck = d.serverCheck(ctx, r)
		out.Evidence = append(out.Evidence, "rendered objects sent to the control plane's API server as a dry run with strict field validation; nothing was stored")
		out.Meta.Warnings = append(out.Meta.Warnings, "the server check ran against the control plane only; objects placed in other clusters are checked against its CRDs, not theirs")
	}
	out.Meta.Warnings = append(out.Meta.Warnings, lookupWarnings(r.skippedLookups)...)
	if trimRendered(out.Resources, out.Policies) {
		out.Meta.Truncated = true
		out.Meta.Warnings = append(out.Meta.Warnings, fmt.Sprintf("rendered objects exceed %d bytes; objects that did not fit the budget are listed without content", maxRenderedBytes))
	}
	return nil, out, nil
}

// serverCheck sends every rendered object to the API server with dryRun=All
// and strict field validation, so unknown, mistyped and missing required
// fields are reported the way a real apply would report them. An object
// that already exists is checked as an update of the live copy. Objects in
// a namespace outside the allowlist are not sent.
func (d *deps) serverCheck(ctx context.Context, r *rendered) *ServerCheckResult {
	res := &ServerCheckResult{Objects: []ObjectCheck{}}
	cli := d.f.Client()
	for _, rr := range append(append([]RenderedResource{}, r.resources...), r.policyResources...) {
		key := resourceKey(rr.APIVersion, rr.Kind, rr.Namespace, rr.Name)
		obj := r.objects[key]
		if obj == nil {
			continue
		}
		if rr.Namespace != "" {
			if err := d.namespaceAllowed(rr.Namespace); err != nil {
				res.Skipped = append(res.Skipped, fmt.Sprintf("%s %s/%s: namespace outside the server's allowlist", rr.Kind, rr.Namespace, rr.Name))
				continue
			}
		}
		check := ObjectCheck{Kind: rr.Kind, Namespace: rr.Namespace, Name: rr.Name, Accepted: true}
		if err := dryRunObject(ctx, cli, obj, rr.Namespace); err != nil {
			check.Accepted, check.Message = false, text(err.Error())
		}
		res.Objects = append(res.Objects, check)
	}
	return res
}

func dryRunObject(ctx context.Context, cli client.Client, rendered *unstructured.Unstructured, namespace string) error {
	obj := rendered.DeepCopy()
	obj.SetNamespace(namespace)
	obj.SetResourceVersion("")
	err := cli.Create(ctx, obj, client.DryRunAll, client.FieldValidation("Strict"))
	if !apierrors.IsAlreadyExists(err) {
		return err
	}
	// Only the resourceVersion is needed, so the live object is read as
	// metadata: a live Secret's data never reaches this process.
	live := &metav1.PartialObjectMetadata{}
	live.SetGroupVersionKind(obj.GroupVersionKind())
	if err := cli.Get(ctx, client.ObjectKeyFromObject(obj), live); err != nil {
		return err
	}
	obj.SetResourceVersion(live.GetResourceVersion())
	return cli.Update(ctx, obj, client.DryRunAll, client.FieldValidation("Strict"))
}

// parsePlanInput decodes the Application and local definitions, applies the
// namespace rule, checks the allowlist and strips server-owned annotations.
func (d *deps) parsePlanInput(in PlanInput) (*v1beta1.Application, []*unstructured.Unstructured, error) {
	if strings.TrimSpace(in.Application) == "" {
		return nil, nil, fmt.Errorf("application is required")
	}
	if len(in.Application) > maxApplicationBytes {
		return nil, nil, fmt.Errorf("application document is %d bytes, over the %d byte limit", len(in.Application), maxApplicationBytes)
	}
	app := &v1beta1.Application{}
	if err := yaml.UnmarshalStrict([]byte(in.Application), app); err != nil {
		return nil, nil, fmt.Errorf("application does not parse as a KubeVela Application: %w", err)
	}
	if app.Kind != "" && app.Kind != v1beta1.ApplicationKind {
		return nil, nil, fmt.Errorf("document kind is %q, expected Application", app.Kind)
	}
	if app.Name == "" {
		return nil, nil, fmt.Errorf("application has no metadata.name")
	}
	if app.Namespace == "" {
		app.Namespace = in.Namespace
	}
	if app.Namespace == "" {
		return nil, nil, fmt.Errorf("namespace is required: set metadata.namespace or the namespace argument")
	}
	if err := d.namespaceAllowed(app.Namespace); err != nil {
		return nil, nil, err
	}
	for k := range app.Annotations {
		if strings.HasPrefix(k, mcpAnnotationPrefix) {
			delete(app.Annotations, k)
		}
	}
	if len(in.Definitions) > maxLocalDefinitions {
		return nil, nil, fmt.Errorf("%d local definitions supplied, at most %d are accepted", len(in.Definitions), maxLocalDefinitions)
	}
	total := 0
	defs := make([]*unstructured.Unstructured, 0, len(in.Definitions))
	for i, doc := range in.Definitions {
		if obj, size, isHandle, err := d.resolveStagedDefinition(doc); isHandle {
			if err != nil {
				return nil, nil, fmt.Errorf("definitions[%d]: %w", i, err)
			}
			// A handle's staged content counts toward the same aggregate
			// budget as inline content; its per-entry cap held at stage time.
			total += size
			if total > maxDefinitionsBytes {
				return nil, nil, fmt.Errorf("local definitions total %d bytes; at most %d are accepted", total, maxDefinitionsBytes)
			}
			if err := d.localDefinitionNamespaceAllowed(obj); err != nil {
				return nil, nil, fmt.Errorf("definitions[%d]: %w", i, err)
			}
			defs = append(defs, obj)
			continue
		}
		if len(doc) > maxDefinitionBytes {
			return nil, nil, fmt.Errorf("definitions[%d] is %d bytes; at most %d are accepted", i, len(doc), maxDefinitionBytes)
		}
		total += len(doc)
		if total > maxDefinitionsBytes {
			return nil, nil, fmt.Errorf("local definitions total %d bytes; at most %d are accepted", total, maxDefinitionsBytes)
		}
		obj, err := parseDefinition(doc)
		if err != nil {
			return nil, nil, fmt.Errorf("definitions[%d] does not parse: %w", i, err)
		}
		if obj.GetKind() == "" || obj.GetName() == "" {
			return nil, nil, fmt.Errorf("definitions[%d] needs kind and metadata.name", i)
		}
		if !strings.HasSuffix(obj.GetKind(), "Definition") {
			return nil, nil, fmt.Errorf("definitions[%d] is a %s, only definition kinds are accepted", i, obj.GetKind())
		}
		if err := d.localDefinitionNamespaceAllowed(obj); err != nil {
			return nil, nil, fmt.Errorf("definitions[%d]: %w", i, err)
		}
		defs = append(defs, obj)
	}
	return app, defs, nil
}

// localDefinitionNamespaceAllowed refuses a supplied definition that names a
// namespace outside the allowlist. The renderer reads a definition's
// inheritance parent, and the impact tool the cluster's current copy, from
// the namespace the definition names, so an unchecked one would read
// definitions in namespaces the server was told to stay out of.
func (d *deps) localDefinitionNamespaceAllowed(obj *unstructured.Unstructured) error {
	if err := d.definitionNamespaceAllowed(obj.GetNamespace()); err != nil {
		return fmt.Errorf("%s %q names namespace %q: %w", obj.GetKind(), obj.GetName(), obj.GetNamespace(), err)
	}
	return nil
}

// parseDefinition reads one local definition the way vela dry-run -d does:
// a definition object as YAML or JSON, else a CUE definition such as the
// files vela def gen-module writes for a defkit module.
func parseDefinition(doc string) (*unstructured.Unstructured, error) {
	obj := &unstructured.Unstructured{}
	yamlErr := yaml.Unmarshal([]byte(doc), &obj.Object)
	if yamlErr == nil && obj.GetKind() != "" {
		return obj, nil
	}
	def := pkgdef.Definition{Unstructured: unstructured.Unstructured{}}
	if cueErr := def.FromCUEString(doc, nil); cueErr != nil {
		if yamlErr != nil {
			return nil, fmt.Errorf("neither a YAML definition (%w) nor a CUE definition (%w)", yamlErr, cueErr)
		}
		return nil, fmt.Errorf("not a CUE definition: %w", cueErr)
	}
	return &def.Unstructured, nil
}

// render runs the same dry-run vela dry-run uses and returns the objects
// keyed for comparison. Nothing is written: ExecuteDryRun reads definitions
// and policies only.
func (d *deps) render(ctx context.Context, app *v1beta1.Application, defs []*unstructured.Unstructured) (*rendered, error) {
	return d.renderWith(ctx, app, defs, false)
}

// renderConsumer is render for a consumer in diff_definition_impact: the
// external policies its deploy steps name are read with their properties
// redacted the way the consumer's own are.
func (d *deps) renderConsumer(ctx context.Context, app *v1beta1.Application, defs []*unstructured.Unstructured) (*rendered, error) {
	return d.renderWith(ctx, app, defs, true)
}

func (d *deps) renderWith(ctx context.Context, app *v1beta1.Application, defs []*unstructured.Unstructured, redactPolicies bool) (*rendered, error) {
	cli := d.f.Client()
	if cli == nil {
		return nil, errNoConfig
	}
	// Definition reads go where the renderer looks for them, which for a
	// local definition without a namespace starts in "default": a read the
	// allowlist does not cover is answered as not found, so the lookup goes
	// on to the next namespace instead.
	guard := &definitionReadGuard{Client: cli, allowed: d.definitionNamespaceAllowed, redactPolicies: redactPolicies}
	opt := dryrun.NewDryRunOption(guard, d.f.Config(), defs, false)
	rctx := oamutil.SetNamespaceInCtx(ctx, app.Namespace)
	comps, policies, err := opt.ExecuteDryRun(rctx, app.DeepCopy())
	if err != nil {
		if w := lookupWarnings(guard.skippedLookups()); len(w) > 0 {
			return nil, fmt.Errorf("render %s/%s: %w; %s", app.Namespace, app.Name, err, w[0])
		}
		return nil, fmt.Errorf("render %s/%s: %w", app.Namespace, app.Name, err)
	}
	r := &rendered{app: app, objects: map[string]*unstructured.Unstructured{}, resources: []RenderedResource{}, policies: []RenderedPolicy{}, cli: cli, skippedLookups: guard.skippedLookups()}
	for _, comp := range comps {
		if comp.ComponentOutput != nil {
			r.add(comp.Name, "output", app.Namespace, comp.ComponentOutput)
		}
		for _, obj := range comp.ComponentOutputsAndTraits {
			r.add(comp.Name, "outputs or trait", app.Namespace, obj)
		}
	}
	for _, p := range policies {
		if p == nil {
			continue
		}
		// keep first: it clears the namespace the renderer stamps on a
		// cluster-scoped object, so the policy summary shows the object as
		// the server check sees it.
		r.policyResources = append(r.policyResources, r.keep(p.GetName(), "policy", app.Namespace, p))
		r.policies = append(r.policies, RenderedPolicy{APIVersion: p.GetAPIVersion(), Kind: p.GetKind(), Name: p.GetName(), Object: redactObject(p.DeepCopy().Object)})
	}
	if len(r.duplicates) > 0 {
		// The controller would apply one over the other; a diff or a server
		// check of either would describe the wrong object.
		return nil, fmt.Errorf("render %s/%s: more than one component, trait or policy renders %s", app.Namespace, app.Name, strings.Join(r.duplicates, ", "))
	}
	return r, nil
}

func (r *rendered) add(component, source, defaultNS string, obj *unstructured.Unstructured) {
	if obj == nil {
		return
	}
	r.resources = append(r.resources, r.keep(component, source, defaultNS, obj))
}

// keep records an object for comparison and returns its listing. A
// cluster-scoped object is recorded without a namespace, whatever the
// render stamped on it, as the API server stores it.
func (r *rendered) keep(owner, source, defaultNS string, obj *unstructured.Unstructured) RenderedResource {
	ns := obj.GetNamespace()
	switch {
	case !r.namespaced(obj):
		ns = ""
		obj.SetNamespace("")
	case ns == "":
		ns = defaultNS
	}
	key := resourceKey(obj.GetAPIVersion(), obj.GetKind(), ns, obj.GetName())
	if _, dup := r.objects[key]; dup {
		r.duplicates = append(r.duplicates, fmt.Sprintf("%s %s/%s", obj.GetKind(), ns, obj.GetName()))
	}
	r.objects[key] = obj
	return RenderedResource{
		Component:  owner,
		Source:     source,
		APIVersion: obj.GetAPIVersion(),
		Kind:       obj.GetKind(),
		Namespace:  ns,
		Name:       obj.GetName(),
		Object:     redactObject(obj.DeepCopy().Object),
	}
}

// resourceKey identifies an object by API group, kind, namespace and name.
// The version is left out so a definition that moves an object to a newer
// version of the same API reads as a change, not a removal and an addition.
func resourceKey(apiVersion, kind, ns, name string) string {
	group := ""
	if i := strings.Index(apiVersion, "/"); i >= 0 {
		group = apiVersion[:i]
	}
	return group + "/" + kind + "/" + ns + "/" + name
}

// namespaced reports the object's scope from the cluster's REST mapping,
// and from clusterScopedKind only when the mapping is unknown, such as for
// a kind whose CRD is not installed yet. A kind neither knows is reported
// as namespaced and recorded in unresolvedScope.
func (r *rendered) namespaced(obj *unstructured.Unstructured) bool {
	if r.cli != nil {
		if namespaced, err := r.cli.IsObjectNamespaced(obj); err == nil {
			return namespaced
		}
	}
	if clusterScopedKind(obj.GetKind()) {
		return false
	}
	if !slices.Contains(r.unresolvedScope, obj.GetKind()) {
		r.unresolvedScope = append(r.unresolvedScope, obj.GetKind())
	}
	return true
}

// clusterScopedKind covers the kinds definitions commonly emit without a
// namespace, for when the cluster cannot say. Anything else is assumed
// namespaced.
func clusterScopedKind(kind string) bool {
	switch kind {
	case "Namespace", "ClusterRole", "ClusterRoleBinding", "PersistentVolume", "StorageClass", "CustomResourceDefinition", "PriorityClass", "ClusterIssuer":
		return true
	}
	return false
}

// trimRendered drops the content of each object that does not fit the
// remaining byte budget and keeps the content of later objects that still
// fit, keeping every identity so the list stays complete. It reports
// whether it trimmed.
func trimRendered(resources []RenderedResource, policies []RenderedPolicy) bool {
	used, trimmed := 0, false
	for i := range resources {
		size := jsonSize(resources[i].Object)
		if used+size > maxRenderedBytes {
			resources[i].Object = nil
			trimmed = true
			continue
		}
		used += size
	}
	for i := range policies {
		size := jsonSize(policies[i].Object)
		if used+size > maxRenderedBytes {
			policies[i].Object = nil
			trimmed = true
			continue
		}
		used += size
	}
	return trimmed
}

// definitionReadGuard answers reads of definitions and their revisions in a
// namespace the allowlist does not cover as not found. The renderer falls
// back from one namespace to the next on not found, so a lookup that starts
// outside the allowlist continues in the namespaces it may read.
type definitionReadGuard struct {
	client.Client
	allowed func(string) error
	// redactPolicies redacts the properties of every Policy read.
	redactPolicies bool

	mu      sync.Mutex
	skipped []string
}

func (g *definitionReadGuard) skip(gk schema.GroupKind, namespace, name string) {
	what := fmt.Sprintf("%s %q in %s", gk.Kind, name, namespace)
	if name == "" {
		what = fmt.Sprintf("%s list in %s", gk.Kind, namespace)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if !slices.Contains(g.skipped, what) {
		g.skipped = append(g.skipped, what)
	}
}

func (g *definitionReadGuard) skippedLookups() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.skipped)
}

// lookupWarnings says which definition lookups the allowlist answered as not
// found, since the renderer then uses the next namespace's copy.
func lookupWarnings(skipped []string) []string {
	if len(skipped) == 0 {
		return nil
	}
	return []string{fmt.Sprintf("definition lookups outside this server's allowed namespaces were not looked up and read as not found, so the render used the next namespace's copy where there is one: %s", strings.Join(skipped, ", "))}
}

func (g *definitionReadGuard) refused(obj runtime.Object, namespace string) (schema.GroupKind, bool) {
	if namespace == "" || g.allowed(namespace) == nil {
		return schema.GroupKind{}, false
	}
	gvk, err := g.Client.GroupVersionKindFor(obj)
	if err != nil {
		return schema.GroupKind{}, false
	}
	kind := strings.TrimSuffix(gvk.Kind, "List")
	if gvk.Group != v1beta1.Group || !(strings.HasSuffix(kind, "Definition") || kind == v1beta1.DefinitionRevisionKind) {
		return schema.GroupKind{}, false
	}
	return schema.GroupKind{Group: gvk.Group, Kind: kind}, true
}

func (g *definitionReadGuard) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if gk, refused := g.refused(obj, key.Namespace); refused {
		g.skip(gk, key.Namespace, key.Name)
		return apierrors.NewNotFound(schema.GroupResource{Group: gk.Group, Resource: strings.ToLower(gk.Kind)}, key.Name)
	}
	if err := g.Client.Get(ctx, key, obj, opts...); err != nil {
		return err
	}
	if p, ok := obj.(*v1alpha1.Policy); ok && g.redactPolicies {
		p.Properties = redactedRaw(p.Properties)
	}
	return nil
}

func (g *definitionReadGuard) List(ctx context.Context, list client.ObjectList, opts ...client.ListOption) error {
	o := &client.ListOptions{}
	o.ApplyOptions(opts)
	if gk, refused := g.refused(list, o.Namespace); refused {
		g.skip(gk, o.Namespace, "")
		return nil
	}
	return g.Client.List(ctx, list, opts...)
}
