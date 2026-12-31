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

package schema

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/getkin/kin-openapi/openapi3"
)

// DescribeParameters turns a definition's CUE template into the JSON Schema of
// its parameter block. It generates the schema the way the controller does
// when it publishes definition schema ConfigMaps: the source generator first,
// and CUE's OpenAPI encoder only for a template that generator cannot read.
// The encoder alone rejects a list with a minimum size, such as
// `list.MinItems(1) & [...string]`, and drops a maximum size.
//
// The warning is not empty when the generator failed and the schema came from
// the encoder: the caller reports it, so a reader knows the schema may lack
// what the encoder drops.
func DescribeParameters(ctx context.Context, template string) (params map[string]any, required []string, sch *openapi3.Schema, warning string, err error) {
	if strings.TrimSpace(template) == "" {
		return map[string]any{}, []string{}, nil, "", nil
	}
	ps, genErr := GenerateParameterSchemas(ctx, template)
	switch {
	case genErr == nil && ps.OpenAPI != nil:
		sch = ps.OpenAPI
	default:
		if sch, err = ParsePropertiesToSchema(ctx, template); err != nil {
			return nil, nil, nil, "", err
		}
		warning = encoderWarning(genErr, sch)
	}
	raw, err := json.Marshal(sch)
	if err != nil {
		return nil, nil, nil, "", err
	}
	params = map[string]any{}
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, nil, nil, "", err
	}
	return params, MustSupply(sch), sch, warning, nil
}

// encoderWarning is the warning for a schema that CUE's OpenAPI encoder
// produced because the generator could not. It is empty for a schema with no
// parameters, which has no limits to lose.
func encoderWarning(genErr error, sch *openapi3.Schema) string {
	if sch == nil || len(sch.Properties) == 0 {
		return ""
	}
	reason := "it produced no schema"
	if genErr != nil {
		reason = firstLine(genErr.Error())
	}
	return fmt.Sprintf("the parameter schema was produced by CUE's OpenAPI encoder, because the schema generator could not read the template (%s); list size limits may be missing from it", reason)
}

// firstLine keeps a warning to one line when an error spans several.
func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

// MustSupply lists the fields of an object schema a user has to provide. CUE marks
// every non-optional field required, including fields with a default, so the
// schema's own required list over-reports; a field with a default is dropped.
func MustSupply(sch *openapi3.Schema) []string {
	required := []string{}
	for _, name := range sch.Required {
		if prop, ok := sch.Properties[name]; ok && prop.Value != nil && prop.Value.Default != nil {
			continue
		}
		required = append(required, name)
	}
	return required
}
