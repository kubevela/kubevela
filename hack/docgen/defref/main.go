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
	flag.Parse()
	if err := run(repo{dir: *dir}, repo{dir: *workflowDir}, *defs, *oldest, *draft); err != nil {
		fmt.Fprintln(os.Stderr, "defref:", err)
		os.Exit(1)
	}
}

func run(r, wf repo, defsDir, oldest, draftFile string) error {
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
		if err := providerLine(r, wf, l, usedBy); err != nil {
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
func providerLine(r, wf repo, l Line, usedBy map[string][]string) error {
	hashes := map[string]map[string]string{} // function -> tag -> hash
	latest := map[string]Function{}
	for _, t := range l.Tags {
		fns, err := providerFunctions(r, wf, t)
		if err != nil {
			return fmt.Errorf("providers at %s: %w", t, err)
		}
		for k, f := range fns {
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
	fmt.Printf("%s providers: %d packages, %d functions, %d changed within the line, %d used by a definition; called but not found: %v\n",
		l.Minor, len(packages), len(hashes), changed, used, missing)
	return nil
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
