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

package defkit

import (
	"fmt"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/yaml"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/definition/cachekey"
	"github.com/oam-dev/kubevela/pkg/definition/defkit/placement"
)

// StaleFailurePolicy is what a source does when a refresh fails and only a
// stale value is cached.
type StaleFailurePolicy string

const (
	// StaleUseStale serves the stale value.
	StaleUseStale StaleFailurePolicy = "use-stale"
	// StaleFail fails the read.
	StaleFail StaleFailurePolicy = "fail"
)

// SourceDefinition represents a KubeVela SourceDefinition: a value fetched
// once, cached, and read by Applications through the fields its schema declares.
//
//	defkit.NewSource("configmap-local").
//	    WithImports("vela/kube").
//	    Schema(defkit.Map("data").Of(defkit.ParamTypeString)).
//	    StorageTTL("5m").
//	    OnStaleFailure(defkit.StaleUseStale).
//	    Params(defkit.String("name")).
//	    TemplateBody(`_cm: kube.#Get & {...}
//	output: data: _cm.$returns.data`)
type SourceDefinition struct {
	baseDefinition
	labels         map[string]string
	schema         []Param
	storageTTL     string
	onStaleFailure StaleFailurePolicy
	templateBody   string
}

// NewSource creates a new SourceDefinition builder.
func NewSource(name string) *SourceDefinition {
	return &SourceDefinition{
		baseDefinition: baseDefinition{
			name:   name,
			params: make([]Param, 0),
		},
	}
}

// Description sets the source description.
func (s *SourceDefinition) Description(desc string) *SourceDefinition {
	s.setDescription(desc)
	return s
}

// Labels sets metadata labels on the source definition.
func (s *SourceDefinition) Labels(labels map[string]string) *SourceDefinition {
	s.labels = labels
	return s
}

// GetLabels returns the source's metadata labels, lifecycle marks included.
func (s *SourceDefinition) GetLabels() map[string]string { return s.withLifecycleLabels(s.labels) }

// Annotations sets metadata annotations on the source definition.
func (s *SourceDefinition) Annotations(annotations map[string]string) *SourceDefinition {
	s.setAnnotations(annotations)
	return s
}

// Version sets the semantic version of the source definition.
func (s *SourceDefinition) Version(v string) *SourceDefinition {
	s.setVersion(v)
	return s
}

// Deprecated marks the source deprecated: a new use is refused unless the
// Application opts in.
func (s *SourceDefinition) Deprecated() *SourceDefinition {
	s.markDeprecated()
	return s
}

// Params adds parameter definitions, the input an Application passes to the source.
func (s *SourceDefinition) Params(params ...Param) *SourceDefinition {
	s.addParams(params...)
	return s
}

// Param adds a single parameter definition.
func (s *SourceDefinition) Param(param Param) *SourceDefinition {
	s.addParams(param)
	return s
}

// Schema adds fields to the schema: block, the fields of the resolved output an
// Application may read. Admission checks every read against it and the resolver
// checks the output against it, so a source must declare at least one field.
func (s *SourceDefinition) Schema(fields ...Param) *SourceDefinition {
	s.schema = append(s.schema, fields...)
	return s
}

// GetSchema returns the schema fields.
func (s *SourceDefinition) GetSchema() []Param { return s.schema }

// StorageTTL sets how long a resolved value stays fresh, as a Go duration such as "5m".
func (s *SourceDefinition) StorageTTL(ttl string) *SourceDefinition {
	s.storageTTL = ttl
	return s
}

// GetStorageTTL returns the storage TTL.
func (s *SourceDefinition) GetStorageTTL() string { return s.storageTTL }

// OnStaleFailure sets what a read does when a refresh fails and only a stale value is cached.
func (s *SourceDefinition) OnStaleFailure(policy StaleFailurePolicy) *SourceDefinition {
	s.onStaleFailure = policy
	return s
}

// GetOnStaleFailure returns the stale failure policy.
func (s *SourceDefinition) GetOnStaleFailure() StaleFailurePolicy { return s.onStaleFailure }

// TemplateBody sets the CUE that fetches the value and sets output, written
// inside template: after the parameter block. Give it at zero indentation.
func (s *SourceDefinition) TemplateBody(body string) *SourceDefinition {
	s.templateBody = body
	return s
}

// GetTemplateBody returns the raw fetch CUE.
func (s *SourceDefinition) GetTemplateBody() string { return s.templateBody }

// RawCUE sets the whole definition as CUE, replacing everything the builder writes.
func (s *SourceDefinition) RawCUE(cue string) *SourceDefinition {
	s.setRawCUE(cue)
	return s
}

// Helper adds a helper type definition, written at the top of the template.
func (s *SourceDefinition) Helper(name string, param Param) *SourceDefinition {
	s.addHelper(name, param)
	return s
}

// WithImports adds CUE imports, such as "vela/kube" for the fetch.
func (s *SourceDefinition) WithImports(imports ...string) *SourceDefinition {
	s.addImports(imports...)
	return s
}

// RunOn adds placement conditions specifying which clusters this source should run on.
func (s *SourceDefinition) RunOn(conditions ...placement.Condition) *SourceDefinition {
	s.addRunOn(conditions...)
	return s
}

// NotRunOn adds placement conditions specifying which clusters this source should NOT run on.
func (s *SourceDefinition) NotRunOn(conditions ...placement.Condition) *SourceDefinition {
	s.addNotRunOn(conditions...)
	return s
}

// RestrictNamespaces limits the definition to namespaces matching any of the
// names or path.Match globs. With RestrictNamespaceSelector, matching either is enough.
func (s *SourceDefinition) RestrictNamespaces(namespaces ...string) *SourceDefinition {
	s.addRestrictNamespaces(namespaces...)
	return s
}

// RestrictNamespaceSelector limits the definition to namespaces matching the
// selector. With RestrictNamespaces, matching either is enough.
func (s *SourceDefinition) RestrictNamespaceSelector(selector *metav1.LabelSelector) *SourceDefinition {
	s.setRestrictNamespaceSelector(selector)
	return s
}

// DefName implements Definition.DefName.
func (s *SourceDefinition) DefName() string { return s.GetName() }

// DefType implements Definition.DefType.
func (s *SourceDefinition) DefType() DefinitionType { return DefinitionTypeSource }

// validateDefinition refuses what the SourceDefinition webhook and the
// resolver would refuse. Raw CUE is taken as written.
func (s *SourceDefinition) validateDefinition() error {
	if s.HasRawCUE() {
		return nil
	}
	if len(s.schema) == 0 {
		return fmt.Errorf("a source must declare at least one schema field")
	}
	if s.storageTTL != "" {
		ttl, err := time.ParseDuration(s.storageTTL)
		if err != nil {
			return fmt.Errorf("storageTTL %q: %w", s.storageTTL, err)
		}
		if ttl <= 0 {
			return fmt.Errorf("storageTTL %q is not positive", s.storageTTL)
		}
	}
	switch s.onStaleFailure {
	case "", StaleUseStale, StaleFail:
	default:
		return fmt.Errorf("onStaleFailure %q: expected %q or %q", s.onStaleFailure, StaleUseStale, StaleFail)
	}
	return nil
}

// ToCue generates the complete CUE definition string for this source.
func (s *SourceDefinition) ToCue() string {
	if s.HasRawCUE() {
		return s.mustRawCUEWithSettings(s.rawCUEAttributes())
	}
	return NewSourceCUEGenerator().GenerateFullDefinition(s)
}

// checkRawCUE reports builder settings that conflict with the raw CUE.
func (s *SourceDefinition) checkRawCUE() error {
	if !s.HasRawCUE() {
		return nil
	}
	_, err := s.rawCUEWithSettings(s.rawCUEAttributes())
	return err
}

// ToYAML generates the Kubernetes YAML representation of the SourceDefinition,
// with the cache key generated into its template as `vela def apply` does.
func (s *SourceDefinition) ToYAML() ([]byte, error) {
	cr, err := definitionObject(v1beta1.SourceDefinitionKind, s.ToCue())
	if err != nil {
		return nil, err
	}
	spec := cr["spec"].(map[string]any)
	cueSchematic := spec["schematic"].(map[string]any)["cue"].(map[string]any)
	stamped, rules, err := cachekey.Stamp(s.GetName(), cueSchematic["template"].(string))
	if err != nil {
		return nil, fmt.Errorf("deriving the cache key for SourceDefinition %s: %w", s.GetName(), err)
	}
	cueSchematic["template"] = stamped
	annotations := cr["metadata"].(map[string]any)["annotations"].(map[string]string)
	annotations[cachekey.RulesAnnotation] = rules.Hash
	annotations[cachekey.RulesVersionAnnotation] = rules.Version

	if s.GetVersion() != "" {
		spec["version"] = s.GetVersion()
	}
	setRestrictionsSpec(spec, s.GetRestrictions())
	return yaml.Marshal(cr)
}

// --- SourceCUEGenerator ---

// SourceCUEGenerator generates CUE definitions for sources.
type SourceCUEGenerator struct {
	indent string
}

// NewSourceCUEGenerator creates a new source CUE generator.
func NewSourceCUEGenerator() *SourceCUEGenerator {
	return &SourceCUEGenerator{indent: "\t"}
}

// imports returns the WithImports set, then the ones the schema and
// parameters need that are not already present.
func (g *SourceCUEGenerator) imports(s *SourceDefinition) []string {
	scan := NewCUEGenerator()
	for _, param := range append(append([]Param{}, s.GetParams()...), s.schema...) {
		scan.collectImportsFromValue(param)
		scan.collectImportsFromParamValidators(param)
	}
	for _, param := range helperParams(s.GetHelperDefinitions()) {
		scan.collectImportsFromValue(param)
		scan.collectImportsFromParamValidators(param)
	}
	return mergeImports(s.GetImports(), scan.imports)
}

// GenerateFullDefinition generates the complete CUE definition for a source.
func (g *SourceCUEGenerator) GenerateFullDefinition(s *SourceDefinition) string {
	var sb strings.Builder

	if imports := g.imports(s); len(imports) > 0 {
		sb.WriteString("import (\n")
		for _, imp := range imports {
			sb.WriteString(fmt.Sprintf("\t%q\n", imp))
		}
		sb.WriteString(")\n\n")
	}

	sb.WriteString(fmt.Sprintf("%s: {\n", cueLabel(s.GetName())))
	sb.WriteString(fmt.Sprintf("%stype: \"source\"\n", g.indent))
	g.writeStringMap(&sb, "annotations", s.GetAnnotations())
	g.writeStringMap(&sb, "labels", s.GetLabels())
	sb.WriteString(fmt.Sprintf("%sdescription: %q\n", g.indent, s.GetDescription()))
	if s.GetVersion() != "" || s.GetRestrictions() != nil {
		indent := strings.Repeat(g.indent, 2)
		sb.WriteString(fmt.Sprintf("%sattributes: {\n", g.indent))
		writeVersion(&sb, s.GetVersion(), indent)
		writeRestrictions(&sb, s.GetRestrictions(), indent)
		sb.WriteString(fmt.Sprintf("%s}\n", g.indent))
	}
	sb.WriteString("}\n\n")

	sb.WriteString(g.GenerateTemplate(s))
	return sb.String()
}

func (g *SourceCUEGenerator) writeStringMap(sb *strings.Builder, field string, m map[string]string) {
	if len(m) == 0 {
		sb.WriteString(fmt.Sprintf("%s%s: {}\n", g.indent, field))
		return
	}
	sb.WriteString(fmt.Sprintf("%s%s: {\n", g.indent, field))
	for _, k := range sortedKeys(m) {
		sb.WriteString(fmt.Sprintf("%s\t%q: %q\n", g.indent, k, m[k]))
	}
	sb.WriteString(fmt.Sprintf("%s}\n", g.indent))
}

// GenerateTemplate generates the template block for a source: helpers,
// schema, storage, parameter, then the fetch.
func (g *SourceCUEGenerator) GenerateTemplate(s *SourceDefinition) string {
	var sb strings.Builder
	sb.WriteString("template: {\n")

	gen := NewCUEGenerator().forHelpers(s.GetHelperDefinitions())
	for _, helperDef := range s.GetHelperDefinitions() {
		gen.WriteHelperDefinition(&sb, helperDef, 1)
	}

	sb.WriteString(fmt.Sprintf("%sschema: {\n", g.indent))
	for _, field := range s.schema {
		gen.writeParam(&sb, field, 2)
	}
	sb.WriteString(fmt.Sprintf("%s}\n", g.indent))

	if s.storageTTL != "" || s.onStaleFailure != "" {
		sb.WriteString(fmt.Sprintf("\n%sstorage: {\n", g.indent))
		if s.storageTTL != "" {
			sb.WriteString(fmt.Sprintf("%s%sstorageTTL:     %q\n", g.indent, g.indent, s.storageTTL))
		}
		if s.onStaleFailure != "" {
			sb.WriteString(fmt.Sprintf("%s%sonStaleFailure: %q\n", g.indent, g.indent, string(s.onStaleFailure)))
		}
		sb.WriteString(fmt.Sprintf("%s}\n", g.indent))
	}

	sb.WriteString(fmt.Sprintf("\n%sparameter: {\n", g.indent))
	for _, param := range s.GetParams() {
		gen.writeParam(&sb, param, 2)
	}
	sb.WriteString(fmt.Sprintf("%s}\n", g.indent))

	if body := strings.TrimSpace(s.templateBody); body != "" {
		sb.WriteString("\n")
		for _, line := range strings.Split(body, "\n") {
			if strings.TrimSpace(line) == "" {
				sb.WriteString("\n")
				continue
			}
			sb.WriteString(g.indent + line + "\n")
		}
	}

	sb.WriteString("}\n")
	return sb.String()
}
