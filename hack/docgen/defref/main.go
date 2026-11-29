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

// defref builds the definition reference for kubevela.io from a repository's release tags: for each minor line, every
// definition it shipped, cut into patch ranges where the definition's source changed, with known issues drafted from
// the fixes between ranges.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

func main() {
	flag.StringVar(&project, "project", kubevelaProject, "the project to generate for: kubevela, or workflow (-repo is then a workflow checkout, "+
		"read for its chart's step definitions and its own providers)")
	dir := flag.String("repo", ".", "the git repository to read tags from")
	defs := flag.String("definitions", "vela-templates/definitions/internal", "the definitions directory in that repository, as <type>/<name>.cue")
	oldest := flag.String("oldest", "v1.9", "the oldest minor line to cover")
	issuesDir := flag.String("known-issues", "hack/docgen/defref/known-issues", "the known-issues folders, one per issue")
	nextRef := flag.String("next", "", "also write a next line from this ref of -repo (e.g. upstream/master), for the docs of the unreleased version")
	out := flag.String("out", "", "write each line's pages under this directory, as <minor>/...")
	draft := flag.Bool("draft-issues", false, "add an unverified folder under -known-issues for each fix commit no folder covers")
	workflowDir := flag.String("workflow-repo", "../workflow", "a kubevela/workflow checkout, for the vela/op it pins")
	pkgDir := flag.String("pkg-repo", "../pkg", "a kubevela/pkg checkout, for the template packages it pins")
	kvExamples := flag.String("examples-kubevela", "", "a kubevela working tree to read provider examples from (default: -repo)")
	wfExamples := flag.String("examples-workflow", "", "a kubevela/workflow working tree to read provider examples from (default: -workflow-repo)")
	pkExamples := flag.String("examples-pkg", "", "a kubevela/pkg working tree to read provider examples from (default: -pkg-repo)")
	actionsDoc := flag.String("actions-doc", "hack/docgen/defref/examples/vela-op-v1.9.md",
		"the 1.9 docs' CUE actions page, whose vela/op examples are checked against the patches before 1.10")
	check := flag.Bool("check-examples", false, "only check the curated examples against the two example working trees' HEADs, "+
		"list the functions without one, then exit")
	flag.Parse()
	switch project {
	case kubevelaProject:
	case workflowProject:
		// Workflow's lines start at 0.6 and have no known issues yet; set flags win.
		set := map[string]bool{}
		flag.Visit(func(f *flag.Flag) { set[f.Name] = true })
		if !set["oldest"] {
			*oldest = "v0.6"
		}
		if !set["known-issues"] {
			*issuesDir = ""
		}
		*workflowDir = *dir
	default:
		fmt.Fprintln(os.Stderr, "defref: -project is kubevela or workflow")
		os.Exit(2)
	}
	if *kvExamples == "" {
		*kvExamples = *dir
	}
	if *wfExamples == "" {
		*wfExamples = *workflowDir
	}
	if *pkExamples == "" {
		*pkExamples = *pkgDir
	}
	files, err := exampleFiles(map[string]string{"kubevela": *kvExamples, "workflow": *wfExamples, "pkg": *pkExamples})
	if err != nil {
		fmt.Fprintln(os.Stderr, "defref:", err)
		os.Exit(1)
	}
	if *check {
		missing, problems, skipped, err := checkExamples(repo{dir: *kvExamples}, repo{dir: *wfExamples, pin: "HEAD"}, repo{dir: *pkExamples, pin: "HEAD"}, files)
		if err != nil {
			fmt.Fprintln(os.Stderr, "defref:", err)
			os.Exit(1)
		}
		for _, p := range problems {
			fmt.Fprintln(os.Stderr, p)
		}
		if len(missing) > 0 {
			fmt.Printf("without an example: %s\n", strings.Join(missing, " "))
		}
		if len(skipped) > 0 {
			fmt.Printf("not registered by KubeVela, so not checked: %s\n", strings.Join(skipped, " "))
		}
		fmt.Printf("defref -check-examples: %d examples, %d problems, %d skipped, %d functions without one\n",
			len(files), len(problems), len(skipped), len(missing))
		if len(problems) > 0 {
			os.Exit(1)
		}
		return
	}
	if md, err := os.ReadFile(*actionsDoc); err == nil { // #nosec G304
		files[*actionsDoc] = md
	} else {
		fmt.Fprintln(os.Stderr, "defref: warning: no examples before 1.10:", err)
	}
	if err := run(repo{dir: *dir}, repo{dir: *workflowDir}, repo{dir: *pkgDir}, *defs, *oldest, *issuesDir, *out, *nextRef, *draft, files); err != nil {
		fmt.Fprintln(os.Stderr, "defref:", err)
		os.Exit(1)
	}
}

func run(r, wf, pk repo, defsDir, oldest, issuesDir, outDir, nextRef string, draft bool, exampleSrc map[string][]byte) error {
	tags, err := r.tags()
	if err != nil {
		return err
	}
	issues, err := readIssues(issuesDir)
	if err != nil {
		return err
	}
	var drafts []KnownIssue
	var all []string
	x := &tagIndex{kv: r, wf: wf, pk: pk}
	ls := lines(tags, oldest)
	if nextRef != "" && outDir != "" {
		ls = append(ls, Line{Minor: "next", Tags: []string{nextRef}})
	}
	for _, l := range ls {
		if l.Minor != "next" {
			all = append(all, l.Tags...)
		}
		var w *writer
		if outDir != "" {
			w = &writer{dir: filepath.Join(outDir, l.Minor), minor: l.Minor, issues: issues}
			if err := os.RemoveAll(w.dir); err != nil {
				return err
			}
		}
		hashes := map[string]map[string]string{} // definition -> tag -> hash
		fileAt := map[string]map[string]string{} // definition -> tag -> file
		for _, t := range l.Tags {
			files, err := definitionFiles(r, t, defsDir)
			if err != nil {
				return err
			}
			for name, f := range files {
				src, err := definitionSource(r, t, f)
				if err != nil {
					return err
				}
				if fileAt[name] == nil {
					fileAt[name] = map[string]string{}
				}
				fileAt[name][t] = f
				sum := sha256.Sum256(src)
				if hashes[name] == nil {
					hashes[name] = map[string]string{}
				}
				hashes[name][t] = hex.EncodeToString(sum[:8])
			}
		}
		changed, calling := 0, 0
		usedBy := map[string][]string{} // "<package>.<#Fn>" -> definitions calling it
		sites := map[string][]CallSite{}
		packages, unresolved := map[string]int{}, map[string]bool{}
		ops := map[string]wrappers{}
		for _, name := range sortedKeys(hashes) {
			rs := ranges(l.Tags, hashes[name])
			if len(rs) > 1 {
				changed++
			}
			// The newest patch the definition is in: vela/op and the providers can change under an unchanged
			// definition.
			latest := rs[len(rs)-1].To
			if ops[latest] == nil {
				if ops[latest], err = opIndex(r, wf, latest); err != nil {
					return fmt.Errorf("vela/op at %s: %w", latest, err)
				}
			}
			src, err := definitionSource(r, latest, fileAt[name][latest])
			if err != nil {
				return err
			}
			us, err := uses(src, ops[latest])
			if err != nil {
				return fmt.Errorf("%s at %s: %w", name, latest, err)
			}
			if len(us) > 0 {
				calling++
			}
			cs, err := callSites(name, src, ops[latest])
			if err != nil {
				return fmt.Errorf("%s at %s: %w", name, latest, err)
			}
			for k, v := range cs {
				sites[contextOf(name)+" "+k] = append(sites[contextOf(name)+" "+k], v...)
			}
			for _, u := range us {
				k := fnKey(contextOf(name), u.Package, u.Function)
				usedBy[k] = append(usedBy[k], name)
				packages[u.Package]++
				if u.Package == opPackage {
					unresolved[u.Function] = true
				}
			}
			file := fileAt[name][l.Tags[len(l.Tags)-1]]
			if file == "" {
				file = fileAt[name][latest]
			}
			if w != nil {
				var drs []DefinitionRange
				for _, rg := range rs {
					if ops[rg.From] == nil {
						if ops[rg.From], err = opIndex(r, wf, rg.From); err != nil {
							return fmt.Errorf("vela/op at %s: %w", rg.From, err)
						}
					}
					src, err := definitionSource(r, rg.From, fileAt[name][rg.From])
					if err != nil {
						return err
					}
					d, err := readDefinition(src)
					if err != nil {
						return fmt.Errorf("%s at %s: %w", name, rg.From, err)
					}
					calls, err := uses(src, ops[rg.From])
					if err != nil {
						return fmt.Errorf("%s at %s: %w", name, rg.From, err)
					}
					ps, _, err := x.at(rg.From)
					if err != nil {
						return err
					}
					missing := map[string]bool{}
					for _, u := range calls {
						if _, ok := ps.Functions[fnKey(contextOf(name), u.Package, u.Function)]; !ok && u.Package != opPackage {
							missing[u.Package+"."+u.Function] = true
						}
					}
					drs = append(drs, DefinitionRange{Range: rg, Definition: d, Calls: calls, Missing: missing, Issues: issuesFor(issues, name, rg)})
				}
				if err := w.definitionPages(name, drs); err != nil {
					return err
				}
			}
			drafts = append(drafts, draftIssues(name, rs, func(from, to string) []Commit {
				cs, err := r.log(from, to, file)
				if err != nil {
					fmt.Fprintln(os.Stderr, "defref: warning:", err)
				}
				return cs
			})...)
		}
		fmt.Printf("%s: %d tags, %d definitions, %d changed within the line, %d call providers %v; vela/op's own: %v\n",
			l.Minor, len(l.Tags), len(hashes), changed, calling, packages, sortedKeys(unresolved))
		if err := providerLine(r, wf, pk, l, usedBy, sites, exampleSrc, w); err != nil {
			return err
		}
		if w != nil {
			if err := w.categories(); err != nil {
				return err
			}
			fmt.Printf("%s: %d pages written to %s\n", l.Minor, len(w.pages), w.dir)
		}
	}
	problems, err := verifyIssues(x, defsDir, all, issues)
	if err != nil {
		return err
	}
	for _, p := range problems {
		fmt.Fprintln(os.Stderr, p)
	}
	unverified := 0
	for _, is := range issues {
		if is.Unverified {
			unverified++
		}
	}
	fmt.Printf("known issues: %d, %d unverified, %d claims that don't hold\n", len(issues), unverified, len(problems))
	if draft {
		n, err := draftFolders(issuesDir, drafts, issues)
		if err != nil {
			return err
		}
		fmt.Printf("%d known issues drafted under %s\n", n, issuesDir)
	}
	if len(problems) > 0 {
		return fmt.Errorf("%d known-issue claims don't hold", len(problems))
	}
	return nil
}

// providerLine reads the provider functions each tag of a line ships, cuts them into ranges, and reports the
// functions definitions call that no provider declares.
func providerLine(r, wf, pk repo, l Line, usedBy map[string][]string, sites map[string][]CallSite, exampleSrc map[string][]byte, w *writer) error {
	hashes := map[string]map[string]string{} // function -> tag -> hash
	fnAt := map[string]map[string]Function{} // function -> tag -> function
	exByFile := map[string]Example{}
	latest := map[string]Function{}
	shownAt := map[string]map[string][]string{} // function -> tag -> example files shown
	failing := map[string][]string{}            // example file -> tags it fails at, where its function exists
	cache := map[string]error{}
	reason := map[string]string{} // example file -> why it first failed
	for _, t := range l.Tags {
		ps, err := providerFunctions(r, wf, pk, t)
		if err != nil {
			return fmt.Errorf("providers at %s: %w", t, err)
		}
		w, err := opIndex(r, wf, t)
		if err != nil {
			return fmt.Errorf("vela/op at %s: %w", t, err)
		}
		exs, err := examples(exampleSrc, w)
		if err != nil {
			return err
		}
		for _, ex := range exs {
			exByFile[ex.File] = ex
			if strings.Contains(ex.File, ".md#") && !ps.Flat {
				continue
			}
			for _, context := range exampleContexts(ex, ps) {
				var present []string
				for _, u := range ex.Calls {
					if k := fnKey(context, u.Package, u.Function); ps.Functions[k].Name != "" {
						present = append(present, k)
					}
				}
				if len(present) == 0 {
					continue
				}
				key := ex.File + "@" + context + "@" + functionsHash(ps, w)
				cerr, seen := cache[key]
				if !seen {
					cerr = exampleFits([]byte(ex.Source), context, w, ps.Functions, ps.Types)
					cache[key] = cerr
				}
				if cerr != nil {
					failing[ex.File] = append(failing[ex.File], t)
					if reason[ex.File] == "" {
						reason[ex.File] = strings.Join(strings.Fields(cerr.Error()), " ")
					}
					continue
				}
				for _, k := range present {
					if shownAt[k] == nil {
						shownAt[k] = map[string][]string{}
					}
					shownAt[k][t] = append(shownAt[k][t], ex.File)
				}
			}
		}
		for k, f := range ps.Functions {
			if hashes[k] == nil {
				hashes[k] = map[string]string{}
			}
			hashes[k][t] = f.Hash
			latest[k] = f
			if fnAt[k] == nil {
				fnAt[k] = map[string]Function{}
			}
			fnAt[k][t] = f
		}
	}
	changed, used := 0, 0
	packages := map[string]bool{}
	for k := range hashes {
		packages[latest[k].Package] = true
		if len(ranges(l.Tags, hashes[k])) > 1 {
			changed++
		}
		if len(usedBy[k]) > 0 {
			used++
		}
	}
	var missing []string
	for _, k := range sortedKeys(usedBy) {
		if _, ok := hashes[k]; !ok {
			missing = append(missing, k)
		}
	}
	last := l.Tags[len(l.Tags)-1]
	withExample, withSites := 0, 0
	for k := range hashes {
		if len(shownAt[k][last]) > 0 {
			withExample++
		}
		if len(sites[k]) > 0 {
			withSites++
		}
	}
	fmt.Printf("%s providers: %d packages, %d functions, %d changed within the line, %d used by a definition; called but not found: %v\n",
		l.Minor, len(packages), len(hashes), changed, used, missing)
	fmt.Printf("%s examples: %d of %d functions at %s have one, %d have call sites; %d examples fail somewhere\n",
		l.Minor, withExample, len(hashes), last, withSites, len(failing))
	for _, f := range sortedKeys(failing) {
		fmt.Printf("  %s fails at %s: %s\n", f, rangeText(failing[f]), reason[f])
	}
	if w == nil {
		return nil
	}
	pages := map[string]*ProviderPage{}
	for _, k := range sortedKeys(hashes) {
		f := latest[k]
		pk := f.Context + " " + f.Package
		if pages[pk] == nil {
			pages[pk] = &ProviderPage{Context: f.Context, Package: f.Package}
		}
		rs := ranges(l.Tags, hashes[k])
		pf := ProviderFunction{Function: f, Ranges: rs, Older: map[string]Function{}}
		for _, rg := range rs {
			pf.Older[rg.From] = fnAt[k][rg.From]
		}
		seen := map[string]bool{}
		for _, file := range shownAt[k][rs[len(rs)-1].To] {
			if !seen[file] {
				seen[file] = true
				pf.Examples = append(pf.Examples, exByFile[file])
			}
		}
		pf.Sites = shortest(append([]CallSite{}, sites[k]...), 2)
		used := map[string]bool{}
		for _, d := range usedBy[k] {
			if !used[d] {
				used[d] = true
				pf.UsedBy = append(pf.UsedBy, d)
			}
		}
		sort.Strings(pf.UsedBy)
		pages[pk].Functions = append(pages[pk].Functions, pf)
	}
	for _, pk := range sortedKeys(pages) {
		sortFunctions(pages[pk].Functions)
		if err := w.providerPage(*pages[pk]); err != nil {
			return err
		}
	}
	return nil
}

// checkExamples checks every curated example against the providers at the three trees' HEADs, in each context that
// imports the package it sits beside: each must fit and call something. It returns the functions with no example,
// one line per problem, and the examples beside a package KubeVela doesn't register.
func checkExamples(kv, wf, pk repo, files map[string][]byte) (missing, problems, skipped []string, err error) {
	ps, err := providerFunctions(kv, wf, pk, "HEAD")
	if err != nil {
		return nil, nil, nil, err
	}
	w, err := opIndex(kv, wf, "HEAD")
	if err != nil {
		return nil, nil, nil, err
	}
	exs, err := examples(files, w)
	if err != nil {
		return nil, nil, nil, err
	}
	covered := map[string]bool{}
	for _, ex := range exs {
		cs := exampleContexts(ex, ps)
		if len(cs) == 0 {
			// workflow's own packages that KubeVela registers its copy of instead (vela/config): they belong to
			// standalone vela-workflow's pages.
			skipped = append(skipped, ex.File)
			continue
		}
		for _, context := range cs {
			err := exampleFits([]byte(ex.Source), context, w, ps.Functions, ps.Types)
			if err == nil && !callsAFunction(ex, context, ps.Functions) {
				err = fmt.Errorf("calls no provider function")
			}
			if err != nil {
				problems = append(problems, ex.File+" ("+context+"): "+strings.Join(strings.Fields(err.Error()), " "))
				continue
			}
			for _, u := range ex.Calls {
				covered[fnKey(context, u.Package, u.Function)] = true
			}
		}
	}
	for _, k := range sortedKeys(ps.Functions) {
		// vela/op's own functions are the older way in; their pages point at the packages instead.
		if !covered[k] && ps.Functions[k].Package != opPackage {
			missing = append(missing, k)
		}
	}
	return missing, problems, skipped, nil
}

// callsAFunction is whether an example calls one of the functions in a context, rather than only naming its types.
func callsAFunction(ex Example, context string, fns map[string]Function) bool {
	for _, u := range ex.Calls {
		if fns[fnKey(context, u.Package, u.Function)].Name != "" {
			return true
		}
	}
	return false
}

// exampleContexts is where an example is checked: every context that imports the package it sits beside. The
// site's CUE actions page is for workflow steps.
func exampleContexts(ex Example, ps *providers) []string {
	if ex.Dir == "" {
		return []string{stepContext}
	}
	return ps.Contexts[ex.Dir]
}

// exampleFiles reads the curated examples beside each provider in kubevela's, workflow's and kubevela/pkg's working
// trees, keyed <repository>:<path from its root>.
func exampleFiles(trees map[string]string) (map[string][]byte, error) {
	out := map[string][]byte{}
	for _, g := range []struct{ repo, pattern string }{
		{"kubevela", "pkg/workflow/providers/*/examples/*.cue"},
		{"kubevela", "pkg/cue/cuex/providers/*/examples/*.cue"},
		{"workflow", "pkg/providers/*/examples/*.cue"},
		{"pkg", "cue/cuex/providers/*/examples/*.cue"},
	} {
		repoName, pattern, root := g.repo, g.pattern, trees[g.repo]
		files, err := filepath.Glob(filepath.Join(root, filepath.FromSlash(pattern)))
		if err != nil {
			return nil, err
		}
		for _, f := range files {
			b, err := os.ReadFile(f) // #nosec G304
			if err != nil {
				return nil, err
			}
			rel, err := filepath.Rel(root, f)
			if err != nil {
				return nil, err
			}
			out[repoName+":"+filepath.ToSlash(rel)] = b
		}
	}
	return out, nil
}

// examples reads every example, the site's CUE actions page (.md) and the curated .cue files, with a tag's wrappers.
func examples(files map[string][]byte, w wrappers) ([]Example, error) {
	var out []Example
	for _, f := range sortedKeys(files) {
		if strings.HasSuffix(f, ".md") {
			exs, err := actionsDocExamples(f, files[f], w)
			if err != nil {
				return nil, err
			}
			out = append(out, exs...)
			continue
		}
		ex, err := readExample(f, files[f], w)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", f, err)
		}
		out = append(out, ex)
	}
	return out, nil
}

// functionsHash identifies a tag's functions, types and wrappers, so a check against identical ones isn't run twice.
func functionsHash(ps *providers, w wrappers) string {
	h := sha256.New()
	for _, k := range sortedKeys(ps.Functions) {
		fmt.Fprintf(h, "%s=%s;", k, ps.Functions[k].Hash)
	}
	for _, k := range sortedKeys(ps.Types) {
		fmt.Fprintf(h, "type %s;", k)
	}
	for _, k := range sortedKeys(w) {
		for _, f := range sortedKeys(w[k]) {
			fmt.Fprintf(h, "%s.%s=%v;", k, f, w[k][f])
		}
	}
	return hex.EncodeToString(h.Sum(nil)[:8])
}

// rangeText shows a list of tags by its first and last, for reports.
func rangeText(tags []string) string {
	if len(tags) == 1 {
		return tags[0]
	}
	return fmt.Sprintf("%s ... %s (%d patches)", tags[0], tags[len(tags)-1], len(tags))
}

// definitionName is "<type>/<name>" for a definition file under dir; test files and anything else are skipped.
func definitionName(dir, file string) (string, bool) {
	rel := strings.TrimPrefix(file, dir+"/")
	if !strings.HasSuffix(rel, ".cue") || strings.HasSuffix(rel, "_test.cue") || strings.Count(rel, "/") != 1 {
		return "", false
	}
	return strings.TrimSuffix(rel, ".cue"), true
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
