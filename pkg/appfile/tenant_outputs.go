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

package appfile

import (
	"fmt"
	"slices"

	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/parser"

	"github.com/kubevela/pkg/util/singleton"
	"github.com/kubevela/workflow/pkg/cue/process"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/apis/types"
	velaprocess "github.com/oam-dev/kubevela/pkg/cue/process"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/oam/renderscope"
)

// definitionRef names the definition t was loaded from. A template that
// carries no definition object, or one with no namespace, names an unknown
// definition, which is tenant tier.
func definitionRef(t *Template) renderscope.DefinitionRef {
	if t == nil {
		return renderscope.DefinitionRef{}
	}
	switch {
	case t.ComponentDefinition != nil:
		return renderscope.DefinitionRef{Kind: v1beta1.ComponentDefinitionKind, Name: t.ComponentDefinition.Name, Namespace: t.ComponentDefinition.Namespace}
	case t.WorkloadDefinition != nil:
		return renderscope.DefinitionRef{Kind: v1beta1.WorkloadDefinitionKind, Name: t.WorkloadDefinition.Name, Namespace: t.WorkloadDefinition.Namespace}
	case t.TraitDefinition != nil:
		return renderscope.DefinitionRef{Kind: v1beta1.TraitDefinitionKind, Name: t.TraitDefinition.Name, Namespace: t.TraitDefinition.Namespace}
	case t.PolicyDefinition != nil:
		return renderscope.DefinitionRef{Kind: v1beta1.PolicyDefinitionKind, Name: t.PolicyDefinition.Name, Namespace: t.PolicyDefinition.Namespace}
	}
	return renderscope.DefinitionRef{}
}

func provenanceOf(def renderscope.DefinitionRef, patchers []renderscope.Patcher, obj *unstructured.Unstructured) renderscope.Provenance {
	gvk := obj.GroupVersionKind()
	return renderscope.Provenance{
		Definition: def,
		Tier:       renderscope.TierOf(def.Namespace),
		Origin:     renderscope.Origin{Group: gvk.Group, Kind: gvk.Kind, Namespace: obj.GetNamespace()},
		PatchedBy:  patchers,
	}
}

// patchers are the component's traits whose templates can patch one object
// the component rendered: its workload when workload is true, and
// otherwise an output of the component (owner nil) or of the trait owner. A
// trait's patch can change any field of the workload, the namespace included,
// and its patchOutputs any field of an output it names, so a tenant-tier
// trait that can patch an object makes it tenant tier.
//
// patchOutputs reaches every output rendered before it by name, those of
// earlier traits included, so a trait's own outputs still count the other
// traits that patch outputs. They never count a trait that only patches the
// workload, and a trait's patch of its own outputs adds nothing to its tier.
// A trait patches what any definition it extends patches.
func (comp *Component) patchers(workload bool, owner *Trait) []renderscope.Patcher {
	var out []renderscope.Patcher
	for _, tr := range comp.Traits {
		patch, patchOutputs := traitPatchTargets(tr)
		switch {
		case tr == owner, workload && !patch, !workload && !patchOutputs:
			continue
		}
		ref := definitionRef(tr.FullTemplate)
		if ref.Name == "" {
			ref.Name = tr.Name
		}
		out = append(out, renderscope.Patcher{DefinitionRef: ref, Tier: renderscope.TierOf(ref.Namespace)})
	}
	return out
}

// outputTrait is the trait that rendered the i-th of assists, or nil for one
// of the component's own outputs.
func (comp *Component) outputTrait(i int, assists []process.Auxiliary) *Trait {
	if i < len(assists) {
		return comp.traitOfType(assists[i].Type)
	}
	return nil
}

// confineTenantOutputs refuses objects that a definition installed outside
// the system definition namespace rendered for a place its template chose: a
// namespace other than the Application's, the placement namespace the
// topology gives the render, or one whose write grant lists the
// Application's namespace; a cluster-scoped object; or another cluster. The
// check runs on the render output, before placement, so it holds whatever
// --allow-cross-namespace-resource says; placement then applies under the
// usual rules. --legacy-cross-namespace-writes keeps the old behaviour. cli,
// the caller's client, tells namespaced types from cluster-scoped ones.
// placementNamespaces are the namespaces the render may be placed into: the
// one it renders for on the controller, and at admission every namespace a
// topology names, since which one renders is decided later.
func confineTenantOutputs(pCtx process.Context, cli client.Client, comp *Component, placementNamespaces []string, m *types.ComponentManifest, assists []process.Auxiliary) error {
	appNamespace, _ := pCtx.GetData(velaprocess.ContextAppNamespace).(string)
	if s, ok := renderscope.From(pCtx.GetCtx()); ok && s.AppNamespace != "" {
		appNamespace = s.AppNamespace
	}
	compRef := definitionRef(comp.FullTemplate)
	if compRef.Name == "" {
		compRef.Name = comp.Type
	}
	cli = scopeClient(cli)
	check := func(obj *unstructured.Unstructured, prov renderscope.Provenance) error {
		if obj == nil || !prov.Tenant() {
			return nil
		}
		ctx := pCtx.GetCtx()
		if cluster := obj.GetLabels()[oam.LabelAppCluster]; cluster != "" {
			detail := fmt.Sprintf("%s %s may not label %s %s with %s: placement belongs to the Application's topology",
				prov.Definition.Kind, prov.Definition.Name, obj.GetKind(), obj.GetName(), oam.LabelAppCluster)
			if err := renderscope.LegacyCrossNamespaceWrites.Check(ctx, nil, nil, renderscope.FlagCrossNamespaceWrites, detail); err != nil {
				return err
			}
		}
		t := renderscope.TargetOf(cli, "", obj)
		if t.Unmapped {
			// A type the client cannot map fails at dispatch whatever this says
			// (and in an offline dry-run there is no cluster to ask), so it
			// counts as namespaced and the namespace rule decides it.
			t.Namespaced = true
		}
		if t.Namespace == "" || slices.Contains(placementNamespaces, t.Namespace) {
			// left for placement, or where placement put the render
			t.Namespace = appNamespace
		}
		who := prov
		if who.Tier == renderscope.TierPlatform {
			// a tenant patcher is what makes it tenant tier
			for _, pt := range prov.PatchedBy {
				if pt.Tier != renderscope.TierPlatform {
					who.Definition = pt.DefinitionRef
					break
				}
			}
		}
		return renderscope.CheckWriteFor(ctx, appNamespace, who, t)
	}
	if err := check(m.ComponentOutput, provenanceOf(compRef, comp.patchers(true, nil), objOrEmpty(m.ComponentOutput))); err != nil {
		return err
	}
	for i, obj := range m.ComponentOutputsAndTraits {
		def := compRef
		tr := comp.outputTrait(i, assists)
		if tr != nil {
			def = definitionRef(tr.FullTemplate)
			if def.Name == "" {
				def.Name = tr.Name
			}
		}
		if err := check(obj, provenanceOf(def, comp.patchers(false, tr), objOrEmpty(obj))); err != nil {
			return err
		}
	}
	return nil
}

// scopeClient is the client the tenant write check asks whether a type is
// namespaced: the caller's, which talks to the cluster the render is for, and
// the process-wide one only when the caller has none. The process-wide one is
// built from the ambient kubeconfig, which in the CLI and vela mcp may name
// another cluster or one that cannot be reached.
func scopeClient(cli client.Client) client.Client {
	if cli != nil {
		return cli
	}
	return singleton.KubeClient.Get()
}

func objOrEmpty(obj *unstructured.Unstructured) *unstructured.Unstructured {
	if obj == nil {
		return &unstructured.Unstructured{Object: map[string]interface{}{}}
	}
	return obj
}

// traitPatchTargets is templatePatchTargets over a trait's template and every
// template it extends.
func traitPatchTargets(tr *Trait) (patch, patchOutputs bool) {
	patch, patchOutputs = templatePatchTargets(tr.Template)
	if tr.FullTemplate == nil {
		return patch, patchOutputs
	}
	for _, l := range tr.FullTemplate.Ancestors {
		p, po := templatePatchTargets(l.Template)
		patch, patchOutputs = patch || p, patchOutputs || po
	}
	return patch, patchOutputs
}

// templatePatchTargets reports whether a trait template declares a top-level patch field,
// through which it changes the component's workload, and a top-level patchOutputs field,
// through which it changes the component's outputs. A template that does not parse is
// treated as declaring both. So is one whose top level could produce either field without
// naming it: a field whose label is decided at evaluation (interpolated, computed or a
// pattern), an embedding, or a comprehension. Telling those apart would mean evaluating the
// template, and a wrong "no" would let a tenant-tier trait patch without being counted.
func templatePatchTargets(tmpl string) (patch, patchOutputs bool) {
	f, err := parser.ParseFile("trait", tmpl)
	if err != nil {
		return true, true
	}
	for _, d := range f.Decls {
		switch d := d.(type) {
		case *ast.Field:
			name, _, err := ast.LabelName(d.Label)
			switch {
			case err != nil:
				return true, true
			case name == "patch":
				patch = true
			case name == "patchOutputs":
				patchOutputs = true
			}
		case *ast.EmbedDecl, *ast.Comprehension:
			return true, true
		}
	}
	return patch, patchOutputs
}
