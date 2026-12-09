/*
Copyright 2025 The KubeVela Authors.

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

package defkit

import (
	"fmt"
	"sort"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/yaml"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/definition/defkit/placement"
)

// PolicyDefinition represents a KubeVela PolicyDefinition.
// Policies define application-level behaviors such as topology (where to deploy),
// override (how to customize components), and health (how to check application health).
type PolicyDefinition struct {
	baseDefinition                              // embedded common fields and methods
	policyTemplate    func(tpl *PolicyTemplate) // template function for policy logic (type-specific)
	labels            map[string]string
	manageHealthCheck bool
	scope             v1beta1.PolicyScope
	global            bool
	priority          *int32
	ctxSchema         []Param
	ctxSchemaClosed   bool
}

// PolicyTemplate provides the building context for policy templates.
// Policies typically just define parameters and let the vela runtime handle the logic.
type PolicyTemplate struct {
	// Policies usually don't have output resources, but may have computed values
	computedFields map[string]Value
	// enabled and output are only honoured on an Application-scoped policy
	enabled Condition
	output  *PolicyOutput
}

// NewPolicy creates a new PolicyDefinition builder.
func NewPolicy(name string) *PolicyDefinition {
	return &PolicyDefinition{
		baseDefinition: baseDefinition{
			name:   name,
			params: make([]Param, 0),
		},
	}
}

// Description sets the policy description.
func (p *PolicyDefinition) Description(desc string) *PolicyDefinition {
	p.setDescription(desc)
	return p
}

// Params adds multiple parameter definitions to the policy.
func (p *PolicyDefinition) Params(params ...Param) *PolicyDefinition {
	p.addParams(params...)
	return p
}

// Param adds a single parameter definition to the policy.
// This provides a more fluent API when adding parameters one at a time.
func (p *PolicyDefinition) Param(param Param) *PolicyDefinition {
	p.addParams(param)
	return p
}

// Template sets the template function for the policy.
// Most policies only need parameters, but this allows for computed values.
func (p *PolicyDefinition) Template(fn func(tpl *PolicyTemplate)) *PolicyDefinition {
	p.policyTemplate = fn
	return p
}

// RawCUE sets raw CUE for complex policy definitions that don't fit the builder pattern.
func (p *PolicyDefinition) RawCUE(cue string) *PolicyDefinition {
	p.setRawCUE(cue)
	return p
}

// Helper adds a helper type definition using fluent API.
// The param defines the schema for the helper type.
// Example:
//
//	Helper("RuleSelector", defkit.Struct("selector").Fields(...))
func (p *PolicyDefinition) Helper(name string, param Param) *PolicyDefinition {
	p.addHelper(name, param)
	return p
}

// Note: GetHelperDefinitions() is inherited from baseDefinition

// WithImports adds CUE imports to the policy definition.
func (p *PolicyDefinition) WithImports(imports ...string) *PolicyDefinition {
	p.addImports(imports...)
	return p
}

// CustomStatus sets the custom status CUE expression for the policy.
// This provides status visibility in the application status.
func (p *PolicyDefinition) CustomStatus(expr string) *PolicyDefinition {
	p.setCustomStatus(expr)
	return p
}

// HealthPolicy sets the health policy CUE expression for the policy.
// This defines how the policy's health is determined.
func (p *PolicyDefinition) HealthPolicy(expr string) *PolicyDefinition {
	p.setHealthPolicy(expr)
	return p
}

// HealthPolicyExpr sets the health policy using a composable HealthExpression.
func (p *PolicyDefinition) HealthPolicyExpr(expr HealthExpression) *PolicyDefinition {
	p.setHealthPolicyExpr(expr)
	return p
}

// StatusDetails sets the status details CUE expression for the policy.
func (p *PolicyDefinition) StatusDetails(details string) *PolicyDefinition {
	p.setStatusDetails(details)
	return p
}

// Annotations sets metadata annotations on the policy definition.
func (p *PolicyDefinition) Annotations(annotations map[string]string) *PolicyDefinition {
	p.setAnnotations(annotations)
	return p
}

// Version sets the version string for the policy definition.
func (p *PolicyDefinition) Version(v string) *PolicyDefinition {
	p.setVersion(v)
	return p
}

// Labels sets metadata labels for the policy definition.
func (p *PolicyDefinition) Labels(labels map[string]string) *PolicyDefinition {
	p.labels = labels
	return p
}

// GetLabels returns the policy's metadata labels, lifecycle marks included.
func (p *PolicyDefinition) GetLabels() map[string]string { return p.withLifecycleLabels(p.labels) }

// Deprecated marks the policy deprecated: a new use is refused unless the
// Application opts in.
func (p *PolicyDefinition) Deprecated() *PolicyDefinition {
	p.markDeprecated()
	return p
}

// ManageHealthCheck marks this policy as managing health checks.
func (p *PolicyDefinition) ManageHealthCheck() *PolicyDefinition {
	p.manageHealthCheck = true
	return p
}

// IsManageHealthCheck returns whether this policy manages health checks.
func (p *PolicyDefinition) IsManageHealthCheck() bool { return p.manageHealthCheck }

// RunOn adds placement conditions specifying which clusters this policy should run on.
// Use the placement package's fluent API to build conditions.
//
// Example:
//
//	defkit.NewPolicy("eks-topology").
//	    RunOn(placement.Label("provider").Eq("aws"))
//
// Multiple RunOn calls are combined with AND semantics (all conditions must match).
func (p *PolicyDefinition) RunOn(conditions ...placement.Condition) *PolicyDefinition {
	p.addRunOn(conditions...)
	return p
}

// NotRunOn adds placement conditions specifying which clusters this policy should NOT run on.
// Use the placement package's fluent API to build conditions.
//
// Example:
//
//	defkit.NewPolicy("no-vclusters").
//	    NotRunOn(placement.Label("cluster-type").Eq("vcluster"))
//
// If any NotRunOn condition matches, the policy is ineligible for that cluster.
func (p *PolicyDefinition) NotRunOn(conditions ...placement.Condition) *PolicyDefinition {
	p.addNotRunOn(conditions...)
	return p
}

// RestrictNamespaces limits the definition to namespaces matching any of the
// names or path.Match globs. With RestrictNamespaceSelector, matching either is enough.
func (p *PolicyDefinition) RestrictNamespaces(namespaces ...string) *PolicyDefinition {
	p.addRestrictNamespaces(namespaces...)
	return p
}

// RestrictNamespaceSelector limits the definition to namespaces matching the
// selector. With RestrictNamespaces, matching either is enough.
func (p *PolicyDefinition) RestrictNamespaceSelector(selector *metav1.LabelSelector) *PolicyDefinition {
	p.setRestrictNamespaceSelector(selector)
	return p
}

// DefName implements Definition.DefName.
func (p *PolicyDefinition) DefName() string { return p.GetName() }

// DefType implements Definition.DefType.
func (p *PolicyDefinition) DefType() DefinitionType { return DefinitionTypePolicy }

// Note: GetName(), GetDescription(), GetParams(), GetHelperDefinitions(),
// GetRawCUE(), GetImports(), GetCustomStatus(), GetHealthPolicy()
// are all inherited from baseDefinition

// ToCue generates the complete CUE definition string for this policy.
func (p *PolicyDefinition) ToCue() string {
	// If raw CUE is set, use it with the name from NewPolicy() taking precedence
	if p.HasRawCUE() {
		return p.mustRawCUEWithSettings(p.rawCUESettings())
	}

	gen := NewPolicyCUEGenerator()
	if len(p.GetImports()) > 0 {
		gen.WithImports(p.GetImports()...)
	}
	return gen.GenerateFullDefinition(p)
}

// rawCUESettings lists the builder settings a raw-CUE policy must carry.
func (p *PolicyDefinition) rawCUESettings() []rawCUEAttribute {
	attrs := p.rawCUEAttributes()
	if p.scope != "" {
		attrs = append(attrs, rawCUEAttribute{key: "scope", value: string(p.scope)})
	}
	if p.global {
		attrs = append(attrs, rawCUEAttribute{key: "global", value: true})
	}
	if p.priority != nil {
		attrs = append(attrs, rawCUEAttribute{key: "priority", value: *p.priority})
	}
	if p.manageHealthCheck {
		attrs = append(attrs, rawCUEAttribute{key: "manageHealthCheck", value: true})
	}
	return attrs
}

// checkRawCUE reports builder settings that conflict with the raw CUE.
func (p *PolicyDefinition) checkRawCUE() error {
	if !p.HasRawCUE() {
		return nil
	}
	_, err := p.rawCUEWithSettings(p.rawCUESettings())
	return err
}

// ToYAML generates the Kubernetes YAML representation of the PolicyDefinition.
func (p *PolicyDefinition) ToYAML() ([]byte, error) {
	cr, err := definitionObject("PolicyDefinition", p.ToCue())
	if err != nil {
		return nil, err
	}

	if p.manageHealthCheck {
		cr["spec"].(map[string]any)["manageHealthCheck"] = true
	}
	if p.scope != "" {
		cr["spec"].(map[string]any)["scope"] = string(p.scope)
	}
	if p.global {
		cr["spec"].(map[string]any)["global"] = true
	}
	if p.priority != nil {
		cr["spec"].(map[string]any)["priority"] = *p.priority
	}

	if p.GetVersion() != "" {
		cr["spec"].(map[string]any)["version"] = p.GetVersion()
	}

	setRestrictionsSpec(cr["spec"].(map[string]any), p.GetRestrictions())

	return yaml.Marshal(cr)
}

// --- PolicyTemplate methods ---

// NewPolicyTemplate creates a new policy template.
func NewPolicyTemplate() *PolicyTemplate {
	return &PolicyTemplate{
		computedFields: make(map[string]Value),
	}
}

// Set sets a computed field value.
func (pt *PolicyTemplate) Set(name string, value Value) *PolicyTemplate {
	pt.computedFields[name] = value
	return pt
}

// GetComputedFields returns all computed fields.
func (pt *PolicyTemplate) GetComputedFields() map[string]Value {
	return pt.computedFields
}

// --- PolicyCUEGenerator ---

// PolicyCUEGenerator generates CUE definitions for policies.
type PolicyCUEGenerator struct {
	indent  string
	imports []string
}

// NewPolicyCUEGenerator creates a new policy CUE generator.
func NewPolicyCUEGenerator() *PolicyCUEGenerator {
	return &PolicyCUEGenerator{
		indent:  "\t",
		imports: []string{},
	}
}

// WithImports adds CUE imports.
func (g *PolicyCUEGenerator) WithImports(imports ...string) *PolicyCUEGenerator {
	g.imports = append(g.imports, imports...)
	return g
}

// detectRequiredImports returns the CUE standard library imports the policy's
// values declare via the ImportRequirer interface, so that a parameter or
// context schema field such as String("team").MinLen(3) (strings.MinRunes)
// pulls "strings" without the policy author calling WithImports. Computed
// fields are scanned in name order, so the import block is stable.
//
// The detected imports are returned rather than added to g.imports, so a
// reused generator does not carry one policy's imports into the next.
func (g *PolicyCUEGenerator) detectRequiredImports(p *PolicyDefinition) []string {
	scan := NewCUEGenerator()
	params := append(append([]Param{}, p.GetParams()...), p.ctxSchema...)
	for _, param := range append(params, helperParams(p.GetHelperDefinitions())...) {
		scan.collectImportsFromValue(param)
		scan.collectImportsFromParamValidators(param)
	}
	if p.policyTemplate != nil {
		pt := NewPolicyTemplate()
		p.policyTemplate(pt)
		fields := pt.GetComputedFields()
		for _, name := range sortedKeys(fields) {
			scan.collectImportsFromValue(fields[name])
		}
		scan.collectImportsFromValue(pt.enabled)
		if pt.output != nil {
			scan.collectImportsFromResource(pt.output.res)
		}
	}
	return scan.imports
}

// mergedImports returns the imports to emit for p: the WithImports set first,
// then the ones detected for p that are not already present. g is left
// untouched.
func (g *PolicyCUEGenerator) mergedImports(p *PolicyDefinition) []string {
	return mergeImports(g.imports, g.detectRequiredImports(p))
}

// GenerateFullDefinition generates the complete CUE definition for a policy.
func (g *PolicyCUEGenerator) GenerateFullDefinition(p *PolicyDefinition) string {
	// Explicit imports plus the ones auto-detected from this policy's
	// parameters and template. Kept in a local so nothing leaks into the next call.
	imports := g.mergedImports(p)

	var sb strings.Builder

	// Write imports if any
	if len(imports) > 0 {
		sb.WriteString("import (\n")
		for _, imp := range imports {
			sb.WriteString(fmt.Sprintf("\t%q\n", imp))
		}
		sb.WriteString(")\n\n")
	}

	// Write policy header - quote names with special characters
	name := p.GetName()
	if strings.ContainsAny(name, "-./") {
		name = fmt.Sprintf("%q", name)
	}
	sb.WriteString(fmt.Sprintf("%s: {\n", name))
	if p.GetAnnotations() != nil && len(p.GetAnnotations()) > 0 {
		annKeys := make([]string, 0, len(p.GetAnnotations()))
		for k := range p.GetAnnotations() {
			annKeys = append(annKeys, k)
		}
		sort.Strings(annKeys)
		sb.WriteString(fmt.Sprintf("%sannotations: {\n", g.indent))
		for _, k := range annKeys {
			sb.WriteString(fmt.Sprintf("%s\t%q: %q\n", g.indent, k, p.GetAnnotations()[k]))
		}
		sb.WriteString(fmt.Sprintf("%s}\n", g.indent))
	} else {
		sb.WriteString(fmt.Sprintf("%sannotations: {}\n", g.indent))
	}
	sb.WriteString(fmt.Sprintf("%sdescription: %q\n", g.indent, p.GetDescription()))
	if labels := p.GetLabels(); len(labels) > 0 {
		keys := make([]string, 0, len(labels))
		for k := range labels {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		sb.WriteString(fmt.Sprintf("%slabels: {\n", g.indent))
		for _, k := range keys {
			sb.WriteString(fmt.Sprintf("%s\t%q: %q\n", g.indent, k, labels[k]))
		}
		sb.WriteString(fmt.Sprintf("%s}\n", g.indent))
	} else {
		sb.WriteString(fmt.Sprintf("%slabels: {}\n", g.indent))
	}
	g.writeAttributes(&sb, p)
	sb.WriteString(fmt.Sprintf("%stype: \"policy\"\n", g.indent))
	sb.WriteString("}\n\n")

	// Write template section
	sb.WriteString(g.GenerateTemplate(p))

	return sb.String()
}

// writeAttributes writes the attributes block, which FromCUE copies into the spec.
func (g *PolicyCUEGenerator) writeAttributes(sb *strings.Builder, p *PolicyDefinition) {
	if p.GetVersion() == "" && !p.manageHealthCheck && p.GetRestrictions() == nil && p.scope == "" && p.priority == nil {
		sb.WriteString(fmt.Sprintf("%sattributes: {}\n", g.indent))
		return
	}
	indent := strings.Repeat(g.indent, 2)
	sb.WriteString(fmt.Sprintf("%sattributes: {\n", g.indent))
	writeVersion(sb, p.GetVersion(), indent)
	writeRestrictions(sb, p.GetRestrictions(), indent)
	writeAppScopeAttributes(sb, p, indent)
	if p.manageHealthCheck {
		sb.WriteString(fmt.Sprintf("%smanageHealthCheck: true\n", indent))
	}
	sb.WriteString(fmt.Sprintf("%s}\n", g.indent))
}

// GenerateTemplate generates the template block for a policy.
func (g *PolicyCUEGenerator) GenerateTemplate(p *PolicyDefinition) string {
	var sb strings.Builder
	sb.WriteString("template: {\n")

	gen := NewCUEGenerator().forHelpers(p.GetHelperDefinitions())

	// Generate helper type definitions (like #RuleSelector, #ApplyOnceStrategy)
	for _, helperDef := range p.GetHelperDefinitions() {
		gen.WriteHelperDefinition(&sb, helperDef, 1)
	}

	// Execute template function if provided
	if p.policyTemplate != nil {
		pt := NewPolicyTemplate()
		p.policyTemplate(pt)

		// Write computed fields
		for _, name := range sortedKeys(pt.GetComputedFields()) {
			val := pt.GetComputedFields()[name]
			sb.WriteString(fmt.Sprintf("%s%s: %s\n", g.indent, name, gen.valueToCUE(val)))
		}
		if pt.enabled != nil {
			sb.WriteString(fmt.Sprintf("%sconfig: enabled: %s\n", g.indent, gen.conditionToCUEValue(pt.enabled)))
		}
		if pt.output != nil {
			g.writePolicyOutput(&sb, gen, pt.output)
		}
	}
	g.writeCtxSchema(&sb, gen, p)

	// Generate parameter section
	sb.WriteString(g.generateParameterBlock(p, 1))

	if p.GetCustomStatus() != "" || p.GetHealthPolicy() != "" || p.GetStatusDetails() != "" {
		indent := g.indent
		innerIndent := g.indent + g.indent
		sb.WriteString(fmt.Sprintf("%sstatus: {\n", indent))
		if p.GetCustomStatus() != "" {
			sb.WriteString(fmt.Sprintf("%scustomStatus: #\"\"\"\n", innerIndent))
			for _, line := range strings.Split(p.GetCustomStatus(), "\n") {
				sb.WriteString(fmt.Sprintf("%s\t%s\n", innerIndent, line))
			}
			sb.WriteString(fmt.Sprintf("%s\t\"\"\"#\n", innerIndent))
		}
		if p.GetHealthPolicy() != "" {
			sb.WriteString(fmt.Sprintf("%shealthPolicy: #\"\"\"\n", innerIndent))
			for _, line := range strings.Split(p.GetHealthPolicy(), "\n") {
				sb.WriteString(fmt.Sprintf("%s\t%s\n", innerIndent, line))
			}
			sb.WriteString(fmt.Sprintf("%s\t\"\"\"#\n", innerIndent))
		}
		if p.GetStatusDetails() != "" {
			sb.WriteString(fmt.Sprintf("%sdetails: #\"\"\"\n", innerIndent))
			for _, line := range strings.Split(p.GetStatusDetails(), "\n") {
				sb.WriteString(fmt.Sprintf("%s\t%s\n", innerIndent, line))
			}
			sb.WriteString(fmt.Sprintf("%s\t\"\"\"#\n", innerIndent))
		}
		sb.WriteString(fmt.Sprintf("%s}\n", indent))
	}

	sb.WriteString("}\n")
	return sb.String()
}

// generateParameterBlock generates the parameter schema for the policy.
func (g *PolicyCUEGenerator) generateParameterBlock(p *PolicyDefinition, depth int) string {
	var sb strings.Builder
	indent := strings.Repeat(g.indent, depth)

	sb.WriteString(fmt.Sprintf("%sparameter: {\n", indent))

	gen := NewCUEGenerator().forHelpers(p.GetHelperDefinitions())
	for _, param := range p.GetParams() {
		gen.writeParam(&sb, param, depth+1)
	}

	sb.WriteString(fmt.Sprintf("%s}\n", indent))
	return sb.String()
}
