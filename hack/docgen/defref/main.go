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
	"path"
	"path/filepath"
	"sort"
	"strings"

	"sigs.k8s.io/yaml"
)

func main() {
	dir := flag.String("repo", ".", "the git repository to read tags from")
	defs := flag.String("definitions", "vela-templates/definitions/internal", "the definitions directory in that repository, as <type>/<name>.cue")
	oldest := flag.String("oldest", "v1.9", "the oldest minor line to cover")
	draft := flag.String("draft-issues", "", "write known issues drafted from fix commits to this file")
	workflowDir := flag.String("workflow-repo", "../workflow", "a kubevela/workflow checkout, for the vela/op it pins")
	kvExamples := flag.String("examples-kubevela", "", "a kubevela working tree to read provider examples from (default: -repo)")
	wfExamples := flag.String("examples-workflow", "", "a kubevela/workflow working tree to read provider examples from (default: -workflow-repo)")
	actionsDoc := flag.String("actions-doc", "../kubevela.github.io/versioned_docs/version-v1.9/platform-engineers/workflow/cue-actions.md",
		"the site's CUE actions page, whose vela/op examples are checked against the patches before 1.10")
	check := flag.Bool("check-examples", false, "only check the curated examples against the two example working trees' HEADs, "+
		"list the functions without one, then exit")
	flag.Parse()
	if *kvExamples == "" {
		*kvExamples = *dir
	}
	if *wfExamples == "" {
		*wfExamples = *workflowDir
	}
	files, err := exampleFiles(*kvExamples, *wfExamples)
	if err != nil {
		fmt.Fprintln(os.Stderr, "defref:", err)
		os.Exit(1)
	}
	if *check {
		missing, problems, err := checkExamples(repo{dir: *kvExamples}, repo{dir: *wfExamples, pin: "HEAD"}, files)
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
		fmt.Printf("defref -check-examples: %d examples, %d problems, %d functions without one\n", len(files), len(problems), len(missing))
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
	if err := run(repo{dir: *dir}, repo{dir: *workflowDir}, *defs, *oldest, *draft, files); err != nil {
		fmt.Fprintln(os.Stderr, "defref:", err)
		os.Exit(1)
	}
}

func run(r, wf repo, defsDir, oldest, draftFile string, exampleSrc map[string][]byte) error {
	tags, err := r.tags()
	if err != nil {
		return err
	}
	var drafts []KnownIssue
	for _, l := range lines(tags, oldest) {
		hashes := map[string]map[string]string{} // definition -> tag -> hash
		for _, t := range l.Tags {
			files, err := r.files(t, defsDir)
			if err != nil {
				return err
			}
			for _, f := range files {
				name, ok := definitionName(defsDir, f)
				if !ok {
					continue
				}
				src, err := r.show(t, f)
				if err != nil {
					return err
				}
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
			latest := rs[len(rs)-1].From
			if ops[latest] == nil {
				if ops[latest], err = opIndex(r, wf, latest); err != nil {
					return fmt.Errorf("vela/op at %s: %w", latest, err)
				}
			}
			src, err := r.show(latest, path.Join(defsDir, name+".cue"))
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
				sites[k] = append(sites[k], v...)
			}
			for _, u := range us {
				usedBy[u.Package+"."+u.Function] = append(usedBy[u.Package+"."+u.Function], name)
				packages[u.Package]++
				if u.Package == opPackage {
					unresolved[u.Function] = true
				}
			}
			file := path.Join(defsDir, name+".cue")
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
		if err := providerLine(r, wf, l, usedBy, sites, exampleSrc); err != nil {
			return err
		}
	}
	if draftFile != "" {
		out, err := yaml.Marshal(drafts)
		if err != nil {
			return err
		}
		if err := os.WriteFile(draftFile, out, 0o600); err != nil {
			return err
		}
		fmt.Printf("%d known issues drafted to %s\n", len(drafts), draftFile)
	}
	return nil
}

// providerLine reads the provider functions each tag of a line ships, cuts them into ranges, and reports the
// functions definitions call that no provider declares.
func providerLine(r, wf repo, l Line, usedBy map[string][]string, sites map[string][]CallSite, exampleSrc map[string][]byte) error {
	hashes := map[string]map[string]string{} // function -> tag -> hash
	latest := map[string]Function{}
	shownAt := map[string]map[string][]string{} // function -> tag -> example files shown
	failing := map[string][]string{}            // example file -> tags it fails at, where its function exists
	cache := map[string]error{}
	reason := map[string]string{} // example file -> why it first failed
	for _, t := range l.Tags {
		ps, err := providerFunctions(r, wf, t)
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
			if strings.Contains(ex.File, ".md#") && !ps.Flat {
				continue
			}
			var present []string
			for _, u := range ex.Calls {
				if _, ok := ps.Functions[u.Package+"."+u.Function]; ok {
					present = append(present, u.Package+"."+u.Function)
				}
			}
			if len(present) == 0 {
				continue
			}
			key := ex.File + "@" + sourcesHash(ps, w)
			cerr, seen := cache[key]
			if !seen {
				src := []byte(ex.Source)
				if cerr = compileExample(src, ps.Sources); cerr == nil {
					cerr = exampleFits(src, w, ps.Functions)
				}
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
		for k, f := range ps.Functions {
			if hashes[k] == nil {
				hashes[k] = map[string]string{}
			}
			hashes[k][t] = f.Hash
			latest[k] = f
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
	return nil
}

// checkExamples checks every curated example against the providers at kv's and wf's HEAD: each must compile, fit
// and call something. It returns the functions with no example and one line per problem.
func checkExamples(kv, wf repo, files map[string][]byte) (missing, problems []string, err error) {
	ps, err := providerFunctions(kv, wf, "HEAD")
	if err != nil {
		return nil, nil, err
	}
	w, err := opIndex(kv, wf, "HEAD")
	if err != nil {
		return nil, nil, err
	}
	exs, err := examples(files, w)
	if err != nil {
		return nil, nil, err
	}
	covered := map[string]bool{}
	for _, ex := range exs {
		src := []byte(ex.Source)
		err := compileExample(src, ps.Sources)
		if err == nil {
			err = exampleFits(src, w, ps.Functions)
		}
		if err == nil && len(ex.Calls) == 0 {
			err = fmt.Errorf("calls no provider function")
		}
		if err != nil {
			problems = append(problems, ex.File+": "+strings.Join(strings.Fields(err.Error()), " "))
			continue
		}
		for _, u := range ex.Calls {
			covered[u.Package+"."+u.Function] = true
		}
	}
	for _, k := range sortedKeys(ps.Functions) {
		// vela/op's own functions are the older way in; their pages point at the packages instead.
		if !covered[k] && ps.Functions[k].Package != opPackage {
			missing = append(missing, k)
		}
	}
	return missing, problems, nil
}

// exampleFiles reads the curated examples beside each provider in a kubevela and a workflow working tree.
func exampleFiles(kvDir, wfDir string) (map[string][]byte, error) {
	out := map[string][]byte{}
	for _, pattern := range []string{
		filepath.Join(kvDir, "pkg", "workflow", "providers", "*", "examples", "*.cue"),
		filepath.Join(kvDir, "pkg", "cue", "cuex", "providers", "*", "examples", "*.cue"),
		filepath.Join(wfDir, "pkg", "providers", "*", "examples", "*.cue"),
	} {
		files, err := filepath.Glob(pattern)
		if err != nil {
			return nil, err
		}
		for _, f := range files {
			b, err := os.ReadFile(f) // #nosec G304
			if err != nil {
				return nil, err
			}
			out[f] = b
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

// sourcesHash identifies a tag's providers and wrappers, so a check against identical ones isn't run twice.
func sourcesHash(ps *providers, w wrappers) string {
	h := sha256.New()
	for _, k := range sortedKeys(ps.Sources) {
		h.Write([]byte(k))
		for _, b := range ps.Sources[k] {
			h.Write(b)
		}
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
