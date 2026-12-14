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

package utils

import (
	"context"
	"encoding/json"
	"errors"

	"cuelang.org/go/cue"
	"github.com/kubevela/pkg/cue/cuex"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/definition/inherit"
	"github.com/oam-dev/kubevela/pkg/schema"
	"github.com/oam-dev/kubevela/pkg/workflow/providers"
)

// inheritedComponentSchema generates the published parameter schema of a
// ComponentDefinition that extends another.
//
// The generator compiles the whole template, and an extending definition does
// not compile on its own: `$super` is supplied by the chain. Its parameters are
// still its own, so nothing is read from the cluster to publish them.
func inheritedComponentSchema(ctx context.Context, cd *v1beta1.ComponentDefinition) ([]byte, error) {
	return inheritedSchema(ctx, cd.Name, cd.Spec.Schematic.CUE.Template, inherit.ComponentSurface)
}

// inheritedTraitSchema is inheritedComponentSchema for a TraitDefinition.
func inheritedTraitSchema(ctx context.Context, td *v1beta1.TraitDefinition) ([]byte, error) {
	return inheritedSchema(ctx, td.Name, td.Spec.Schematic.CUE.Template, inherit.TraitSurface)
}

// inheritedSchemas is inheritedSchema with the default UI schema beside it.
// It compiles with the generator's context stub, as GenerateParameterSchemas
// does. A definition the generator cannot read gets the CUE encoder's OpenAPI
// and no UI schema.
func inheritedSchemas(ctx context.Context, name, template string, surface inherit.Surface) ([]byte, []byte, error) {
	// Through the same flatten fallback as a definition that extends nothing, so one whose
	// conditions run past the generator's budget keeps its parameters listed.
	var compileErr error
	ps, err := schema.WithFlatFallback(template, func(template string) (*schema.ParameterSchemas, error) {
		marked := schema.InstrumentClauses(template)
		val, err := inherit.SchemaValue(ctx,
			inherit.Level{Name: name, Template: marked}, schema.SchemaContext, surface, schemaCompiler)
		if err != nil {
			if compileErr == nil {
				compileErr = err
			}
			return nil, err
		}
		return schema.GenerateParameterSchemasFromValueContext(ctx, val, marked)
	})
	if err == nil {
		logFlattened(name, ps)
		return marshalSchemas(ps)
	}
	if compileErr != nil && !errors.Is(err, schema.ErrSchemaBudget) {
		return nil, nil, compileErr
	}
	openAPI, err := inheritedSchema(ctx, name, template, surface)
	return openAPI, nil, err
}

func inheritedSchema(ctx context.Context, name, template string, surface inherit.Surface) ([]byte, error) {
	val, err := inherit.SchemaValue(ctx,
		inherit.Level{Name: name, Template: template}, schema.BaseTemplate, surface, schemaCompiler)
	if err != nil {
		return nil, err
	}
	s, err := schema.ParseValueToSchema(val)
	if err != nil {
		return nil, err
	}
	return json.Marshal(s)
}

// schemaCompiler matches what ParsePropertiesToSchema uses, so a schema is
// generated the same way whether or not the definition extends anything.
// Provider functions stay off: only the shape of `parameter` is being read.
func schemaCompiler(ctx context.Context, src string) (cue.Value, error) {
	// `parameter` is opened for the same reason the render path opens it: a
	// template compiled with nothing supplied must still yield its own
	// declaration rather than failing on the parameters it wanted.
	val, err := providers.DefaultCompiler.Get().CompileStringWithOptions(ctx, src+"\nparameter: _\n", cuex.DisableResolveProviderFunctions{})
	if err != nil {
		return val, err
	}
	return val, val.Err()
}
