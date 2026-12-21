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
	"fmt"

	"cuelang.org/go/cue"
	upstreamcuex "github.com/kubevela/pkg/cue/cuex"
	"github.com/kubevela/workflow/pkg/cue/model/value"
	"github.com/kubevela/workflow/pkg/cue/process"
	"github.com/pkg/errors"

	velacuex "github.com/oam-dev/kubevela/pkg/cue/cuex"
	velaprocess "github.com/oam-dev/kubevela/pkg/cue/process"
	"github.com/oam-dev/kubevela/pkg/cue/upgrade"
	"github.com/oam-dev/kubevela/pkg/sources"
)

// ParameterValidator is an engine that can judge a definition's properties
// against its parameter declaration without rendering the rest of its template.
type ParameterValidator interface {
	ValidateParameters(ctx process.Context, abstractTemplate string, params interface{}) error
}

var _ ParameterValidator = &traitDef{}

// ValidateParameters judges params against the trait's own `parameter` block.
//
// It is for a trait admission cannot render: a PostDispatch trait may read the
// live workload (context.output) and its status, which do not exist until the
// component is dispatched. Its parameters do not need them, so they are checked
// here against `context: _` and nothing in the template is run: provider
// functions stay unresolved and `processing` is not evaluated
// (kubevela/kubevela#8085).
//
// A definition declares the parameters it takes rather than inheriting them,
// so the trait's own template is enough for one that extends another. When the
// template cannot be compiled on its own, nothing is judged here and the render
// in the controller reports what is wrong, as before.
func (td *traitDef) ValidateParameters(ctx process.Context, abstractTemplate string, params interface{}) error {
	abstractTemplate, _ = upgrade.EnsureCueVersionCompatibility(abstractTemplate, td.name, upgrade.TraitKind, upgrade.TemplateAreaMain)

	var paramFile string
	if params != nil {
		resolved, err := sources.ResolveSourceExpressions(ctx, params, sources.SurfaceTrait)
		if err != nil {
			return errors.WithMessagef(err, "resolve source expressions for trait %s", td.name)
		}
		bt, err := renderParams(ctx, params, resolved)
		if err != nil {
			return errors.WithMessagef(err, "marshal parameter of trait %s", td.name)
		}
		if bt != "null" {
			paramFile = fmt.Sprintf("%s: %s\n", velaprocess.ParameterFieldName, bt)
		}
	}

	src := abstractTemplate + "\n" + paramFile + "\ncontext: _\n"
	val, _ := velacuex.WorkloadCompilerFor(ctx.GetCtx()).CompileStringWithOptions(
		ctx.GetCtx(), src, upstreamcuex.DisableResolveProviderFunctions{})
	if !val.Exists() {
		return nil
	}
	paramVal := val.LookupPath(value.FieldPath(velaprocess.ParameterFieldName))
	if !paramVal.Exists() {
		return nil
	}
	paramErrs, _ := cueErrorMessages(paramVal.Validate(cue.Concrete(false)))
	if len(paramErrs) == 0 {
		return nil
	}
	return &ValidationError{Kind: "trait", Name: td.name, Parameter: paramErrs}
}
