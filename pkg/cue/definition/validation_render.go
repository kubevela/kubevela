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

package definition

import (
	"context"

	"cuelang.org/go/cue"
	"github.com/kubevela/workflow/pkg/cue/model"
	"github.com/kubevela/workflow/pkg/cue/process"
)

// Ported from #7389 on master, where the marker is sources.WithTypeOnly. This
// branch has no source typing, so it keeps only the pruning: admission renders a
// template before anything it reads at run time exists (context.custom is filled
// by policies that have not run yet), and the engine hands each rendered
// resource to the next template as JSON, which an unknowable leaf cannot survive.

// validationRenderKey marks a render as admission's rather than a real one.
type validationRenderKey struct{}

// WithValidationRender marks ctx as an admission render, so the resources it
// renders are pruned of what is not knowable yet before a trait is handed them.
func WithValidationRender(ctx context.Context) context.Context {
	return context.WithValue(ctx, validationRenderKey{}, true)
}

// isValidationRender reports whether this render is admission's.
func isValidationRender(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	on, _ := ctx.Value(validationRenderKey{}).(bool)
	return on
}

// concreteForRender makes a validation's rendered resource marshalable. Every
// resource here is handed to the next template through the context as JSON,
// which an unknowable leaf cannot survive. A real render has nothing to prune.
func concreteForRender(ctx process.Context, v cue.Value) cue.Value {
	if !isValidationRender(ctx.GetCtx()) {
		return v
	}
	pruned, _ := concreteForValidation(v)
	return pruned
}

// repruneBase prunes a base that a patch has just made non-concrete again, and
// puts the result back so the next trait can be handed it as JSON.
func repruneBase(ctx process.Context, base model.Instance) error {
	if !isValidationRender(ctx.GetCtx()) {
		return nil
	}
	pruned, changed := concreteForValidation(base.Value())
	if !changed {
		return nil
	}
	next, err := model.NewBase(pruned)
	if err != nil {
		return err
	}
	return ctx.SetBase(next)
}

// repruneAuxiliary does the same for the i'th auxiliary. Unifying it with its
// pruned self would keep the open leaf, so the instance is replaced; Output
// hands back the context's own slice, which is what makes the replacement stick.
func repruneAuxiliary(ctx process.Context, auxiliaries []process.Auxiliary, i int) error {
	if !isValidationRender(ctx.GetCtx()) {
		return nil
	}
	pruned, changed := concreteForValidation(auxiliaries[i].Ins.Value())
	if !changed {
		return nil
	}
	next, err := model.NewOther(pruned)
	if err != nil {
		return err
	}
	auxiliaries[i].Ins = next
	return nil
}

// concreteForValidation makes a validation's render marshalable: a component's
// output becomes the base its traits render against, and the engine passes that
// as JSON, which an unknowable leaf cannot survive.
//
// Those leaves are left out rather than zeroed. A trait patches the base by
// unification, and a zero value conflicts with every literal it might patch in,
// which would refuse an Application that renders fine. An absent field unifies
// with anything.
func concreteForValidation(v cue.Value) (cue.Value, bool) {
	pruned, changed := pruneIncomplete(v)
	if !changed {
		return v, false
	}
	if pruned == any(dropped) {
		// Nothing at the top level is knowable: an empty list for a list and an
		// empty object otherwise, so that what the caller marshals is marshalable.
		if v.IncompleteKind() == cue.ListKind {
			pruned = []any{}
		} else {
			pruned = map[string]any{}
		}
	}
	out := v.Context().Encode(pruned)
	if out.Err() != nil {
		return v, false
	}
	return out, true
}

// dropped marks a leaf that carries no value worth passing on. A sentinel and
// not nil, because nil is what a CUE null decodes to.
type droppedLeaf struct{}

var dropped = droppedLeaf{}

func pruneIncomplete(v cue.Value) (any, bool) {
	switch v.IncompleteKind() {
	case cue.StructKind:
		iter, err := v.Fields()
		if err != nil {
			return map[string]any{}, false
		}
		out := map[string]any{}
		changed := false
		for iter.Next() {
			sel := iter.Selector()
			if !sel.IsString() {
				continue
			}
			child, childChanged := pruneIncomplete(iter.Value())
			if child == any(dropped) {
				changed = true
				continue
			}
			out[sel.Unquoted()] = child
			changed = changed || childChanged
		}
		return out, changed
	case cue.ListKind:
		iter, err := v.List()
		if err != nil {
			return []any{}, false
		}
		out := []any{}
		changed := false
		for iter.Next() {
			child, childChanged := pruneIncomplete(iter.Value())
			if child == any(dropped) {
				// A list unifies by position and cannot lose an element without
				// moving the rest, so one unknowable element takes the whole
				// list. A stand-in would conflict with whatever a trait patches
				// at that index, which is what leaving it out avoids.
				return dropped, true
			}
			out = append(out, child)
			changed = changed || childChanged
		}
		return out, changed
	default:
		// A scalar, handled below.
	}
	if v.IsConcrete() {
		var decoded any
		if err := v.Decode(&decoded); err == nil {
			return decoded, false
		}
	}
	return dropped, true
}
