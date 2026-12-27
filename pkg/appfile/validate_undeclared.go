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
	"context"
	"fmt"
	"sort"
	"strings"

	"cuelang.org/go/cue"
	"github.com/kubevela/pkg/cue/cuex"
	"github.com/kubevela/workflow/pkg/cue/model/value"
	"github.com/pkg/errors"
	"k8s.io/klog/v2"

	"github.com/oam-dev/kubevela/apis/types"
	cueutils "github.com/oam-dev/kubevela/pkg/cue"
	velacuex "github.com/oam-dev/kubevela/pkg/cue/cuex"
	velaprocess "github.com/oam-dev/kubevela/pkg/cue/process"
	"github.com/oam-dev/kubevela/pkg/cue/upgrade"
	"github.com/oam-dev/kubevela/pkg/definition/inherit"
)

// undeclaredParams lists the paths of params that the schema schemaOf reads does
// not declare. When there are any, the schema is read again with the declared
// part of params unified in, so a field declared under a conditional those
// params decide is resolved. The undeclared paths are left out of that, so they
// stay undeclared.
func undeclaredParams(schemaOf func(extra string) (cue.Value, error), params map[string]any) ([]string, error) {
	schema, err := schemaOf("")
	if err != nil {
		return nil, err
	}
	undeclared, declared := splitDeclared(schema, params, "")
	if len(undeclared) == 0 {
		return nil, nil
	}
	// A failed read leaves the first result; its error is not logged, as it can quote the values.
	if snippet, err := cueParamBlock(declared); err == nil {
		if resolved, err := schemaOf(snippet); err == nil {
			undeclared, _ = splitDeclared(resolved, params, "")
		}
	}
	return undeclared, nil
}

// splitDeclared walks params against schema and returns the paths the schema
// does not declare, and params with those paths left out, at every depth.
func splitDeclared(schema cue.Value, params map[string]any, prefix string) ([]string, map[string]any) {
	declared := make(map[string]cue.Value)
	it, err := schema.Fields(cue.Optional(true), cue.Definitions(false), cue.Hidden(false))
	if err != nil {
		// Fields that cannot be enumerated cannot be judged.
		return nil, params
	}
	for it.Next() {
		declared[cueutils.GetSelectorLabel(it.Selector())] = it.Value()
	}
	// A pattern constraint ([string]: T) declares every other string key, with T as its schema.
	pattern := schemaAt(schema, cue.AnyString)

	var undeclared []string
	kept := make(map[string]any, len(params))
	for key, val := range params {
		path := key
		if prefix != "" {
			path = prefix + "." + key
		}
		fieldSchema, ok := declared[key]
		if !ok {
			if !pattern.Exists() {
				undeclared = append(undeclared, path)
				continue
			}
			fieldSchema = pattern
		}
		u, k := splitValue(fieldSchema, val, path)
		undeclared = append(undeclared, u...)
		kept[key] = k
	}
	return undeclared, kept
}

// splitValue is splitDeclared for a value of any kind: structs and lists are
// walked, anything else is kept as it is.
func splitValue(schema cue.Value, val any, path string) ([]string, any) {
	u, k, _ := fitValue(schema, val, path)
	return u, k
}

// fitValue is splitValue, also reporting whether every map and list in val met
// a schema of its kind. Against a disjunction with several struct or list
// branches, val is judged by the branch it fits, with the fewest undeclared.
func fitValue(schema cue.Value, val any, path string) ([]string, any, bool) {
	var kind cue.Kind
	switch val.(type) {
	case map[string]any:
		kind = cue.StructKind
	case []any:
		kind = cue.ListKind
	default:
		return nil, val, true
	}
	var best []string
	kept, found, fits := val, false, false
	for _, b := range branchesOfKind(schema, kind) {
		var u []string
		var k any
		ok := true
		if v, isMap := val.(map[string]any); isMap {
			u, k = splitDeclared(b, v, path)
		} else {
			u, k, ok = fitList(b, val.([]any), path)
		}
		if !found || (ok && !fits) || (ok == fits && len(u) < len(best)) {
			best, kept, found, fits = u, k, true, ok
		}
	}
	return best, kept, fits
}

func fitList(list cue.Value, v []any, path string) ([]string, any, bool) {
	var undeclared []string
	items := make([]any, len(v))
	fits := true
	for i, item := range v {
		items[i] = item
		if elem := listElemSchema(list, i); elem.Exists() {
			u, k, ok := fitValue(elem, item, fmt.Sprintf("%s[%d]", path, i))
			undeclared = append(undeclared, u...)
			items[i] = k
			fits = fits && ok
		}
	}
	return undeclared, items, fits
}

// branchesOfKind is the branches of kind k of schema: schema itself, or those
// of a disjunction such as {a?: int} | {b?: int} | string | null.
func branchesOfKind(schema cue.Value, k cue.Kind) []cue.Value {
	kind := schema.IncompleteKind()
	if kind&k == 0 {
		return nil
	}
	var out []cue.Value
	switch op, args := schema.Expr(); op {
	case cue.OrOp:
		for _, a := range args {
			out = append(out, branchesOfKind(a, k)...)
		}
		return out
	case cue.AndOp:
		// Values unified in leave (A | B) & (C | D) & E: judge each A & C & E, and so on.
		if combos, ok := distribute(args, k); ok {
			return combos
		}
	default:
	}
	if kind == k {
		out = append(out, schema)
	}
	return out
}

// maxBranches bounds the branches distribute builds, so admission stays cheap.
const maxBranches = 64

// distribute unifies one branch of kind k from each disjunction among conjuncts
// with the other conjuncts, in every combination. It is false when no conjunct
// is a disjunction or there are more than maxBranches combinations.
func distribute(conjuncts []cue.Value, k cue.Kind) ([]cue.Value, bool) {
	combos := []cue.Value{{}}
	split := false
	for _, c := range conjuncts {
		opts := []cue.Value{c}
		if op, _ := c.Expr(); op == cue.OrOp {
			opts, split = branchesOfKind(c, k), true
		}
		var next []cue.Value
		for _, x := range combos {
			for _, o := range opts {
				u := o
				if x.Exists() {
					u = x.Unify(o)
				}
				if u.Err() != nil {
					continue
				}
				if len(next) == maxBranches {
					return nil, false
				}
				next = append(next, u)
			}
		}
		combos = next
	}
	return combos, split
}

// schemaAt is the schema under sel, or a value that does not exist when there
// is none or it is in error, so a broken schema declares nothing.
func schemaAt(schema cue.Value, sel cue.Selector) cue.Value {
	v := schema.LookupPath(cue.MakePath(sel))
	if v.Err() != nil {
		return cue.Value{}
	}
	return v
}

// listElemSchema is the schema of a list's i-th element. Once values are
// unified in, the list is concrete and has no element pattern left.
func listElemSchema(list cue.Value, i int) cue.Value {
	if v := schemaAt(list, cue.Index(i)); v.Exists() {
		return v
	}
	return schemaAt(list, cue.AnyIndex)
}

func undeclaredError(undeclared []string) error {
	sort.Strings(undeclared)
	return fmt.Errorf("undeclared parameters: %s", strings.Join(undeclared, ","))
}

// validateTraitParams rejects trait properties that their TraitDefinition's
// parameter stanza does not declare.
func validateTraitParams(ctxData velaprocess.ContextData, wl *Component, app *Appfile) error {
	for _, tr := range wl.Traits {
		if tr.CapabilityCategory != types.CUECategory || tr.FullTemplate == nil || len(tr.Params) == 0 {
			continue
		}
		ctx := validationContext(ctxData, wl)
		ctx.PushData(velaprocess.ContextComponentName, wl.Name)
		ctx.PushData(velaprocess.ContextComponentType, wl.Type)
		ctx.PushData(velaprocess.ContextTraitType, tr.Name)
		baseCtx, err := ctx.BaseContextFile()
		if err != nil {
			return errors.WithStack(err)
		}
		templateStr, _ := upgrade.EnsureCueVersionCompatibility(tr.Template, tr.Name, upgrade.TraitKind, upgrade.TemplateAreaMain)
		if view := app.PolicyContext; view != nil {
			if len(tr.FullTemplate.Ancestors) > 0 {
				baseCtx += "\n" + view.SourceWithoutImports()
			} else {
				imports, custom := view.Source()
				templateStr = withImports(templateStr, imports)
				baseCtx += "\n" + custom
			}
		}
		baseCtx += contextCustomPlaceholders(templateStr)

		schemaOf := func(extra string) (cue.Value, error) {
			return parameterSchema(ctx.GetCtx(), tr.Name, tr.FullTemplate.Ancestors, inherit.TraitSurface,
				strings.Join([]string{templateStr, extra}, "\n"), baseCtx)
		}
		undeclared, err := undeclaredParams(schemaOf, tr.Params)
		if err != nil {
			klog.V(4).Infof("component %q: trait %q: skipping undeclared parameter check: %v", wl.Name, tr.Name, err)
			continue
		}
		if len(undeclared) > 0 {
			return errors.WithMessagef(undeclaredError(undeclared), "component %q: trait %q", wl.Name, tr.Name)
		}
	}
	return nil
}

// parameterSchema reads the parameter declaration a component or trait is
// judged against.
func parameterSchema(ctx context.Context, name string, ancestors []inherit.Level, s inherit.Surface, templateStr, baseCtx string) (cue.Value, error) {
	if len(ancestors) == 0 {
		// Reading the parameter needs no provider to run.
		root, err := velacuex.WorkloadCompilerFor(ctx).CompileStringWithOptions(ctx, strings.Join([]string{
			renderTemplate(templateStr),
			baseCtx,
		}, "\n"), cuex.DisableResolveProviderFunctions{})
		if err != nil {
			return cue.Value{}, err
		}
		return root.LookupPath(value.FieldPath(velaprocess.ParameterFieldName)), nil
	}
	root, err := inherit.SchemaValue(ctx, inherit.Level{Name: name, Template: templateStr}, baseCtx, s, compileSchemaLevel)
	if err != nil {
		return cue.Value{}, err
	}
	return root.LookupPath(value.FieldPath(velaprocess.ParameterFieldName)), nil
}
