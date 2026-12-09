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

	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/parser"

	"github.com/kubevela/pkg/util/singleton"
	"github.com/kubevela/workflow/pkg/cue/model"
	"github.com/kubevela/workflow/pkg/cue/process"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/apis/types"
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

// patchers are the component's traits whose templates can patch the
// component's other objects: workload holds those that can patch the
// component's workload (a patch field), outputs those that can patch the
// component's outputs (a patchOutputs field); a trait whose template cannot be
// read for them is in both. patchOutputs reaches every output rendered before
// it by name, earlier traits' included, so a trait's own outputs count the
// other traits in outputs, never those that only patch the workload. A patch can change any field, the namespace included, so a
// tenant-tier trait that patches makes every object it may patch tenant tier.
func (comp *Component) patchers() (workload, outputs []renderscope.Patcher) {
	for _, tr := range comp.Traits {
		patch, patchOutputs := templatePatchFields(tr.Template)
		if !patch && !patchOutputs {
			continue
		}
		ref := definitionRef(tr.FullTemplate)
		if ref.Name == "" {
			ref.Name = tr.Name
		}
		pt := renderscope.Patcher{DefinitionRef: ref, Tier: renderscope.TierOf(ref.Namespace)}
		if patch {
			workload = append(workload, pt)
		}
		if patchOutputs {
			outputs = append(outputs, pt)
		}
	}
	return workload, outputs
}

// confineTenantOutputs refuses objects that a definition installed outside
// the system definition namespace rendered for a place its template chose: a
// namespace other than the Application's, the placement namespace the
// topology gives the render, or one whose write grant lists the
// Application's namespace; a cluster-scoped object; or another cluster. The
// check runs on the render output, before placement, so it holds whatever
// --allow-cross-namespace-resource says; placement then applies under the
// usual rules. --legacy-cross-namespace-writes keeps the old behaviour.
func confineTenantOutputs(pCtx process.Context, comp *Component, placementNamespace string, m *types.ComponentManifest, assists []process.Auxiliary) error {
	appNamespace, _ := pCtx.GetData(model.ContextNamespace).(string)
	if s, ok := renderscope.From(pCtx.GetCtx()); ok && s.AppNamespace != "" {
		appNamespace = s.AppNamespace
	}
	workloadPatchers, outputPatchers := comp.patchers()
	compRef := definitionRef(comp.FullTemplate)
	if compRef.Name == "" {
		compRef.Name = comp.Type
	}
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
		cli := singleton.KubeClient.Get()
		t := renderscope.TargetOf(cli, "", obj)
		if cli == nil {
			t.Namespaced = true
		} else if namespaced, err := cli.IsObjectNamespaced(obj); err != nil {
			// A type the client cannot map fails at dispatch whatever this says
			// (and in an offline dry-run there is no cluster to ask), so the
			// namespace rule decides it.
			t.Namespaced = true
		} else {
			t.Namespaced = namespaced
		}
		if t.Namespace == "" || t.Namespace == placementNamespace {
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
	if err := check(m.ComponentOutput, provenanceOf(compRef, workloadPatchers, objOrEmpty(m.ComponentOutput))); err != nil {
		return err
	}
	for i, obj := range m.ComponentOutputsAndTraits {
		def, patchers := compRef, outputPatchers
		if i < len(assists) {
			if tr := comp.traitNamed(assists[i].Type); tr != nil {
				// A trait's own output: another trait's patch never reaches it, but a
				// later trait's patchOutputs can (pkg/cue/definition patches every
				// output already rendered, by name).
				def = definitionRef(tr.FullTemplate)
				if def.Name == "" {
					def.Name = tr.Name
				}
				patchers = othersThan(outputPatchers, def)
			}
		}
		if err := check(obj, provenanceOf(def, patchers, objOrEmpty(obj))); err != nil {
			return err
		}
	}
	return nil
}

// othersThan is patchers without def's own entries.
func othersThan(patchers []renderscope.Patcher, def renderscope.DefinitionRef) []renderscope.Patcher {
	var out []renderscope.Patcher
	for _, p := range patchers {
		if p.DefinitionRef != def {
			out = append(out, p)
		}
	}
	return out
}

// traitNamed is the component's trait of type traitType, nil when none is.
func (comp *Component) traitNamed(traitType string) *Trait {
	for _, tr := range comp.Traits {
		if tr.Name == traitType {
			return tr
		}
	}
	return nil
}

func objOrEmpty(obj *unstructured.Unstructured) *unstructured.Unstructured {
	if obj == nil {
		return &unstructured.Unstructured{Object: map[string]interface{}{}}
	}
	return obj
}

// templatePatches reports whether a trait template can change the component's other objects:
// see templatePatchFields.
func templatePatches(tmpl string) bool {
	patch, patchOutputs := templatePatchFields(tmpl)
	return patch || patchOutputs
}

// templatePatchFields reports whether a trait template declares a top-level patch field
// (through which it changes the component's workload) and a top-level patchOutputs field
// (through which it changes the component's outputs). A top-level declaration whose label the
// template's text does not fix (an interpolated or computed label), an embedding, or a
// comprehension (a top-level for or if clause) can produce either field when the template is
// evaluated, so it counts as both, as does a template that does not parse.
func templatePatchFields(tmpl string) (patch, patchOutputs bool) {
	f, err := parser.ParseFile("trait", tmpl)
	if err != nil {
		return true, true
	}
	for _, d := range f.Decls {
		switch decl := d.(type) {
		case *ast.Field:
			name, _, err := ast.LabelName(decl.Label)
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
