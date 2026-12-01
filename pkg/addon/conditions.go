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
	"fmt"
	"sort"
	"strings"

	"cuelang.org/go/cue/literal"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/cuecontext"
	"cuelang.org/go/cue/format"
	"cuelang.org/go/cue/parser"
	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/oam-dev/kubevela/pkg/crate/naming"
	"github.com/oam-dev/kubevela/pkg/cue/condition"
)

// MetadataCUEFileName is the optional file beside metadata.yaml that names
// an addon's scenarios and what each one installs or requires.
const MetadataCUEFileName = "metadata.cue"

// maxMetadataCUESize bounds metadata.cue, which is parsed for every listing.
const maxMetadataCUESize = 64 << 10

// Conditions are an addon's metadata.cue: its scenarios, and the entries that
// apply only in some of them.
type Conditions struct {
	// Scenarios are named conditions over the parameters.
	Scenarios    map[string]Scenario        `json:"scenarios,omitempty"`
	Dependencies []ConditionalDependency    `json:"dependencies,omitempty"`
	Requirements []ConditionalRequirement   `json:"requirements,omitempty"`
	Definitions  []ConditionalDefinition    `json:"definitions,omitempty"`
	Crates       map[string]CrateConditions `json:"crates,omitempty"`
	// Upgrades are the version changes an upgrade may make; nil allows all.
	Upgrades *UpgradeRules `json:"upgrades,omitempty"`
}

// Scenario is one way the addon can be enabled, such as "installed with
// Flux". When is its condition as written.
type Scenario struct {
	// Label names a listed scenario.
	Label       string `json:"label,omitempty"`
	Description string `json:"description,omitempty"`
	When        string `json:"when"`
	// Hidden scenarios combine others; docs and forms list their entries
	// under the scenarios they read, not on their own.
	Hidden bool `json:"hidden,omitempty"`
	// Qualifier is what a hidden scenario says of the entries it adds, as
	// "with a Gateway the addon installs".
	Qualifier string           `json:"qualifier,omitempty"`
	Example   *ScenarioExample `json:"example,omitempty"`
	// Reads is what When reads, so a form can place the scenario under the
	// parameters it depends on.
	Reads condition.Reads `json:"reads"`

	cond *condition.Expression
}

// Title is how people read the scenario: a listed one's label, a hidden
// one's qualifier.
func (s Scenario) Title() string {
	if s.Hidden {
		return s.Qualifier
	}
	return s.Label
}

// ScenarioExample is a parameter set under which the scenario holds. Lint
// checks it; nothing installs from it.
type ScenarioExample struct {
	Parameter map[string]any `json:"parameter,omitempty"`
}

// Conditional is what every entry carries: where it was written and the
// scenarios it applies in. No scenarios means it always applies.
type Conditional struct {
	Path      string   `json:"path"`
	Scenarios []string `json:"scenarios,omitempty"`
}

// ConditionalDependency is a dependencies entry.
type ConditionalDependency struct {
	Dependency  `json:",inline"`
	Conditional `json:",inline"`
}

// ConditionalRequirement is a requirements entry: a KubeVela or
// Kubernetes version range, or vela-core feature gates that must be on.
type ConditionalRequirement struct {
	Vela         string   `json:"vela,omitempty"`
	Kubernetes   string   `json:"kubernetes,omitempty"`
	FeatureGates []string `json:"featureGates,omitempty"`
	Conditional  `json:",inline"`
}

// ConditionalDefinition is a definitions entry. Its name is a definition's
// object name, or a crate member's crate/line/name, where the line may be
// * for that member in every line of the crate that has it.
type ConditionalDefinition struct {
	Name        string `json:"name"`
	Conditional `json:",inline"`
}

// ConditionalLine selects a crate's API line.
type ConditionalLine struct {
	APIVersion  string `json:"apiVersion"`
	Conditional `json:",inline"`
}

// CrateConditions narrow one crate's lines and give its parameters.
type CrateConditions struct {
	Lines []ConditionalLine `json:"lines,omitempty"`
	// Parameters is the crate's parameters as written, a struct whose values
	// may read the addon's parameters.
	Parameters string `json:"parameters,omitempty"`
	// Reads is what Parameters reads.
	Reads condition.Reads `json:"reads,omitempty"`
	// values is Parameters parsed, nil when there are none.
	values *condition.Values
}

// metadataYAMLFields are what only metadata.yaml may set, because it is all
// an older KubeVela reads.
var metadataYAMLFields = map[string]bool{
	"name": true, "version": true, "description": true, "icon": true, "url": true, "tags": true,
	"uxPlugins": true, "deployTo": true, "needNamespace": true, "invisible": true, "annotations": true,
}

type failFunc func(format string, args ...any) error

// ParseConditions reads metadata.cue without evaluating anything. Only a
// scenario's when and the values of a crate's parameters are expressions;
// they may read parameter, checked against parameterSrc (the addon's
// parameter file). Everything else is static data.
func ParseConditions(addonName, src, parameterSrc string) (*Conditions, error) {
	fail := func(format string, args ...any) error {
		return fmt.Errorf("addon %s: %s: %s", addonName, MetadataCUEFileName, fmt.Sprintf(format, args...))
	}
	if len(src) > maxMetadataCUESize {
		return nil, fmt.Errorf("addon %s: %s is larger than %d bytes", addonName, MetadataCUEFileName, maxMetadataCUESize)
	}
	f, err := parser.ParseFile(MetadataCUEFileName, src)
	if err != nil {
		return nil, fmt.Errorf("addon %s: %w", addonName, err)
	}
	if len(f.Imports) > 0 {
		return nil, fail("imports are not allowed")
	}
	if p := findIf(f.Decls, ""); p != "" {
		return nil, fail("%s: conditions are written as scenarios; name one with scenario", p)
	}
	whens := takeWhens(f)
	crateParams := takeCrateParameters(f)
	versionPath, err := takeUpgradeVersion(f)
	if err != nil {
		return nil, fail("%v", err)
	}
	static, err := format.Node(f)
	if err != nil {
		return nil, fail("%v", err)
	}
	data := map[string]any{}
	v := cuecontext.New().CompileBytes(static)
	if err := v.Decode(&data); err != nil {
		return nil, fail("only scenarios.<name>.when and crates.<name>.parameters may be expressions: %v", err)
	}
	if err := checkBlocks(data, fail); err != nil {
		return nil, err
	}

	c := &Conditions{}
	schema, err := parameterSchema(parameterSrc)
	if err != nil {
		return nil, fail("parameter.cue: %v", err)
	}
	scope := condition.Scope{Roots: []string{condition.RootParameter}, Parameters: &schema}
	if c.Scenarios, err = readScenarios(addonName, data, whens, scope, fail); err != nil {
		return nil, err
	}
	if err := c.readEntries(data, fail); err != nil {
		return nil, err
	}
	if err := c.readCrateParameters(addonName, crateParams, scope); err != nil {
		return nil, err
	}
	if versionPath != nil && !schema.LookupPath(cueParameterPath(versionPath)).Exists() {
		return nil, fail("upgrades.version: parameter.%s is not declared in parameter.cue", strings.Join(versionPath, "."))
	}
	if c.Upgrades, err = readUpgrades(data, versionPath, fail); err != nil {
		return nil, err
	}
	return c, nil
}

func cueParameterPath(path []string) cue.Path {
	sel := make([]cue.Selector, len(path))
	for i, p := range path {
		sel[i] = cue.Str(p)
	}
	return cue.MakePath(sel...)
}

// takeUpgradeVersion removes upgrades.version from f and returns the
// parameter path it names, or nil when there is none.
func takeUpgradeVersion(f *ast.File) ([]string, error) {
	for _, d := range f.Decls {
		fd, ok := d.(*ast.Field)
		if !ok || labelOf(fd.Label) != "upgrades" {
			continue
		}
		st, ok := fd.Value.(*ast.StructLit)
		if !ok {
			return nil, nil
		}
		for i, el := range st.Elts {
			vf, ok := el.(*ast.Field)
			if !ok || labelOf(vf.Label) != "version" {
				continue
			}
			var path []string
			expr := vf.Value
			for {
				sel, ok := expr.(*ast.SelectorExpr)
				if !ok {
					break
				}
				path = append([]string{labelOf(sel.Sel)}, path...)
				expr = sel.X
			}
			if id, ok := expr.(*ast.Ident); !ok || id.Name != "parameter" || len(path) == 0 {
				return nil, fmt.Errorf("upgrades.version names a parameter, such as parameter.version")
			}
			st.Elts = append(st.Elts[:i], st.Elts[i+1:]...)
			return path, nil
		}
	}
	return nil, nil
}

// findIf returns the path of the first field named if, which scenarios
// replace, or "".
func findIf(decls []ast.Decl, prefix string) string {
	for _, d := range decls {
		fd, ok := d.(*ast.Field)
		if !ok {
			continue
		}
		path := joinPath(prefix, labelOf(fd.Label))
		if labelOf(fd.Label) == "if" {
			return path
		}
		if p := findIfIn(fd.Value, path); p != "" {
			return p
		}
	}
	return ""
}

func findIfIn(v ast.Expr, path string) string {
	switch x := v.(type) {
	case *ast.StructLit:
		return findIf(x.Elts, path)
	case *ast.ListLit:
		for i, el := range x.Elts {
			if p := findIfIn(el, fmt.Sprintf("%s[%d]", path, i)); p != "" {
				return p
			}
		}
	}
	return ""
}

// takeWhens removes every scenarios.<name>.when from f and returns each as
// the expression it was written as, so what is left is static.
// takeCrateParameters removes each crates.<name>.parameters from f, the
// other place metadata.cue holds expressions, and returns them by crate.
func takeCrateParameters(f *ast.File) map[string]ast.Expr {
	params := map[string]ast.Expr{}
	for _, d := range f.Decls {
		fd, ok := d.(*ast.Field)
		if !ok || labelOf(fd.Label) != "crates" {
			continue
		}
		st, ok := fd.Value.(*ast.StructLit)
		if !ok {
			continue
		}
		for _, cd := range st.Elts {
			cf, ok := cd.(*ast.Field)
			if !ok {
				continue
			}
			body, ok := cf.Value.(*ast.StructLit)
			if !ok {
				continue
			}
			var kept []ast.Decl
			for _, el := range body.Elts {
				if pf, ok := el.(*ast.Field); ok && labelOf(pf.Label) == "parameters" {
					params[labelOf(cf.Label)] = pf.Value
					continue
				}
				kept = append(kept, el)
			}
			body.Elts = kept
		}
	}
	return params
}

// readCrateParameters parses each crate's parameters against scope, as a
// scenario's when is.
func (c *Conditions) readCrateParameters(addonName string, params map[string]ast.Expr, scope condition.Scope) error {
	for _, name := range sortedKeys(params) {
		src, err := format.Node(params[name])
		if err != nil {
			return fmt.Errorf("addon %s: %s: crates.%s.parameters: %w", addonName, MetadataCUEFileName, name, err)
		}
		v, err := condition.ParseValues(MetadataCUEFileName+": crates."+name, string(src), scope)
		if err != nil {
			return fmt.Errorf("addon %s: %w", addonName, err)
		}
		if c.Crates == nil {
			c.Crates = map[string]CrateConditions{}
		}
		cc := c.Crates[name]
		cc.Parameters, cc.Reads, cc.values = v.Source, v.Reads, v
		c.Crates[name] = cc
	}
	return nil
}

func takeWhens(f *ast.File) map[string]ast.Expr {
	whens := map[string]ast.Expr{}
	for _, d := range f.Decls {
		fd, ok := d.(*ast.Field)
		if !ok || labelOf(fd.Label) != "scenarios" {
			continue
		}
		st, ok := fd.Value.(*ast.StructLit)
		if !ok {
			continue
		}
		for _, sd := range st.Elts {
			sf, ok := sd.(*ast.Field)
			if !ok {
				continue
			}
			body, ok := sf.Value.(*ast.StructLit)
			if !ok {
				continue
			}
			var kept []ast.Decl
			for _, el := range body.Elts {
				if wf, ok := el.(*ast.Field); ok && labelOf(wf.Label) == "when" {
					whens[labelOf(sf.Label)] = wf.Value
					continue
				}
				kept = append(kept, el)
			}
			body.Elts = kept
		}
	}
	return whens
}

// checkBlocks refuses anything at the top of the file that metadata.cue does
// not hold.
func checkBlocks(data map[string]any, fail failFunc) error {
	for _, k := range sortedKeys(data) {
		switch {
		case metadataYAMLFields[k]:
			return fail("%s belongs in metadata.yaml", k)
		case k == "system":
			return fail("system belongs in metadata.yaml; a requirement for some scenarios is written requirements: [{vela?, kubernetes?, featureGates?, scenario?}]")
		case k == "scenarios" || k == "dependencies" || k == "requirements" || k == "definitions" || k == "crates" || k == "upgrades":
		default:
			return fail("%s is not a metadata.cue field", k)
		}
	}
	return nil
}

func readScenarios(addonName string, data map[string]any, whens map[string]ast.Expr, scope condition.Scope, fail failFunc) (map[string]Scenario, error) {
	raw, ok := data["scenarios"].(map[string]any)
	if data["scenarios"] != nil && !ok {
		return nil, fail("scenarios must be a struct of scenario names")
	}
	out := map[string]Scenario{}
	for _, name := range sortedKeys(raw) {
		path := "scenarios." + name
		if errs := validation.IsDNS1123Label(name); len(errs) > 0 {
			return nil, fail("%s: a scenario name must be a DNS label: %s", path, strings.Join(errs, "; "))
		}
		m, ok := raw[name].(map[string]any)
		if !ok {
			return nil, fail("%s must be a struct", path)
		}
		var s Scenario
		for _, k := range sortedKeys(m) {
			var ok bool
			switch k {
			case "label":
				s.Label, ok = m[k].(string)
			case "description":
				s.Description, ok = m[k].(string)
			case "hidden":
				s.Hidden, ok = m[k].(bool)
			case "qualifier":
				s.Qualifier, ok = m[k].(string)
			case "example":
				var err error
				if s.Example, err = readExample(m[k], path, fail); err != nil {
					return nil, err
				}
				ok = true
			default:
				return nil, fail("%s: unknown field %q", path, k)
			}
			if !ok {
				return nil, fail("%s.%s has the wrong type", path, k)
			}
		}
		if s.Hidden && s.Label != "" {
			return nil, fail("%s: label names a listed scenario; a hidden one takes qualifier, what it says of the entries it adds", path)
		}
		if !s.Hidden && s.Qualifier != "" {
			return nil, fail("%s: qualifier is for a hidden scenario; a listed one takes label", path)
		}
		w, ok := whens[name]
		if !ok {
			return nil, fail("%s: when is required", path)
		}
		src, err := format.Node(w)
		if err != nil {
			return nil, fail("%s.when: %v", path, err)
		}
		if s.cond, err = condition.ParseExpression(MetadataCUEFileName+": "+path, string(src), scope); err != nil {
			return nil, fmt.Errorf("addon %s: %w", addonName, err)
		}
		s.When = s.cond.Source
		s.Reads = s.cond.Reads
		out[name] = s
	}
	return out, nil
}

func readExample(v any, path string, fail failFunc) (*ScenarioExample, error) {
	m, ok := v.(map[string]any)
	if !ok {
		return nil, fail("%s.example must be a struct", path)
	}
	ex := &ScenarioExample{}
	for _, k := range sortedKeys(m) {
		switch k {
		case "parameter":
			p, ok := m[k].(map[string]any)
			if !ok {
				return nil, fail("%s.example.parameter must be a struct", path)
			}
			ex.Parameter = p
		case "apis":
			return nil, fail("%s.example.apis: a scenario cannot read the cluster's APIs; read a parameter instead", path)
		default:
			return nil, fail("%s.example: unknown field %q", path, k)
		}
	}
	return ex, nil
}

func (c *Conditions) readEntries(data map[string]any, fail failFunc) error {
	each := func(block string, v any, fn func(path string, fields map[string]string, lists map[string][]string, cond Conditional) error, allowed ...string) error {
		if v == nil {
			return nil
		}
		list, ok := v.([]any)
		if !ok {
			return fail("%s must be a list", block)
		}
		for i, el := range list {
			path := fmt.Sprintf("%s[%d]", block, i)
			m, ok := el.(map[string]any)
			if !ok {
				return fail("%s must be a struct", path)
			}
			fields, lists, cond, err := c.readEntry(path, m, allowed, fail)
			if err != nil {
				return err
			}
			if err := fn(path, fields, lists, cond); err != nil {
				return err
			}
		}
		return nil
	}

	if err := each("dependencies", data["dependencies"], func(path string, f map[string]string, _ map[string][]string, cond Conditional) error {
		if f["name"] == "" {
			return fail("%s: name is required", path)
		}
		c.Dependencies = append(c.Dependencies, ConditionalDependency{Dependency: Dependency{Name: f["name"], Version: f["version"]}, Conditional: cond})
		return nil
	}, "name", "version"); err != nil {
		return err
	}
	if err := each("requirements", data["requirements"], func(path string, f map[string]string, l map[string][]string, cond Conditional) error {
		if f["vela"] == "" && f["kubernetes"] == "" && len(l["featureGates"]) == 0 {
			return fail("%s: set one of vela, kubernetes or featureGates", path)
		}
		c.Requirements = append(c.Requirements, ConditionalRequirement{Vela: f["vela"], Kubernetes: f["kubernetes"], FeatureGates: l["featureGates"], Conditional: cond})
		return nil
	}, "vela", "kubernetes", "featureGates"); err != nil {
		return err
	}
	if err := each("definitions", data["definitions"], func(path string, f map[string]string, _ map[string][]string, cond Conditional) error {
		if f["name"] == "" {
			return fail("%s: name is required", path)
		}
		if err := checkDefinitionName(f["name"]); err != nil {
			return fail("%s: %v", path, err)
		}
		c.Definitions = append(c.Definitions, ConditionalDefinition{Name: f["name"], Conditional: cond})
		return nil
	}, "name"); err != nil {
		return err
	}
	if err := checkDefinitionOverlap(c.Definitions); err != nil {
		return fail("%v", err)
	}

	crates, ok := data["crates"].(map[string]any)
	if data["crates"] != nil && !ok {
		return fail("crates must be a struct of crate names")
	}
	for _, name := range sortedKeys(crates) {
		body, ok := crates[name].(map[string]any)
		if !ok {
			return fail("crates.%s must be a struct", name)
		}
		var cc CrateConditions
		for _, k := range sortedKeys(body) {
			block := "crates." + name + "." + k
			var err error
			switch k {
			case "lines":
				err = c.readLines(block, body[k], &cc, fail)
			case "definitions":
				err = fail("%s is not a metadata.cue field; name a crate's members in definitions, as %s/<line>/<name>, or %s/*/<name> for every line", block, name, name)
			default:
				err = fail("%s is not a metadata.cue field; a crate takes lines and parameters", block)
			}
			if err != nil {
				return err
			}
		}
		if c.Crates == nil {
			c.Crates = map[string]CrateConditions{}
		}
		c.Crates[name] = cc
	}
	return nil
}

// readLines reads a crate's lines, keyed by line: {v2: {scenario: "x"}}.
// A null lines is absent.
func (c *Conditions) readLines(block string, v any, cc *CrateConditions, fail failFunc) error {
	if v == nil {
		return nil
	}
	if _, isList := v.([]any); isList {
		return fail("%s is keyed by line, as %s: v2: {scenario: \"<name>\"}, not a list", block, block)
	}
	lines, ok := v.(map[string]any)
	if !ok {
		return fail("%s must be a struct keyed by line", block)
	}
	for _, line := range sortedKeys(lines) {
		path := block + "." + line
		if !naming.IsValidAPIVersion(line) {
			return fail("%s: %q is not a line; it must match %s", path, line, naming.APIVersionPattern())
		}
		m, ok := lines[line].(map[string]any)
		if !ok {
			return fail("%s must be a struct", path)
		}
		_, _, cond, err := c.readEntry(path, m, nil, fail)
		if err != nil {
			return err
		}
		cc.Lines = append(cc.Lines, ConditionalLine{APIVersion: line, Conditional: cond})
	}
	return nil
}

// listFields are the entry fields written as a list of strings; every other
// field is a string.
var listFields = map[string]bool{"featureGates": true}

// readEntry checks an entry's fields and reads its scenario reference, a
// name or a list of names, any of which makes it apply.
func (c *Conditions) readEntry(path string, m map[string]any, allowed []string, fail failFunc) (map[string]string, map[string][]string, Conditional, error) {
	cond := Conditional{Path: path}
	fields := map[string]string{}
	lists := map[string][]string{}
	ok := map[string]bool{}
	for _, a := range allowed {
		ok[a] = true
	}
	for _, k := range sortedKeys(m) {
		if k == "scenario" {
			switch s := m[k].(type) {
			case string:
				cond.Scenarios = []string{s}
			case []any:
				for _, e := range s {
					n, isStr := e.(string)
					if !isStr {
						return nil, nil, cond, fail("%s: scenario must be a name or a list of names", path)
					}
					cond.Scenarios = append(cond.Scenarios, n)
				}
			default:
				return nil, nil, cond, fail("%s: scenario must be a name or a list of names", path)
			}
			continue
		}
		if !ok[k] && k == "api" && strings.HasPrefix(path, "requirements") {
			return nil, nil, cond, fail("%s: api: a requirement cannot name the cluster's APIs; read a parameter in a scenario instead", path)
		}
		if !ok[k] {
			return nil, nil, cond, fail("%s: unknown field %q", path, k)
		}
		if listFields[k] {
			list, isList := m[k].([]any)
			if !isList {
				return nil, nil, cond, fail("%s: %s must be a list of strings", path, k)
			}
			for i, e := range list {
				s, isStr := e.(string)
				if !isStr {
					return nil, nil, cond, fail("%s: %s must be a list of strings", path, k)
				}
				if s == "" {
					return nil, nil, cond, fail("%s: %s[%d] is empty", path, k, i)
				}
				lists[k] = append(lists[k], s)
			}
			continue
		}
		s, isStr := m[k].(string)
		if !isStr {
			return nil, nil, cond, fail("%s: %s must be a string", path, k)
		}
		fields[k] = s
	}
	for _, n := range cond.Scenarios {
		if _, declared := c.Scenarios[n]; !declared {
			return nil, nil, cond, fail("%s: scenario %q is not declared; declared: %s", path, n, namesOrNone(sortedKeys(c.Scenarios)))
		}
	}
	return fields, lists, cond, nil
}

func labelOf(l ast.Label) string {
	switch x := l.(type) {
	case *ast.Ident:
		return x.Name
	case *ast.BasicLit:
		if s, err := literal.Unquote(x.Value); err == nil {
			return s
		}
		return x.Value
	}
	return ""
}

func joinPath(prefix, label string) string {
	if prefix == "" {
		return label
	}
	return prefix + "." + label
}

func namesOrNone(names []string) string {
	if len(names) == 0 {
		return "none"
	}
	return strings.Join(names, ", ")
}

// parameterSchema is the parameter struct parameter.cue declares, or a
// closed empty struct when the addon has none.
func parameterSchema(src string) (cue.Value, error) {
	ctx := cuecontext.New()
	if strings.TrimSpace(src) == "" {
		return ctx.CompileString("close({})"), nil
	}
	v := ctx.CompileString(src)
	if v.Err() != nil {
		return cue.Value{}, v.Err()
	}
	p := v.LookupPath(cue.ParsePath("parameter"))
	if !p.Exists() {
		return ctx.CompileString("close({})"), nil
	}
	return p, nil
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// readConditions parses metadata.cue, when the addon has one, against its
// parameters. The parameter files are read here when the listing skipped
// them, without adding them to the listing.
func readConditions(a *UIData, r AsyncReader, items map[string][]Item) error {
	files := items[MetadataCUEFileName]
	if len(files) == 0 {
		return nil
	}
	src, err := r.ReadFile(r.RelativePath(files[0]))
	if err != nil {
		return fmt.Errorf("fail to read addon %s file %s: %w", a.Name, MetadataCUEFileName, err)
	}
	params, err := parameterSource(a, r, items)
	if err != nil {
		return err
	}
	c, err := ParseConditions(a.Name, src, params)
	if err != nil {
		return err
	}
	a.Conditions = c
	return nil
}

// parameterSource is the parameter file the addon renders with: the global
// parameter file when it has one, as the render prefers it.
func parameterSource(a *UIData, r AsyncReader, items map[string][]Item) (string, error) {
	if a.GlobalParameters != "" {
		return a.GlobalParameters, nil
	}
	for _, name := range []string{GlobalParameterFileName, ParameterFileName} {
		if len(items[name]) == 0 {
			continue
		}
		src, err := r.ReadFile(r.RelativePath(items[name][0]))
		if err != nil {
			return "", fmt.Errorf("fail to read addon %s file %s: %w", a.Name, name, err)
		}
		return src, nil
	}
	return a.Parameters, nil
}

// checkDefinitionName accepts an object name, crate/line/name, crate/*/name
// for that member in every line, or crate/line/* for every member of that
// line; * stands only for a whole line or a whole member name, never both.
func checkDefinitionName(name string) error {
	if !strings.Contains(name, "/") {
		if strings.Contains(name, "*") {
			return fmt.Errorf("name %s: * stands only for a crate member's line, as crate/*/name", name)
		}
		return nil
	}
	parts := strings.Split(name, "/")
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		return fmt.Errorf("name %s: a crate member is named crate/line/name", name)
	}
	lineGlob, memberGlob := parts[1] == "*", parts[2] == "*"
	if strings.Contains(parts[0], "*") || (lineGlob && memberGlob) ||
		(!lineGlob && strings.Contains(parts[1], "*")) || (!memberGlob && strings.Contains(parts[2], "*")) {
		return fmt.Errorf("name %s: * stands only for a whole line, as %s/*/%s", name, strings.ReplaceAll(parts[0], "*", "<crate>"), strings.ReplaceAll(parts[2], "*", "<name>"))
	}
	return nil
}

// checkDefinitionOverlap refuses two entries that could select the same
// definition, so no entry takes precedence over another: the same name
// twice, crate/*/name beside that member named in any line, or crate/line/*
// beside any member named in that line.
func checkDefinitionOverlap(defs []ConditionalDefinition) error {
	exact := map[string]string{}
	members := map[string][]ConditionalDefinition{}
	for _, d := range defs {
		if earlier, ok := exact[d.Name]; ok {
			return overlap(earlier, d, describeOverlap(d.Name))
		}
		exact[d.Name] = d.Path
		parts := strings.Split(d.Name, "/")
		if len(parts) != 3 {
			continue
		}
		for _, e := range members[parts[0]] {
			if shared, ok := sharedMember(parts[0], strings.Split(e.Name, "/"), parts); ok {
				return overlap(e.Path, d, shared)
			}
		}
		members[parts[0]] = append(members[parts[0]], d)
	}
	return nil
}

// sharedMember describes the member two crate/line/name entries of one
// crate can both select, if any.
func sharedMember(crateName string, a, b []string) (string, bool) {
	if (a[1] != "*" && b[1] != "*" && a[1] != b[1]) || (a[2] != "*" && b[2] != "*" && a[2] != b[2]) {
		return "", false
	}
	if a[2] != "*" && b[2] != "*" {
		return describeOverlap(strings.Join(b, "/")), true
	}
	line, name := a[1], a[2]
	if line == "*" {
		line = b[1]
	}
	if name == "*" {
		name = b[2]
	}
	return crateName + "/" + line + "/" + name, true
}

func overlap(earlier string, d ConditionalDefinition, what string) error {
	return fmt.Errorf("%s and %s can both select %s; give each definition one entry, with every scenario it needs", earlier, d.Path, what)
}

func describeOverlap(name string) string {
	parts := strings.Split(name, "/")
	switch {
	case len(parts) != 3:
		return name
	case parts[1] == "*":
		return "member " + parts[2] + " of crate " + parts[0]
	case parts[2] == "*":
		return "every member of line " + parts[1] + " of crate " + parts[0]
	}
	return name
}
