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

package credential

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"sort"
	"strings"

	celgo "github.com/google/cel-go/cel"
	celast "github.com/google/cel-go/common/ast"
	"k8s.io/apiextensions-apiserver/pkg/apis/apiextensions"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	structuralschema "k8s.io/apiextensions-apiserver/pkg/apiserver/schema"
	"k8s.io/apiextensions-apiserver/pkg/apiserver/schema/cel"
	"k8s.io/apiextensions-apiserver/pkg/apiserver/schema/cel/model"
	"k8s.io/apiextensions-apiserver/pkg/apiserver/validation"
	utiljson "k8s.io/apimachinery/pkg/util/json"
	"k8s.io/apimachinery/pkg/util/validation/field"
	celconfig "k8s.io/apiserver/pkg/apis/cel"
	"k8s.io/apiserver/pkg/cel/environment"
)

// CheckProviderConfig checks a provider config against the schema.json of a
// provider registration: an OpenAPI v3 schema with optional CEL rules
// (x-kubernetes-validations), checked the way the API server checks a custom
// resource. cluster-gateway and the provider SDK check it the same way.
//
// It reports two different failures separately, because they have different
// owners. schemaErr means the schema is unusable: that is the provider
// installer's problem and says nothing about the config. configErr means the
// config does not fit the schema: that is the SpokeCluster author's problem.
// Both are nil when the config fits.
//
// The schema fails closed: a keyword it would not enforce (an unknown key at
// any depth, a CEL rule under allOf, anyOf, oneOf or not, a CEL rule or
// message using oldSelf) is a schemaErr, never a silent pass.
//
// configErr names the failing fields and the error types but not their values,
// which may come from a Secret. The one text it keeps is a CEL rule's static
// message.
func CheckProviderConfig(schema, config []byte) (schemaErr, configErr error) {
	s, err := compileSchema(schema)
	if err != nil {
		return err, nil
	}
	return nil, s.validate(config)
}

type providerSchema struct {
	schema     validation.SchemaValidator
	structural *structuralschema.Structural
	cel        *cel.Validator
	// messages are the static messages of the CEL rules that have no
	// messageExpression: the only error detail that is known to hold no value.
	messages map[string]bool
}

func compileSchema(schemaJSON []byte) (*providerSchema, error) {
	var v1 apiextensionsv1.JSONSchemaProps
	if err := json.Unmarshal(schemaJSON, &v1); err != nil {
		return nil, fmt.Errorf("parse schema: %w", err)
	}
	var raw any
	if err := json.Unmarshal(schemaJSON, &raw); err != nil {
		return nil, fmt.Errorf("parse schema: %w", err)
	}
	if err := checkSchemaKeys(raw, field.NewPath("schema")); err != nil {
		return nil, err
	}
	if v1.Type != "object" {
		return nil, fmt.Errorf("schema root type must be object, got %q", v1.Type)
	}
	var props apiextensions.JSONSchemaProps
	if err := apiextensionsv1.Convert_v1_JSONSchemaProps_To_apiextensions_JSONSchemaProps(&v1, &props, nil); err != nil {
		return nil, fmt.Errorf("convert schema: %w", err)
	}
	sv, _, err := validation.NewSchemaValidator(&props)
	if err != nil {
		return nil, fmt.Errorf("build schema validator: %w", err)
	}
	structural, err := structuralschema.NewStructural(&props)
	if err != nil {
		return nil, fmt.Errorf("build structural schema: %w", err)
	}
	// cel.NewValidator keeps compile errors to itself until it runs, so
	// compile the rules here to fail on a broken one.
	messages := map[string]bool{}
	if err := compileRules(structural, field.NewPath("schema"), messages); err != nil {
		return nil, err
	}
	return &providerSchema{
		schema:     sv,
		structural: structural,
		cel:        cel.NewValidator(structural, false, celconfig.PerCallLimit),
		messages:   messages,
	}, nil
}

// compileRules compiles each node's CEL rules with isResourceRoot=false, as
// cel.NewValidator does, and collects the static rule messages into messages.
func compileRules(s *structuralschema.Structural, path *field.Path, messages map[string]bool) error {
	// The validator neither compiles nor runs rules under allOf, anyOf, oneOf
	// or not.
	if junctorHasRules(s.ValueValidation) {
		return fmt.Errorf("%s: x-kubernetes-validations under allOf, anyOf, oneOf or not are not supported", path)
	}
	results, err := cel.Compile(s, model.SchemaDeclType(s, false), celconfig.PerCallLimit,
		environment.MustBaseEnvSet(environment.DefaultCompatibilityVersion()), cel.NewExpressionsEnvLoader())
	if err != nil {
		return fmt.Errorf("%s: compile CEL rules: %w", path, err)
	}
	rulesPath := path.Child("x-kubernetes-validations")
	for i, r := range results {
		if r.Error != nil {
			return fmt.Errorf("%s: CEL rule %d: %s", rulesPath, i, r.Error.Detail)
		}
		if r.MessageExpressionError != nil {
			return fmt.Errorf("%s: CEL messageExpression %d: %s", rulesPath, i, r.MessageExpressionError.Detail)
		}
	}
	// There is never an old object here, so a rule using oldSelf would never run.
	for i, r := range s.XValidations {
		if usesOldSelf(r.Rule) || usesOldSelf(r.MessageExpression) {
			return fmt.Errorf("%s: CEL rule %d uses oldSelf, which is not supported", rulesPath, i)
		}
		if r.MessageExpression == "" && r.Message != "" {
			messages[r.Message] = true
		}
	}
	for _, k := range slices.Sorted(maps.Keys(s.Properties)) {
		p := s.Properties[k]
		if err := compileRules(&p, path.Child("properties", k), messages); err != nil {
			return err
		}
	}
	if s.Items != nil {
		if err := compileRules(s.Items, path.Child("items"), messages); err != nil {
			return err
		}
	}
	if s.AdditionalProperties != nil && s.AdditionalProperties.Structural != nil {
		return compileRules(s.AdditionalProperties.Structural, path.Child("additionalProperties"), messages)
	}
	return nil
}

// schemaKeys are the keys JSONSchemaProps knows; json.Unmarshal drops any
// other without a word.
var schemaKeys = func() map[string]bool {
	keys := map[string]bool{}
	t := reflect.TypeOf(apiextensionsv1.JSONSchemaProps{})
	for i := range t.NumField() {
		name, _, _ := strings.Cut(t.Field(i).Tag.Get("json"), ",")
		keys[name] = true
	}
	return keys
}()

// checkSchemaKeys rejects an unknown key in the schema v and in every schema
// nested in it. It walks the raw JSON because items, additionalProperties and
// the like decode with their own json.Unmarshal, which DisallowUnknownFields on
// the root would not reach.
func checkSchemaKeys(v any, path *field.Path) error {
	m, ok := v.(map[string]any)
	if !ok {
		return nil // a boolean or a list of names where a schema may also appear
	}
	for _, k := range slices.Sorted(maps.Keys(m)) {
		if !schemaKeys[k] {
			return fmt.Errorf("%s: unknown schema keyword %q", path, k)
		}
	}
	// Each of these holds a schema or a list of schemas.
	for _, k := range []string{"items", "additionalProperties", "additionalItems", "allOf", "anyOf", "oneOf", "not"} {
		if err := checkSchemaKeysIn(m[k], path.Child(k)); err != nil {
			return err
		}
	}
	// Each of these maps names to a schema (or, for dependencies, a list of names).
	for _, k := range []string{"properties", "patternProperties", "definitions", "dependencies"} {
		named, _ := m[k].(map[string]any)
		for _, name := range slices.Sorted(maps.Keys(named)) {
			if err := checkSchemaKeysIn(named[name], path.Child(k, name)); err != nil {
				return err
			}
		}
	}
	return nil
}

func checkSchemaKeysIn(v any, path *field.Path) error {
	list, ok := v.([]any)
	if !ok {
		return checkSchemaKeys(v, path)
	}
	for i, e := range list {
		if err := checkSchemaKeys(e, path.Index(i)); err != nil {
			return err
		}
	}
	return nil
}

// usesOldSelf reports whether a CEL expression refers to oldSelf. It is called
// only after the expression compiled.
func usesOldSelf(expr string) bool {
	if expr == "" {
		return false
	}
	ast, iss := parseEnv.Parse(expr)
	if iss.Err() != nil {
		return false
	}
	found := false
	celast.PreOrderVisit(ast.NativeRep().Expr(), celast.NewExprVisitor(func(e celast.Expr) {
		found = found || (e.Kind() == celast.IdentKind && e.AsIdent() == cel.OldScopedVarName)
	}))
	return found
}

var parseEnv = func() *celgo.Env {
	env, err := celgo.NewEnv()
	if err != nil {
		panic(err)
	}
	return env
}()

func junctorHasRules(v *structuralschema.ValueValidation) bool {
	if v == nil {
		return false
	}
	nested := slices.Concat(v.AllOf, v.AnyOf, v.OneOf)
	if v.Not != nil {
		nested = append(nested, *v.Not)
	}
	for i := range nested {
		if nestedHasRules(&nested[i]) {
			return true
		}
	}
	return false
}

func nestedHasRules(n *structuralschema.NestedValueValidation) bool {
	if n == nil {
		return false
	}
	if len(n.XValidations) > 0 || junctorHasRules(&n.ValueValidation) || nestedHasRules(n.Items) || nestedHasRules(n.AdditionalProperties) {
		return true
	}
	for k := range n.Properties {
		p := n.Properties[k]
		if nestedHasRules(&p) {
			return true
		}
	}
	return false
}

// forbiddenPropertySuffix ends the detail the schema validator gives for a key
// that additionalProperties: false does not allow, after ".<key>".
const forbiddenPropertySuffix = " in body is a forbidden property"

// validate checks config against the schema and then its CEL rules.
func (s *providerSchema) validate(config []byte) error {
	var obj any
	if err := utiljson.Unmarshal(config, &obj); err != nil {
		return fmt.Errorf("parse config: %w", err)
	}
	if _, ok := obj.(map[string]any); !ok {
		return errors.New("config must be a JSON object")
	}
	errs := validation.ValidateCustomResource(field.NewPath("config"), obj, s.schema)
	if len(errs) == 0 && s.cel != nil {
		errs, _ = s.cel.Validate(context.Background(), field.NewPath("config"), s.structural, obj, nil, celconfig.RuntimeCELCostBudget)
	}
	if len(errs) == 0 {
		return nil
	}
	// Each error as its field and type, sorted so the same config always
	// yields the same message. Detail is dropped, because a format error and an
	// evaluated messageExpression quote the value, except a static rule message.
	msgs := make([]string, 0, len(errs))
	for _, e := range errs {
		msg := e.Field + ": " + e.Type.String()
		switch {
		case s.messages[e.Detail]:
			msg += ": " + e.Detail
		case strings.HasSuffix(e.Detail, forbiddenPropertySuffix):
			// An unknown key is reported on its parent with the key in the detail.
			// The key is a name, not a value; it is the field path to report.
			msg = e.Field + strings.TrimSuffix(e.Detail, forbiddenPropertySuffix) + ": forbidden property"
		}
		msgs = append(msgs, msg)
	}
	sort.Strings(msgs)
	return errors.New(strings.Join(slices.Compact(msgs), "; "))
}
