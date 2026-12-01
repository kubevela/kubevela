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

package cuetest

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/cuecontext"
	"cuelang.org/go/cue/format"
	"cuelang.org/go/cue/parser"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/addon"
	"github.com/oam-dev/kubevela/pkg/crate"
	"github.com/oam-dev/kubevela/pkg/crate/defkitcrate"
	"github.com/oam-dev/kubevela/pkg/crate/naming"
	craterender "github.com/oam-dev/kubevela/pkg/crate/service"
	"github.com/oam-dev/kubevela/pkg/definition"
	"github.com/oam-dev/kubevela/pkg/oam"
)

// CrateFileName is the control file at the root of every crate directory.
const CrateFileName = "_crate.cue"

// Modules fetches the definition module a crate line names as its source.
// Nil fetches none, so a crate or addon whose installing line names one fails
// to load, naming the module.
var Modules crate.ModuleFetcher

// DefKit compiles a DefKit crate's Go lines, on this machine.
var DefKit = defkitcrate.Local()

// parseCrate parses the crate in dir, its Go lines compiled and with the
// modules its lines name.
func parseCrate(dir string) (*crate.Crate, error) {
	parsed, err := crate.ParseCrateDir(dir)
	if err != nil {
		return nil, err
	}
	if parsed, err = crate.ResolveDefKit(context.Background(), parsed, DefKit); err != nil {
		return nil, err
	}
	return crate.ResolveSources(context.Background(), parsed, Modules)
}

// runtimeTopology is the topology policy a crate's partitioned Application
// binds its runtime steps to.
const runtimeTopology = "crate-runtime"

// RenderedCrate is what installing a crate would install.
type RenderedCrate struct {
	// Application is the crate's owned Application.
	Application map[string]any
	// Lines is every line and whether it installs.
	Lines map[string]bool
	// Definitions are keyed by kind, then installed name.
	Definitions map[string]map[string]map[string]any
	// Objects are the auxiliary objects, keyed by placement, then kind, then
	// name. The placement is hub or runtime: a runtime object installs on the
	// clusters the installer places the crate on, or on the hub when it names
	// none.
	Objects map[string]map[string]map[string]CrateObject
}

// CrateObject is an auxiliary object and the line that ships it.
type CrateObject struct {
	// Line is the line that ships the object, empty for a crate-level one.
	Line   string         `json:"line,omitempty"`
	Object map[string]any `json:"object"`
}

// CrateInput is what a crate installs with: its parameters, the installer's
// line selection and what it keeps deprecated, and, when given, the facts
// its conditions read and its requirements are checked against.
type CrateInput struct {
	Parameter map[string]any
	Facts     *AddonFacts
	// Lines narrows which lines install, as naming.SelectLines gives it; a
	// line set true installs only if the crate enables it.
	Lines map[string]bool
	// DeprecatedLines and DeprecatedDefinitions are kept although the
	// selection leaves them out, each with the addon:<addon>@<version> that left
	// it out; definitions are keyed <line>/<name>.
	DeprecatedLines       map[string]string
	DeprecatedDefinitions map[string]string
}

// RenderCrate renders the crate in dir as installing it would: decided for
// the installer's inputs, its requirements checked, and its owned
// Application rendered, through the function the crate renderer uses.
// Without facts every requirement is met and the cluster's version is
// unknown, which a condition reads as 0.
func RenderCrate(dir string, in CrateInput) (*RenderedCrate, error) {
	parsed, err := parseCrate(dir)
	if err != nil {
		return nil, err
	}
	cluster, facts, err := AddonInput{Facts: in.Facts}.hub()()
	if err != nil {
		return nil, err
	}
	app, err := craterender.RenderInstall(context.Background(), parsed, nil, crate.Install{
		Parameters:            in.Parameter,
		Lines:                 in.Lines,
		Deprecated:            in.DeprecatedLines,
		DeprecatedDefinitions: in.DeprecatedDefinitions,
		Cluster:               cluster,
	}, nil, func() crate.Facts { return facts })
	if err != nil {
		return nil, err
	}
	return renderedCrate(parsed, app)
}

// renderedCrate reads the lines, definitions and objects out of a crate's
// owned Application.
func renderedCrate(parsed *crate.Crate, rendered map[string]any) (*RenderedCrate, error) {
	app, err := toMap(rendered)
	if err != nil {
		return nil, err
	}
	out := &RenderedCrate{Application: app, Definitions: map[string]map[string]map[string]any{}, Objects: map[string]map[string]map[string]CrateObject{}}
	record, _, _ := unstructured.NestedString(app, "metadata", "annotations", types.AnnoCrateLines)
	if err := json.Unmarshal([]byte(record), &out.Lines); err != nil {
		return nil, fmt.Errorf("crate %s: reading %s: %w", parsed.Name, types.AnnoCrateLines, err)
	}
	// Each tier is named for the line it belongs to; an auxiliary tier split
	// by placement adds -hub to its hub half.
	type tier struct {
		line        string
		definitions bool
	}
	tiers := map[string]tier{parsed.Name + "-aux": {}, parsed.Name + "-aux-hub": {}}
	for v := range parsed.Lines {
		tiers[fmt.Sprintf("%s-%s-defs", parsed.Name, v)] = tier{line: v, definitions: true}
		tiers[fmt.Sprintf("%s-%s-aux", parsed.Name, v)] = tier{line: v}
		tiers[fmt.Sprintf("%s-%s-aux-hub", parsed.Name, v)] = tier{line: v}
	}
	runtime := runtimeComponents(app)
	components, _, _ := unstructured.NestedSlice(app, "spec", "components")
	for _, c := range components {
		comp, _ := c.(map[string]any)
		name, _ := comp["name"].(string)
		t, known := tiers[name]
		if !known {
			return nil, fmt.Errorf("crate %s: component %q is no tier of the crate", parsed.Name, name)
		}
		objs, _, _ := unstructured.NestedSlice(comp, "properties", "objects")
		for _, o := range objs {
			obj, _ := o.(map[string]any)
			u := unstructured.Unstructured{Object: obj}
			kind, objName := u.GetKind(), u.GetName()
			if t.definitions {
				if out.Definitions[kind] == nil {
					out.Definitions[kind] = map[string]map[string]any{}
				}
				out.Definitions[kind][objName] = obj
				continue
			}
			placement := oam.PlacementHub
			if runtime[name] {
				placement = oam.PlacementRuntime
			}
			if out.Objects[placement] == nil {
				out.Objects[placement] = map[string]map[string]CrateObject{}
			}
			byName := out.Objects[placement][kind]
			if byName == nil {
				byName = map[string]CrateObject{}
				out.Objects[placement][kind] = byName
			}
			if _, clash := byName[objName]; clash {
				return nil, fmt.Errorf("crate %s ships two %s %ss named %q", parsed.Name, placement, kind, objName)
			}
			byName[objName] = CrateObject{Line: t.line, Object: obj}
		}
	}
	return out, nil
}

// runtimeComponents are the components a partitioned crate Application
// installs on runtime clusters: those selected by the override of a step bound
// to the runtime topology. A flat one installs everything on the hub.
func runtimeComponents(app map[string]any) map[string]bool {
	selectors := map[string][]string{}
	policies, _, _ := unstructured.NestedSlice(app, "spec", "policies")
	for _, p := range policies {
		policy, _ := p.(map[string]any)
		name, _ := policy["name"].(string)
		selectors[name], _, _ = unstructured.NestedStringSlice(policy, "properties", "selector")
	}
	out := map[string]bool{}
	steps, _, _ := unstructured.NestedSlice(app, "spec", "workflow", "steps")
	for _, s := range steps {
		step, _ := s.(map[string]any)
		bound, _, _ := unstructured.NestedStringSlice(step, "properties", "policies")
		if !slices.Contains(bound, runtimeTopology) {
			continue
		}
		for _, name := range bound {
			for _, c := range selectors[name] {
				out[c] = true
			}
		}
	}
	return out
}

func (r *RenderedCrate) result() (map[string]any, error) {
	objects := make(map[string]any, len(r.Objects))
	for placement, kinds := range r.Objects {
		byKind := make(map[string]any, len(kinds))
		for kind, named := range kinds {
			byName := make(map[string]any, len(named))
			for name, o := range named {
				m, err := toMap(o)
				if err != nil {
					return nil, err
				}
				byName[name] = m
			}
			byKind[kind] = byName
		}
		objects[placement] = byKind
	}
	lines := make(map[string]any, len(r.Lines))
	for v, on := range r.Lines {
		lines[v] = on
	}
	return map[string]any{
		"application": r.Application,
		"lines":       lines,
		"definitions": byKind(r.Definitions),
		"objects":     objects,
	}, nil
}

// crateCase loads a #CrateRender case.
func crateCase(file, name string, v cue.Value, fileAttrs []cue.Attribute) (*Case, error) {
	ref, err := v.LookupPath(cue.ParsePath("crate")).String()
	if err != nil {
		return nil, fmt.Errorf("crate: %w", err)
	}
	dir, err := filepath.Abs(filepath.Join(filepath.Dir(file), ref))
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(filepath.Join(dir, CrateFileName)); err != nil {
		return nil, fmt.Errorf("crate %q: no %s in %s", ref, CrateFileName, dir)
	}
	parsed, err := parseCrate(dir)
	if err != nil {
		return nil, fmt.Errorf("crate %q: %w", ref, err)
	}
	c := &Case{
		Name:    name,
		Test:    TestCrateRender,
		File:    file,
		Line:    v.Pos().Line(),
		Subject: Subject{Kind: KindCrate, Name: parsed.Name},
		Expect:  v.LookupPath(cue.ParsePath("expect")),
		Crate:   dir,
	}
	if err := markCase(c, v, fileAttrs); err != nil {
		return nil, err
	}
	if v.LookupPath(cue.ParsePath("lines")).Exists() {
		return nil, fmt.Errorf("lines is not a #CrateRender field; list the lines to install in onlyLines, or the lines to leave out in skipLines")
	}
	in := &c.CrateInput
	var onlyLines, skipLines []string
	for field, into := range map[string]any{
		"parameter":             &in.Parameter,
		"onlyLines":             &onlyLines,
		"skipLines":             &skipLines,
		"deprecatedLines":       &in.DeprecatedLines,
		"deprecatedDefinitions": &in.DeprecatedDefinitions,
	} {
		if f := v.LookupPath(cue.ParsePath(field)); f.Exists() {
			if err := f.Validate(cue.Concrete(true)); err != nil {
				return nil, fmt.Errorf("%s must be concrete: %w", field, err)
			}
			if err := f.Decode(into); err != nil {
				return nil, fmt.Errorf("%s: %w", field, err)
			}
		}
	}
	lines, err := naming.SelectLines(onlyLines, skipLines)
	if err != nil {
		return nil, err
	}
	in.Lines = lines
	if f := v.LookupPath(cue.ParsePath("facts")); f.Exists() {
		in.Facts = &AddonFacts{}
		if err := f.Decode(in.Facts); err != nil {
			return nil, fmt.Errorf("facts: %w", err)
		}
	}
	return c, nil
}

// markCase reads what a case's attributes and its file's say of it: its
// labels, @upgrade and @pending, and checks its expected error and
// attributes.
func markCase(c *Case, v cue.Value, fileAttrs []cue.Attribute) error {
	caseAttrs := append(v.Attributes(cue.FieldAttr), v.Attributes(cue.DeclAttr)...)
	var err error
	if c.Upgrade, err = upgradeMarker(caseAttrs, fileAttrs); err != nil {
		return err
	}
	ownLabels := labelArgs(caseAttrs)
	if c.Upgrade != nil {
		ownLabels = append(ownLabels, upgradeAttr)
	}
	if c.Labels, err = caseLabels(c, labelArgs(fileAttrs), ownLabels); err != nil {
		return err
	}
	c.Pending, c.PendingReason = pending(caseAttrs, fileAttrs)
	if err := checkErrorCategories(c.Expect.LookupPath(cue.ParsePath("error"))); err != nil {
		return err
	}
	return checkReferencedAttributes(c.Expect)
}

// crateSubject resolves a Form 3 reference, <crate>/<line>/<name>, to the
// definition of kind that line ships as the crate install stamps it, under
// its installed name, in the crate the test file is in or among the inline
// crates of the addon it is in. It is not ok for any other
// reference, or for a test file in neither. A reference naming no such
// definition fails as an Application's would.
func (l *loader) crateSubject(testFile, ref string, kind Kind) (Subject, bool, error) {
	parts := strings.Split(ref, "/")
	if len(parts) != 3 || parts[0] == "" || parts[0] == "." || parts[0] == ".." || parts[2] == "" || !naming.IsValidAPIVersion(parts[1]) {
		return Subject{}, false, nil
	}
	crateName, line, name := parts[0], parts[1], parts[2]
	dirs, err := enclosingCrates(filepath.Dir(testFile))
	if err != nil || dirs == nil {
		return Subject{}, false, err
	}
	var parsed *crate.Crate
	var dir string
	for _, d := range dirs {
		c, err := l.crate(d)
		if err != nil {
			return Subject{}, true, err
		}
		if c.Name == crateName {
			parsed, dir = c, d
			break
		}
	}
	if parsed == nil {
		return Subject{}, true, fmt.Errorf("no definition %s: crate %s is not installed", ref, crateName)
	}
	key := dir + "#" + ref + "#" + string(kind)
	if s, ok := l.subjects[key]; ok {
		return s, true, nil
	}
	lineOf, ok := parsed.Lines[line]
	if !ok {
		return Subject{}, true, fmt.Errorf("no definition %s: crate %s has no line %s installed (installed: %s)",
			ref, crateName, line, strings.Join(sortedKeys(parsed.Lines), ", "))
	}
	defKind := definitionKind(kind)
	for _, d := range lineOf.Definitions {
		u := unstructured.Unstructured{Object: d}
		if u.GetName() != name || u.GetKind() != defKind {
			continue
		}
		installed, err := installedDefinitions(parsed)
		if err != nil {
			return Subject{}, true, err
		}
		obj, ok := installed[defKind][naming.DefinitionName(crateName, line, name)]
		if !ok {
			return Subject{}, true, fmt.Errorf("no definition %s: the crate install does not stamp it", ref)
		}
		s, err := subjectOf(&definition.Definition{Unstructured: unstructured.Unstructured{Object: obj}})
		if err != nil {
			return Subject{}, true, fmt.Errorf("%s: %w", ref, err)
		}
		l.subjects[key] = s
		return s, true, nil
	}
	return Subject{}, true, fmt.Errorf("no definition %s: line %s of crate %s has no %s %s", ref, line, crateName, capabilityWord(kind), name)
}

// InstalledCrateDefinition returns the definition of kind named name that file
// declares, as the crate file sits in installs it: under its derived name,
// with the crate identity stamped. The crate is the nearest folder above file
// holding a _crate.cue, the line the folder under it whose _version.cue names
// it. ok is false for a file in no crate's line.
func InstalledCrateDefinition(file, kind, name string) (obj map[string]any, ok bool, err error) {
	abs, err := filepath.Abs(file)
	if err != nil {
		return nil, false, err
	}
	dir := crateDirOf(filepath.Dir(abs))
	if dir == "" {
		return nil, false, nil
	}
	rel, err := filepath.Rel(dir, abs)
	if err != nil {
		return nil, false, err
	}
	lineDir, _, _ := strings.Cut(rel, string(filepath.Separator))
	lines, err := lineFiles(dir)
	if err != nil {
		return nil, false, err
	}
	line := ""
	for v, lf := range lines {
		if filepath.Dir(lf.path) == filepath.Join(dir, lineDir) {
			line = v
		}
	}
	if line == "" {
		return nil, false, nil
	}
	parsed, err := crate.ParseCrateDir(dir)
	if err != nil {
		return nil, false, fmt.Errorf("crate %s: %w", dir, err)
	}
	if parsed, err = crate.ResolveDefKit(context.Background(), parsed, DefKit); err != nil {
		return nil, false, fmt.Errorf("crate %s: %w", dir, err)
	}
	installed, err := installedDefinitions(parsed)
	if err != nil {
		return nil, false, fmt.Errorf("crate %s: %w", dir, err)
	}
	obj, found := installed[kind][naming.DefinitionName(parsed.Name, line, name)]
	if !found {
		return nil, false, fmt.Errorf("crate %s line %s: the crate install does not stamp %s %s", parsed.Name, line, kind, name)
	}
	return obj, true, nil
}

// crateDirOf is the nearest folder at or above dir holding a _crate.cue, or ""
// for none.
func crateDirOf(dir string) string {
	for {
		if _, err := os.Stat(filepath.Join(dir, CrateFileName)); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

// installedDefinitions are the definitions of every line of parsed as the
// crate install stamps them, keyed by kind, then installed name.
func installedDefinitions(parsed *crate.Crate) (map[string]map[string]map[string]any, error) {
	all := *parsed
	all.Condition, all.Disabled = nil, false
	all.Lines = make(map[string]crate.Line, len(parsed.Lines))
	for v, line := range parsed.Lines {
		line.Enabled, line.Condition = true, nil
		all.Lines[v] = line
	}
	app, err := craterender.RenderApplication(&all, "", nil)
	if err != nil {
		return nil, err
	}
	rendered, err := renderedCrate(parsed, app)
	if err != nil {
		return nil, err
	}
	return rendered.Definitions, nil
}

// crate parses the crate in dir, once.
func (l *loader) crate(dir string) (*crate.Crate, error) {
	if c, ok := l.crates[dir]; ok {
		return c, nil
	}
	c, err := parseCrate(dir)
	if err != nil {
		return nil, fmt.Errorf("crate %s: %w", dir, err)
	}
	l.crates[dir] = c
	return c, nil
}

// enclosingCrates are the crates a test file in dir can name: the crate dir
// is in, else the inline crates of the addon it is in. Nil means it is in
// neither.
func enclosingCrates(dir string) ([]string, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, CrateFileName)); err == nil {
			return []string{dir}, nil
		}
		if _, err := os.Stat(filepath.Join(dir, addon.MetadataFileName)); err == nil {
			return inlineCrateDirs(dir), nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return nil, nil
		}
		dir = parent
	}
}

// inlineCrateDirs are the crates under an addon's crates/ folder.
func inlineCrateDirs(addonDir string) []string {
	entries, _ := os.ReadDir(filepath.Join(addonDir, addon.CratesDirName))
	dirs := []string{}
	for _, e := range entries {
		d := filepath.Join(addonDir, addon.CratesDirName, e.Name())
		if _, err := os.Stat(filepath.Join(d, CrateFileName)); e.IsDir() && err == nil {
			dirs = append(dirs, d)
		}
	}
	sort.Strings(dirs)
	return dirs
}

// definitionKind is the object kind of a definition a case of kind tests.
func definitionKind(kind Kind) string {
	if kind == KindApplicationPolicy {
		kind = KindPolicy
	}
	return definition.DefinitionTypeToKind[string(kind)]
}

// capabilityWord is how an Application's type errors name a definition of
// kind.
func capabilityWord(kind Kind) string {
	switch kind {
	case KindApplicationPolicy:
		return string(KindPolicy)
	case KindWorkflowStep:
		return "workflow step"
	default:
		return string(kind)
	}
}

// crateDirs are the crates under path: every directory holding a _crate.cue,
// including an addon's inline crates.
func crateDirs(path string) ([]string, error) {
	if info, err := os.Stat(path); err != nil || !info.IsDir() {
		return nil, err
	}
	var dirs []string
	err := filepath.WalkDir(path, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || d.Name() != CrateFileName {
			return err
		}
		abs, err := filepath.Abs(filepath.Dir(p))
		if err != nil {
			return err
		}
		dirs = append(dirs, abs)
		return nil
	})
	return dirs, err
}

// lineSuites are a suite for each crate in dirs: a case for each line,
// rendering the crate with the line's example, or its default parameters
// when it has none, and expecting the line to install with every definition
// it ships stamped with its crate identity.
func lineSuites(dirs []string) []*Suite {
	seen := map[string]bool{}
	var out []*Suite
	for _, dir := range dirs {
		if seen[dir] {
			continue
		}
		seen[dir] = true
		s := &Suite{File: displayPath(filepath.Join(dir, CrateFileName))}
		out = append(out, s)
		parsed, err := parseCrate(dir)
		if err != nil {
			s.Err = err
			continue
		}
		files, err := lineFiles(dir)
		if err != nil {
			s.Err = err
			continue
		}
		for _, v := range sortedKeys(parsed.Lines) {
			f, ok := files[v]
			c, err := lineCase(dir, parsed, v, f.example)
			if err != nil {
				s.Err = err
				break
			}
			if ok {
				c.File, c.Line = displayPath(f.path), f.line
			}
			c.suite = s
			s.Cases = append(s.Cases, c)
		}
	}
	return out
}

// lineCase expects line v of the crate in dir to install under its example,
// or its default parameters when example is nil, with each definition it
// ships stamped as the crate renderer stamps it.
func lineCase(dir string, parsed *crate.Crate, v string, example *LineExample) (*Case, error) {
	definitions := map[string]any{}
	for _, d := range parsed.Lines[v].Definitions {
		u := unstructured.Unstructured{Object: d}
		labels := map[string]any{}
		for k, val := range naming.IdentityLabels(parsed.Name, v, u.GetName()) {
			labels[k] = val
		}
		byName, _ := definitions[u.GetKind()].(map[string]any)
		if byName == nil {
			byName = map[string]any{}
			definitions[u.GetKind()] = byName
		}
		byName[naming.DefinitionName(parsed.Name, v, u.GetName())] = map[string]any{
			"metadata": map[string]any{
				"labels":      labels,
				"annotations": map[string]any{types.AnnoDefinitionCrateFullName: naming.FullName(parsed.Name, v, u.GetName())},
			},
			"spec": map[string]any{"crate": parsed.Name, "apiVersion": v},
		}
	}
	expect := cuecontext.New().Encode(map[string]any{
		"lines":       map[string]any{v: true},
		"definitions": definitions,
	})
	if err := expect.Err(); err != nil {
		return nil, err
	}
	c := &Case{
		Name:      "line " + v + " installs under default parameters",
		Test:      TestCrateRender,
		File:      displayPath(filepath.Join(dir, CrateFileName)),
		Subject:   Subject{Kind: KindCrate, Name: parsed.Name},
		Expect:    expect,
		Crate:     dir,
		Generated: true,
		line:      v,
		lineOff: "lines." + v + ": does not install under the crate's default parameters; " +
			"give the line an example in its _version.cue: a parameter set, and facts, under which it installs",
	}
	if example != nil {
		c.Name = "line " + v + " installs under its example"
		c.CrateInput = CrateInput{Parameter: example.Parameter, Facts: example.Facts}
		c.lineOff = "lines." + v + ": does not install under its example"
	}
	labels, err := caseLabels(c, nil, []string{"line"})
	if err != nil {
		return nil, err
	}
	c.Labels = labels
	return c, nil
}

// LineExample is what a line's _version.cue gives under example: a parameter
// set, and facts, under which the line installs. vela def test renders the
// line's generated case with it; an install never reads it.
type LineExample struct {
	Parameter map[string]any `json:"parameter,omitempty"`
	Facts     *AddonFacts    `json:"facts,omitempty"`
}

// lineFile is the control file of a line, the line it declares the line's
// apiVersion on, and the line's example, nil when it gives none.
type lineFile struct {
	path    string
	line    int
	example *LineExample
}

var apiVersionField = regexp.MustCompile(`^\s*apiVersion\s*:\s*"([^"]+)"`)

// lineFiles finds each line's _version.cue in the crate in dir, by the
// apiVersion it declares, and reads its example.
func lineFiles(dir string) (map[string]lineFile, error) {
	out := map[string]lineFile{}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if !e.IsDir() || !strings.HasPrefix(e.Name(), "v") {
			continue
		}
		rel := filepath.Join(e.Name(), "_version.cue")
		p := filepath.Join(dir, rel)
		//nolint:gosec // the crate's own line file, which parsing just read
		src, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		for i, l := range strings.Split(string(src), "\n") {
			if m := apiVersionField.FindStringSubmatch(l); m != nil {
				example, err := lineExample(rel, src)
				if err != nil {
					return nil, err
				}
				out[m[1]] = lineFile{path: p, line: i + 1, example: example}
				break
			}
		}
	}
	return out, nil
}

// lineExample reads the example field of the line file src, named rel.
func lineExample(rel string, src []byte) (*LineExample, error) {
	f, err := parser.ParseFile(rel, src)
	if err != nil {
		return nil, err
	}
	var expr ast.Expr
	for _, d := range f.Decls {
		if fd, ok := d.(*ast.Field); ok {
			if label, _, _ := ast.LabelName(fd.Label); label == "example" {
				expr = fd.Value
			}
		}
	}
	if expr == nil {
		return nil, nil
	}
	body, err := format.Node(expr)
	if err != nil {
		return nil, fmt.Errorf("%s: example: %w", rel, err)
	}
	v := cuecontext.New().CompileBytes(body)
	if err := v.Validate(cue.Concrete(true)); err != nil {
		return nil, fmt.Errorf("%s: example must be concrete: %w", rel, err)
	}
	var raw map[string]json.RawMessage
	if err := v.Decode(&raw); err != nil {
		return nil, fmt.Errorf("%s: example must be a struct: %w", rel, err)
	}
	for _, k := range sortedKeys(raw) {
		if k != "parameter" && k != "facts" {
			return nil, fmt.Errorf("%s: example: unknown field %q", rel, k)
		}
	}
	b, err := v.MarshalJSON()
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	ex := &LineExample{}
	if err := dec.Decode(ex); err != nil {
		return nil, fmt.Errorf("%s: example: %w", rel, err)
	}
	return ex, nil
}
