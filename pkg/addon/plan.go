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

package addon

import (
	"context"
	"fmt"
	"maps"
	"strings"

	"github.com/oam-dev/kubevela/pkg/crate"
	"github.com/oam-dev/kubevela/pkg/cue/condition"
)

// Plan is what one enable or upgrade of an addon installs and requires, for
// the arguments it was given. The only values it carries are its crates'
// parameters, which RecordPlan leaves out, so it can be recorded where the
// arguments cannot.
type Plan struct {
	Addon   string `json:"addon"`
	Version string `json:"version"`
	// Scenarios are every scenario, and whether it holds.
	Scenarios map[string]bool `json:"scenarios,omitempty"`
	// PreviousScenarios are the scenarios the addon's most recent parameter
	// change came from.
	PreviousScenarios map[string]bool      `json:"previousScenarios,omitempty"`
	Requirements      []PlannedRequirement `json:"requirements,omitempty"`
	Dependencies      []PlannedDependency  `json:"dependencies,omitempty"`
	// Definitions are each definition metadata.cue names, by object name or
	// crate/line/name, and whether it is installed. A glob, crate/*/name or
	// crate/line/*, is expanded to the members it matches, except in a crate
	// the addon imports, which is expanded when that crate is fetched.
	Definitions map[string]bool      `json:"definitions,omitempty"`
	Crates      map[string]CratePlan `json:"crates,omitempty"`
	// UpgradeVersion is the version the upgrade rules compared, which the
	// next upgrade is checked from.
	UpgradeVersion string `json:"upgradeVersion,omitempty"`
}

// PlannedRequirement is a requirement that applies. From is
// metadata.yaml, or the metadata.cue entry it came from.
type PlannedRequirement struct {
	Vela         string   `json:"vela,omitempty"`
	Kubernetes   string   `json:"kubernetes,omitempty"`
	FeatureGates []string `json:"featureGates,omitempty"`
	From         string   `json:"from"`
	Scenarios    []string `json:"scenarios,omitempty"`
}

func (r PlannedRequirement) String() string {
	var parts []string
	if r.Vela != "" {
		parts = append(parts, "vela "+r.Vela)
	}
	if r.Kubernetes != "" {
		parts = append(parts, "kubernetes "+r.Kubernetes)
	}
	if len(r.FeatureGates) > 0 {
		parts = append(parts, "featureGates "+strings.Join(r.FeatureGates, ", "))
	}
	return strings.Join(parts, ", ") + " (" + r.From + ")"
}

// PlannedDependency is a dependency that applies.
type PlannedDependency struct {
	Name      string   `json:"name"`
	Version   string   `json:"version,omitempty"`
	From      string   `json:"from"`
	Scenarios []string `json:"scenarios,omitempty"`
}

func (d PlannedDependency) String() string {
	if d.Version == "" {
		return d.Name
	}
	return d.Name + " " + d.Version
}

// CratePlan narrows one crate: each line metadata.cue selects, and whether
// any of its scenarios holds. What it leaves out the crate decides. Its
// members are narrowed through Plan.Definitions, by crate/line/name.
type CratePlan struct {
	Lines map[string]bool `json:"lines,omitempty"`
	// Deprecated are the lines the plan leaves out that stay installed while
	// Applications use them, each with the <addon>@<version> that first left
	// it out.
	Deprecated map[string]string `json:"deprecated,omitempty"`
	// DeprecatedDefinitions are the members, keyed <line>/<name>, the plan
	// leaves out of a line that stay installed while Applications use them,
	// each with the <addon>@<version> that first left it out.
	DeprecatedDefinitions map[string]string `json:"deprecatedDefinitions,omitempty"`
	// Parameters are the values the addon passes the crate's parameters,
	// computed from the addon's.
	Parameters map[string]any `json:"parameters,omitempty"`
}

// PlanAddon plans an enable or upgrade without touching the cluster. The
// arguments are checked against the addon's parameters first; then each
// scenario is evaluated once, over the arguments.
func PlanAddon(ctx context.Context, pkg *InstallPackage, args map[string]any) (*Plan, error) {
	p := &Plan{Addon: pkg.Name, Version: pkg.Version}
	if err := checkArgs(pkg, args); err != nil {
		return nil, err
	}
	if sys := pkg.SystemRequirements; sys != nil && (sys.VelaVersion != "" || sys.KubernetesVersion != "") {
		p.Requirements = append(p.Requirements, PlannedRequirement{Vela: sys.VelaVersion, Kubernetes: sys.KubernetesVersion, From: MetadataFileName})
	}
	for _, d := range pkg.Dependencies {
		p.Dependencies = append(p.Dependencies, PlannedDependency{Name: d.Name, Version: d.Version, From: MetadataFileName})
	}
	c := pkg.Conditions
	if c == nil {
		return p, nil
	}

	in := condition.Inputs{Parameter: args}
	p.Scenarios = map[string]bool{}
	for _, name := range sortedKeys(c.Scenarios) {
		s := c.Scenarios[name]
		if s.cond == nil {
			return nil, fmt.Errorf("addon %s: scenario %s was not parsed from %s", pkg.Name, name, MetadataCUEFileName)
		}
		on, err := s.cond.Eval(ctx, in)
		if err != nil {
			return nil, fmt.Errorf("addon %s: %w", pkg.Name, err)
		}
		p.Scenarios[name] = on
	}
	applies := func(cond Conditional) bool {
		if len(cond.Scenarios) == 0 {
			return true
		}
		for _, s := range cond.Scenarios {
			if p.Scenarios[s] {
				return true
			}
		}
		return false
	}

	for _, r := range c.Requirements {
		if applies(r.Conditional) {
			p.Requirements = append(p.Requirements, PlannedRequirement{Vela: r.Vela, Kubernetes: r.Kubernetes, FeatureGates: r.FeatureGates, From: r.Path, Scenarios: r.Scenarios})
		}
	}
	for _, d := range c.Dependencies {
		if applies(d.Conditional) {
			p.Dependencies = append(p.Dependencies, PlannedDependency{Name: d.Name, Version: d.Version, From: d.Path, Scenarios: d.Scenarios})
		}
	}
	if len(c.Definitions) > 0 {
		shipped, err := shippedDefinitions(pkg)
		if err != nil {
			return nil, err
		}
		p.Definitions = map[string]bool{}
		for _, d := range c.Definitions {
			names, err := shipped.expand(pkg, d)
			if err != nil {
				return nil, err
			}
			for _, n := range names {
				p.Definitions[n] = applies(d.Conditional)
			}
		}
	}
	for _, name := range sortedKeys(c.Crates) {
		cp, err := planCrate(ctx, pkg, name, c.Crates[name], in, applies)
		if err != nil {
			return nil, err
		}
		if p.Crates == nil {
			p.Crates = map[string]CratePlan{}
		}
		p.Crates[name] = cp
	}
	return p, nil
}

// checkArgs refuses arguments the addon's parameters do not accept, before
// any condition reads them.
func checkArgs(pkg *InstallPackage, args map[string]any) error {
	if strings.TrimSpace(pkg.Parameters) == "" {
		return nil
	}
	schema, err := parameterSchema(pkg.Parameters)
	if err != nil {
		return fmt.Errorf("addon %s: parameter.cue: %w", pkg.Name, err)
	}
	if args == nil {
		args = map[string]any{}
	}
	if err := schema.Unify(condition.EncodeParameters(schema.Context(), args)).Validate(); err != nil {
		return fmt.Errorf("addon %s: %s", pkg.Name, condition.DescribeParameterError(err))
	}
	return nil
}

// planCrate resolves one crate's line selections and computes its
// parameters. An inline crate's lines and parameters are checked here; an
// imported crate's parameters by CheckImportedCrateParameters, which
// fetches it, and its lines when it is decided.
func planCrate(ctx context.Context, pkg *InstallPackage, name string, cc CrateConditions, in condition.Inputs, applies func(Conditional) bool) (CratePlan, error) {
	fail := func(format string, args ...any) error {
		return fmt.Errorf("addon %s: %s: %s", pkg.Name, MetadataCUEFileName, fmt.Sprintf(format, args...))
	}
	var inline *crate.Crate
	for _, c := range pkg.InlineCrates {
		if c.Name == name {
			inline = c
		}
	}
	if inline == nil {
		imported := false
		for _, imp := range pkg.Imports {
			imported = imported || imp.Crate == name
		}
		if !imported {
			return CratePlan{}, fail("crates.%s names a crate the addon neither ships nor imports", name)
		}
	}

	cp := CratePlan{}
	for _, l := range cc.Lines {
		if inline != nil {
			if _, ok := inline.Lines[l.APIVersion]; !ok {
				return CratePlan{}, fail("%s selects line %s, which crate %s does not have; it has %s",
					l.Path, l.APIVersion, name, strings.Join(sortedKeys(inline.Lines), ", "))
			}
		}
		if cp.Lines == nil {
			cp.Lines = map[string]bool{}
		}
		cp.Lines[l.APIVersion] = cp.Lines[l.APIVersion] || applies(l.Conditional)
	}
	if cc.values != nil {
		var err error
		if cp.Parameters, err = cc.values.Eval(ctx, in); err != nil {
			return CratePlan{}, fmt.Errorf("addon %s: %w", pkg.Name, err)
		}
		if inline != nil {
			if err := inline.CheckParameters(cp.Parameters); err != nil {
				return CratePlan{}, fmt.Errorf("addon %s: %w", pkg.Name, err)
			}
		}
	}
	return cp, nil
}

// shipped is every definition an addon ships, by the name metadata.cue
// uses: Form 3 for a crate member or crate-backed definition, the object
// name otherwise.
type shipped struct {
	names map[string]bool
	// form3 maps a crate-backed definition's object name to its Form 3 name.
	form3 map[string]string
}

func shippedDefinitions(pkg *InstallPackage) (*shipped, error) {
	s := &shipped{names: map[string]bool{}, form3: map[string]string{}}
	defs, err := RenderDefinitions(pkg, nil)
	if err != nil {
		return nil, fmt.Errorf("addon %s: %w", pkg.Name, err)
	}
	for _, d := range defs {
		name := definitionTypeName(d)
		s.names[name] = true
		if name != d.GetName() {
			s.form3[d.GetName()] = name
		}
	}
	for _, c := range pkg.InlineCrates {
		for _, line := range c.Lines {
			for _, d := range line.Definitions {
				if meta, ok := d["metadata"].(map[string]interface{}); ok {
					if n, ok := meta["name"].(string); ok {
						s.names[c.Name+"/"+line.APIVersion+"/"+n] = true
					}
				}
			}
		}
	}
	return s, nil
}

// expand resolves an entry to the definitions it selects.
func (s *shipped) expand(pkg *InstallPackage, d ConditionalDefinition) ([]string, error) {
	fail := func(format string, args ...any) error {
		return fmt.Errorf("addon %s: %s: %s names %s, %s", pkg.Name, MetadataCUEFileName, d.Path, d.Name, fmt.Sprintf(format, args...))
	}
	parts := strings.Split(d.Name, "/")
	if len(parts) == 3 && !s.shipsCrate(parts[0]) {
		for _, imp := range pkg.Imports {
			if imp.Crate == parts[0] {
				return []string{d.Name}, nil
			}
		}
	}
	if len(parts) == 3 && parts[1] == "*" {
		var names []string
		for _, n := range sortedKeys(s.names) {
			if p := strings.Split(n, "/"); len(p) == 3 && p[0] == parts[0] && p[2] == parts[2] {
				names = append(names, n)
			}
		}
		if len(names) == 0 {
			return nil, fail("which no line of crate %s defines", parts[0])
		}
		return names, nil
	}
	if len(parts) == 3 && parts[2] == "*" {
		var names []string
		lines := map[string]bool{}
		for _, n := range sortedKeys(s.names) {
			if p := strings.Split(n, "/"); len(p) == 3 && p[0] == parts[0] {
				lines[p[1]] = true
				if p[1] == parts[1] {
					names = append(names, n)
				}
			}
		}
		if len(names) == 0 {
			return nil, fail("a line crate %s does not have; it has %s", parts[0], strings.Join(sortedKeys(lines), ", "))
		}
		return names, nil
	}
	if s.names[d.Name] {
		return []string{d.Name}, nil
	}
	if f3, ok := s.form3[d.Name]; ok {
		return nil, fail("a crate-backed definition; name it %s", f3)
	}
	var hints []string
	for _, n := range sortedKeys(s.names) {
		if strings.HasSuffix(n, "/"+d.Name) {
			hints = append(hints, n)
		}
	}
	if len(hints) > 0 {
		return nil, fail("which the addon does not ship; crate members: %s", strings.Join(hints, ", "))
	}
	return nil, fail("which the addon does not ship")
}

func (s *shipped) shipsCrate(crateName string) bool {
	for n := range s.names {
		if strings.HasPrefix(n, crateName+"/") {
			return true
		}
	}
	return false
}

// CrateSelection is what the plan selects of one crate, as crate.Install
// takes it: lines by apiVersion, members by <line>/<name>, or */<name>. An
// unexpanded <line>/* selects its line, which is off when either it or the
// crate's lines turn it off. A deprecated line is selected.
func (p *Plan) CrateSelection(crateName string) (lines, members map[string]bool) {
	if p == nil {
		return nil, nil
	}
	if cp, ok := p.Crates[crateName]; ok && len(cp.Lines) > 0 {
		lines = maps.Clone(cp.Lines)
	}
	for name, on := range p.Definitions {
		rest, ok := strings.CutPrefix(name, crateName+"/")
		if !ok || strings.Count(rest, "/") != 1 {
			continue
		}
		if line, ok := strings.CutSuffix(rest, "/*"); ok {
			if lines == nil {
				lines = map[string]bool{}
			}
			if sel, named := lines[line]; !named || sel {
				lines[line] = on
			}
			continue
		}
		if members == nil {
			members = map[string]bool{}
		}
		members[rest] = on
	}
	for line := range p.CrateDeprecated(crateName) {
		if lines == nil {
			lines = map[string]bool{}
		}
		lines[line] = true
	}
	return lines, members
}

// CrateParameters is the values the plan passes one crate's parameters;
// nil when it passes none.
func (p *Plan) CrateParameters(crateName string) map[string]any {
	if p == nil || p.Crates[crateName].Parameters == nil {
		return nil
	}
	return maps.Clone(p.Crates[crateName].Parameters)
}

// CrateDeprecated is the lines of one crate the plan keeps deprecated, as
// crate.Install takes them.
func (p *Plan) CrateDeprecated(crateName string) map[string]string {
	if p == nil || len(p.Crates[crateName].Deprecated) == 0 {
		return nil
	}
	return maps.Clone(p.Crates[crateName].Deprecated)
}

// keepsCrateDefinitions reports a plan that keeps any crate line or member
// deprecated.
func (p *Plan) keepsCrateDefinitions() bool {
	for _, cp := range p.Crates {
		if len(cp.Deprecated) > 0 || len(cp.DeprecatedDefinitions) > 0 {
			return true
		}
	}
	return false
}

// CrateDeprecatedDefinitions is the members of one crate the plan keeps
// deprecated, keyed <line>/<name>, as crate.Install takes them.
func (p *Plan) CrateDeprecatedDefinitions(crateName string) map[string]string {
	if p == nil || len(p.Crates[crateName].DeprecatedDefinitions) == 0 {
		return nil
	}
	return maps.Clone(p.Crates[crateName].DeprecatedDefinitions)
}
