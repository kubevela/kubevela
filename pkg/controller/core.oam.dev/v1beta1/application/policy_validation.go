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

package application

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/cuecontext"
	"cuelang.org/go/cue/parser"
	"cuelang.org/go/cue/token"
	"github.com/pkg/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	utilfeature "k8s.io/apiserver/pkg/util/feature"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/features"
	webhookutils "github.com/oam-dev/kubevela/pkg/webhook/utils"
)

// PolicyValidationResult contains validation errors and warnings
type PolicyValidationResult struct {
	Errors   []string
	Warnings []string
}

// IsValid returns true if there are no errors
func (r *PolicyValidationResult) IsValid() bool {
	return len(r.Errors) == 0
}

// ValidatePolicyDefinition validates a PolicyDefinition.
// cueTemplate and val are the effective (post-upgrade) template and its
// compiled cue.Value, computed once by the caller with
// webhookutils.CompilePolicyTemplate: this function and
// validateNoRequiredParameters both check against them rather than each
// compiling the template again. Neither is read when the policy has no CUE
// schematic, since that case is rejected before either is touched.
// Returns validation result with errors (blocking) and warnings (informational)
func ValidatePolicyDefinition(ctx context.Context, policy *v1beta1.PolicyDefinition, cueTemplate string, val cue.Value) *PolicyValidationResult {
	result := &PolicyValidationResult{
		Errors:   []string{},
		Warnings: []string{},
	}

	// Only validate if policy has a schematic
	if policy.Spec.Schematic == nil || policy.Spec.Schematic.CUE == nil {
		result.Errors = append(result.Errors, "policy must have a CUE schematic")
		return result
	}

	// Validate global policies have specific requirements
	if policy.Spec.Global {
		// No required parameters
		if err := validateNoRequiredParameters(ctx, policy, cueTemplate, val); err != nil {
			result.Errors = append(result.Errors, err.Error())
		}

		// Scope must be Application
		if policy.Spec.Scope != v1beta1.ApplicationScope {
			result.Errors = append(result.Errors,
				fmt.Sprintf("global policies must have scope='Application', found scope='%s'", policy.Spec.Scope))
		}

		// (Warning): Priority should be explicit
		if policy.Spec.Priority == 0 {
			result.Warnings = append(result.Warnings,
				"global policy should have explicit priority field (defaults to 0)")
		}

		// (Warning): Priority range recommendation
		if policy.Spec.Priority > 9999 {
			result.Warnings = append(result.Warnings,
				fmt.Sprintf("priority %d is unusually high",
					policy.Spec.Priority))
		}
	}

	// CUE syntax validation (output field structure is validated at render time).
	if err := webhookutils.ValidateCompiledCuexTemplate(val); err != nil {
		result.Errors = append(result.Errors, err.Error())
	} else if err := validateEnabledFieldType(cueTemplate); err != nil {
		result.Errors = append(result.Errors, err.Error())
	}

	if policy.Spec.Scope == v1beta1.ApplicationScope {
		errs, warnings := validateCtxSchema(cueTemplate)
		result.Errors = append(result.Errors, errs...)
		result.Warnings = append(result.Warnings, warnings...)
	}

	// Feature gate warnings — policy will be created but won't execute until the flag is enabled.
	if policy.Spec.Scope == v1beta1.ApplicationScope && !utilfeature.DefaultMutableFeatureGate.Enabled(features.EnableApplicationScopedPolicies) {
		result.Warnings = append(result.Warnings,
			"EnableApplicationScopedPolicies feature gate is disabled; this policy will not execute until it is enabled")
	}
	if policy.Spec.Global && !utilfeature.DefaultMutableFeatureGate.Enabled(features.EnableGlobalPolicies) {
		result.Warnings = append(result.Warnings,
			"EnableGlobalPolicies feature gate is disabled; this policy will not be auto-applied until it is enabled")
	}

	return result
}

// validateEnabledFieldType checks that the top-level 'enabled' field, if present, is of type bool.
// Uses the CUE AST to inspect the source without evaluation (no runtime context needed).
func validateEnabledFieldType(cueTemplate string) error {
	f, _ := parser.ParseFile("policy.cue", cueTemplate, parser.ParseComments)
	if f == nil {
		return nil // syntax errors already caught by ValidateCueTemplate
	}
	for _, decl := range f.Decls {
		field, ok := decl.(*ast.Field)
		if !ok {
			continue
		}
		label, _, err := ast.LabelName(field.Label)
		if err != nil || label != "enabled" {
			continue
		}
		// 'enabled' found — check its value expression
		if !isASTBoolExpr(field.Value) {
			return fmt.Errorf("'enabled' field must be of type bool, got a non-bool value")
		}
	}
	return nil
}

// isASTBoolExpr returns true if the AST expression is bool-typed:
// a bool literal (true/false), the identifier 'bool', or a disjunction of bool literals.
func isASTBoolExpr(expr ast.Expr) bool {
	switch e := expr.(type) {
	case *ast.BasicLit:
		return e.Kind == token.TRUE || e.Kind == token.FALSE
	case *ast.Ident:
		return e.Name == "bool"
	case *ast.BinaryExpr:
		// disjunction: true | false, bool | true, etc.
		if e.Op == token.OR {
			return isASTBoolExpr(e.X) && isASTBoolExpr(e.Y)
		}
	case *ast.UnaryExpr:
		// default marker: *true | bool
		return isASTBoolExpr(e.X)
	}
	return false
}

// contextCustomField is where policy output.ctx is read (context.custom).
const contextCustomField = "custom"

// policyContextFields are the context fields an Application-scoped policy render supplies: those
// newPolicyProcessContext sets, read from a render context with every field set, and custom,
// which a policy's output can add.
var policyContextFields = sync.OnceValues(func() (map[string]bool, error) {
	app := &v1beta1.Application{
		ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: "ns",
			Labels: map[string]string{"k": "v"}, Annotations: map[string]string{"k": "v"}},
		Spec: v1beta1.ApplicationSpec{
			Components: []common.ApplicationComponent{{Name: "c"}},
			Workflow:   &v1beta1.Workflow{},
			Policies:   []v1beta1.AppPolicy{{Name: "p"}},
		},
	}
	pCtx := newPolicyProcessContext(context.Background(), app, "app-v1", "p", "p",
		&v1beta1.PolicyVersionMetadata{DefinitionRevisionName: "p-v1", Revision: 1, RevisionHash: "h"})
	base, err := pCtx.BaseContextFile()
	if err != nil {
		return nil, err
	}
	fields, err := cuecontext.New().CompileString(base).LookupPath(cue.ParsePath("context")).Fields(cue.Optional(true))
	if err != nil {
		return nil, err
	}
	names := map[string]bool{contextCustomField: true}
	for fields.Next() {
		names[fields.Selector().Unquoted()] = true
	}
	return names, nil
})

// checkPolicyContextReads refuses a template that reads a context field a policy render does not
// supply (context.<name> or context["<name>"]). It reads the template's syntax only.
func checkPolicyContextReads(cueTemplate string) error {
	known, err := policyContextFields()
	if err != nil {
		return errors.Wrap(err, "failed to build the policy render context")
	}
	var unknown []string
	// A template that does not parse is left to the CUE validation, which reports it.
	if f, parseErr := parser.ParseFile("", cueTemplate); parseErr == nil {
		ast.Walk(f, func(n ast.Node) bool {
			name, ok := contextFieldRead(n)
			if ok && !known[name] {
				unknown = append(unknown, fmt.Sprintf("context.%s (%s)", name, n.Pos()))
			}
			return true
		}, nil)
	}
	if len(unknown) > 0 {
		return fmt.Errorf("the template reads context fields a policy render does not supply: %s", strings.Join(unknown, ", "))
	}
	return nil
}

// contextFieldRead returns the field of context that n selects, if n is context.<name> or
// context["<name>"].
func contextFieldRead(n ast.Node) (string, bool) {
	switch e := n.(type) {
	case *ast.SelectorExpr:
		if x, ok := e.X.(*ast.Ident); ok && x.Name == "context" {
			name, _, err := ast.LabelName(e.Sel)
			return name, err == nil
		}
	case *ast.IndexExpr:
		if x, ok := e.X.(*ast.Ident); ok && x.Name == "context" {
			if lit, ok := e.Index.(*ast.BasicLit); ok && lit.Kind == token.STRING {
				name, err := strconv.Unquote(lit.Value)
				return name, err == nil
			}
		}
	}
	return "", false
}

// validateNoRequiredParameters checks that all parameters have default values
// For global policies, ALL parameters must have defaults since users can't provide values.
// val is the already-compiled template. One that carries an error usually
// reads context, which only a render supplies, so the parameters are read from
// the template compiled with context opened instead. If that is still in error
// the policy is refused rather than skipped: a global policy whose parameters
// cannot be read cannot be shown to need none.
//
// Opened, context resolves any field, so the template's context reads are
// checked against the fields a render supplies first: a misspelt one would
// fail the render of every Application the policy applies to.
func validateNoRequiredParameters(ctx context.Context, policy *v1beta1.PolicyDefinition, cueTemplate string, val cue.Value) error {
	if val.Err() != nil {
		if policy.Spec.Scope == v1beta1.ApplicationScope {
			if err := checkPolicyContextReads(cueTemplate); err != nil {
				return err
			}
		}
		opened, err := webhookutils.CompileOpenPolicyTemplate(ctx, policy.Spec.Scope, policy.Namespace, cueTemplate)
		if err == nil {
			err = opened.Err()
		}
		if err != nil {
			return errors.Wrap(err, "failed to compile CUE template")
		}
		val = opened
	}

	paramField := val.LookupPath(cue.ParsePath("parameter"))
	if !paramField.Exists() {
		return nil
	}

	fields, err := paramField.Fields(cue.All())
	if err != nil {
		return errors.Wrap(err, "failed to inspect parameter fields")
	}

	var paramsWithoutDefaults []string
	for fields.Next() {
		fieldInfo := fields.Selector()
		fieldValue := fields.Value()
		_, hasDefault := fieldValue.Default()
		if !hasDefault {
			paramsWithoutDefaults = append(paramsWithoutDefaults, fieldInfo.String())
		}
	}

	if len(paramsWithoutDefaults) > 0 {
		return fmt.Errorf("global policy '%s' cannot have parameters without default values. Found parameters without defaults: %v. "+
			"Global policies are auto-applied without user input, so all parameters must have default values using '*'. "+
			"Example: envName: *\"production\" | string",
			policy.Name, paramsWithoutDefaults)
	}

	return nil
}
