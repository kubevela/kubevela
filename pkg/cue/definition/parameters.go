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
	"encoding/json"
	"fmt"
	"strings"

	"cuelang.org/go/cue"
	cueerrors "cuelang.org/go/cue/errors"
	upstreamcuex "github.com/kubevela/pkg/cue/cuex"
	"github.com/kubevela/workflow/pkg/cue/model/value"
	"github.com/kubevela/workflow/pkg/cue/process"
	"github.com/pkg/errors"

	velacuex "github.com/oam-dev/kubevela/pkg/cue/cuex"
	velaprocess "github.com/oam-dev/kubevela/pkg/cue/process"
	"github.com/oam-dev/kubevela/pkg/cue/upgrade"
)

// ParameterValidator checks properties against a definition's parameter
// block without rendering the rest of its template.
type ParameterValidator interface {
	ValidateParameters(ctx process.Context, abstractTemplate string, params interface{}) error
}

var _ ParameterValidator = &traitDef{}

// ValidateParameters checks params against the trait's own parameter block.
// It is for traits admission cannot render, such as PostDispatch ones that read
// the live workload: context is left open and provider functions are not run.
// A template that does not compile on its own is left to the render.
func (td *traitDef) ValidateParameters(ctx process.Context, abstractTemplate string, params interface{}) error {
	abstractTemplate, _ = upgrade.EnsureCueVersionCompatibility(abstractTemplate, td.name, upgrade.TraitKind, upgrade.TemplateAreaMain)
	paramFile, err := td.paramFile(params)
	if err != nil {
		return err
	}
	val, _ := velacuex.WorkloadCompiler.Get().CompileStringWithOptions(ctx.GetCtx(),
		abstractTemplate+"\n"+paramFile+"\ncontext: _\n", upstreamcuex.DisableResolveProviderFunctions{})
	paramVal := val.LookupPath(value.FieldPath(velaprocess.ParameterFieldName))
	if !paramVal.Exists() {
		return nil
	}
	var paramErrs cueerrors.Error
	for _, e := range cueerrors.Errors(paramVal.Validate(cue.Concrete(false))) {
		if strings.HasPrefix(e.Error(), velaprocess.ParameterFieldName+".") {
			paramErrs = cueerrors.Append(paramErrs, e)
		}
	}
	if paramErrs == nil {
		return nil
	}
	return FormatCUEError(paramErrs, "validation failed for", "trait", td.name)
}

// paramFile returns params as the trait's parameter field, or "" when there
// are none.
func (td *traitDef) paramFile(params interface{}) (string, error) {
	if params == nil {
		return "", nil
	}
	bt, err := json.Marshal(params)
	if err != nil {
		return "", errors.WithMessagef(err, "marshal parameter of trait %s", td.name)
	}
	if string(bt) == "null" {
		return "", nil
	}
	return fmt.Sprintf("%s: %s\n", velaprocess.ParameterFieldName, bt), nil
}
