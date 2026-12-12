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
	"github.com/kubevela/workflow/pkg/cue/model"
	"github.com/kubevela/workflow/pkg/cue/process"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/oam/renderscope"
	"github.com/oam-dev/kubevela/pkg/scopeconfine"
)

// definitionAnnotations are the annotations of the definition t was loaded
// from.
func definitionAnnotations(t *Template) map[string]string {
	if t == nil {
		return nil
	}
	switch {
	case t.ComponentDefinition != nil:
		return t.ComponentDefinition.GetAnnotations()
	case t.WorkloadDefinition != nil:
		return t.WorkloadDefinition.GetAnnotations()
	case t.TraitDefinition != nil:
		return t.TraitDefinition.GetAnnotations()
	}
	return nil
}

// confineSystemOutputs applies, to what the component rendered and before
// placement, the rules dispatch applies to every Application outside the
// system namespace (pkg/scopeconfine), so a refusal shows when the
// Application is admitted.
//
// It also marks, for dispatch, an object a system definition grants. A
// ComponentDefinition or TraitDefinition in the system namespace may list:
//
//   - in definition.oam.dev/allowed-system-namespace-types, the kinds it
//     writes into the system namespace (the crate and addon types list
//     Application, which they always install there);
//   - in definition.oam.dev/allowed-cluster-scoped-types, honoured only with
//     --enable-definition-cluster-scoped-types, the cluster-scoped kinds it
//     renders.
//
// An object a tenant-tier definition rendered or patched is never marked:
// the tenant rule has already refused it. Nor is one any trait patches: a
// grant covers what its definition renders, and a patch is content the
// definition did not choose.
//
// Without the controller's check installed (the CLI, most tests) only any
// mark a template wrote is removed, and dispatch decides.
func confineSystemOutputs(pCtx process.Context, comp *Component, m *types.ComponentManifest, assists []process.Auxiliary) error {
	type output struct {
		obj      *unstructured.Unstructured
		tmpl     *Template
		ref      renderscope.DefinitionRef
		patchers []renderscope.Patcher
	}
	outs := []output{{obj: m.ComponentOutput, tmpl: comp.FullTemplate, ref: definitionRef(comp.FullTemplate), patchers: comp.patchers(true, nil)}}
	for i, obj := range m.ComponentOutputsAndTraits {
		tr := comp.outputTrait(i, assists)
		o := output{obj: obj, tmpl: comp.FullTemplate, ref: definitionRef(comp.FullTemplate), patchers: comp.patchers(false, tr)}
		if tr != nil {
			o.tmpl, o.ref = tr.FullTemplate, definitionRef(tr.FullTemplate)
		}
		outs = append(outs, o)
	}
	var objs []*unstructured.Unstructured
	for _, o := range outs {
		if o.obj != nil {
			// only this pass marks
			scopeconfine.Unmark(o.obj)
			objs = append(objs, o.obj)
		}
	}

	appNamespace, _ := pCtx.GetData(model.ContextNamespace).(string)
	ctx := pCtx.GetCtx()
	if s, ok := renderscope.From(ctx); ok && s.AppNamespace != "" {
		appNamespace = s.AppNamespace
	}
	checker := scopeconfine.Default
	if checker == nil || appNamespace == "" || appNamespace == oam.SystemDefinitionNamespace {
		return nil
	}
	for _, o := range outs {
		if o.obj == nil || len(o.patchers) > 0 || provenanceOf(o.ref, o.patchers, o.obj).Tenant() {
			continue
		}
		gk := o.obj.GroupVersionKind().GroupKind()
		namespaced, known := checker.Namespaced(ctx, "", gk)
		switch {
		case !known:
			// A kind the cluster does not know yet, such as one a CRD in this render defines,
			// keeps the definition's grant for whichever scope dispatch finds it has.
			if o.obj.GetNamespace() == "" && scopeconfine.DefinitionGrants(definitionAnnotations(o.tmpl), gk) {
				scopeconfine.Mark(appNamespace, o.obj)
			} else if o.obj.GetNamespace() == oam.SystemDefinitionNamespace &&
				scopeconfine.DefinitionGrantsSystemNamespace(definitionAnnotations(o.tmpl), gk) {
				scopeconfine.MarkSystemNamespace(appNamespace, o.obj)
			}
		case !namespaced && scopeconfine.DefinitionGrants(definitionAnnotations(o.tmpl), gk):
			scopeconfine.Mark(appNamespace, o.obj)
		case namespaced && o.obj.GetNamespace() == oam.SystemDefinitionNamespace &&
			scopeconfine.DefinitionGrantsSystemNamespace(definitionAnnotations(o.tmpl), gk):
			scopeconfine.MarkSystemNamespace(appNamespace, o.obj)
		}
	}
	return checker.CheckRendered(ctx, appNamespace, objs)
}
