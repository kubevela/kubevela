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

package main

import (
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"golang.org/x/mod/semver"
	"sigs.k8s.io/yaml"
)

// Issue is a known issue, read from known-issues/<slug>/issue.yaml. What it's about is a definition as shipped, or
// a provider package. Its repro is repro.cue beside it if there is one, else the definition's own source at each
// patch, else the package's own files; workaround.cue, if there is one, is what to write instead on the affected
// patches.
type Issue struct {
	Slug        string `json:"-"`
	Title       string `json:"title"`
	Description string `json:"description,omitempty"`
	// Definition is <type>/<name>, as in vela-templates/definitions/internal.
	Definition string `json:"definition,omitempty"`
	// Package is "<context> vela/<name>", e.g. "step vela/terraform".
	Package string `json:"package,omitempty"`
	// Context is where repro.cue and workaround.cue are checked; the default is a workflow step.
	Context  string         `json:"context,omitempty"`
	Affected []VersionRange `json:"affected"`
	// Fixed lists the first fixed patch in each line that has one; none means still open.
	Fixed []string `json:"fixed,omitempty"`
	PRs   []int    `json:"prs,omitempty"`
	// Unverified marks a draft no one has written a repro for yet.
	Unverified bool `json:"unverified,omitempty"`

	Repro      []byte `json:"-"`
	Workaround []byte `json:"-"`
}

// readIssues reads every known-issues/<slug>/ folder.
func readIssues(dir string) ([]Issue, error) {
	if dir == "" {
		return nil, nil
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Issue
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, e.Name(), "issue.yaml")) // #nosec G304
		if err != nil {
			return nil, err
		}
		var is Issue
		if err := yaml.UnmarshalStrict(b, &is); err != nil {
			return nil, fmt.Errorf("%s: %w", e.Name(), err)
		}
		is.Slug = e.Name()
		for name, dst := range map[string]*[]byte{"repro.cue": &is.Repro, "workaround.cue": &is.Workaround} {
			b, err := os.ReadFile(filepath.Join(dir, e.Name(), name)) // #nosec G304
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return nil, err
			}
			*dst = b
		}
		if is.Context == "" {
			is.Context = stepContext
		}
		if err := is.validate(); err != nil {
			return nil, fmt.Errorf("%s: %w", e.Name(), err)
		}
		out = append(out, is)
	}
	return out, nil
}

func (is Issue) validate() error {
	switch {
	case is.Title == "":
		return fmt.Errorf("no title")
	case (is.Definition == "") == (is.Package == ""):
		return fmt.Errorf("name one of definition or package")
	case len(is.Affected) == 0:
		return fmt.Errorf("no affected range")
	case is.Package != "" && len(is.Repro) == 0 && is.Workaround != nil:
		return fmt.Errorf("a workaround needs a repro.cue to stand in for")
	}
	for _, r := range is.Affected {
		if !semver.IsValid(r.From) || !semver.IsValid(r.To) || semver.Compare(r.From, r.To) > 0 {
			return fmt.Errorf("affected %s..%s isn't a range of versions", r.From, r.To)
		}
	}
	for _, f := range is.Fixed {
		if !semver.IsValid(f) {
			return fmt.Errorf("fixed %s isn't a version", f)
		}
	}
	return nil
}

// expect says what the repro should do at a tag: fail inside an affected range, pass at or after the first fix
// outside every affected range, and anything elsewhere (before the issue, or where it's still open).
func (is Issue) expect(tag string) (affected, fixed bool) {
	for _, r := range is.Affected {
		if semver.Compare(tag, r.From) >= 0 && semver.Compare(tag, r.To) <= 0 {
			return true, false
		}
	}
	for _, f := range is.Fixed {
		if semver.Compare(tag, f) >= 0 {
			return false, true
		}
	}
	return false, false
}

// tagIndex reads each tag's providers and vela/op wrappers once.
type tagIndex struct {
	kv, wf, pk repo
	ps         map[string]*providers
	w          map[string]wrappers
}

func (x *tagIndex) at(tag string) (*providers, wrappers, error) {
	if x.ps == nil {
		x.ps, x.w = map[string]*providers{}, map[string]wrappers{}
	}
	if x.ps[tag] == nil {
		ps, err := providerFunctions(x.kv, x.wf, x.pk, tag)
		if err != nil {
			return nil, nil, err
		}
		w, err := opIndex(x.kv, x.wf, tag)
		if err != nil {
			return nil, nil, err
		}
		x.ps[tag], x.w[tag] = ps, w
	}
	return x.ps[tag], x.w[tag], nil
}

// outcome is a repro's run at one tag: Present is false where there was nothing to run (the definition or package
// isn't in that patch); Shown is the issue showing.
type outcome struct {
	Present bool
	Shown   error
}

// reproduces runs src (a repro or workaround) at a tag, or, with none, the definition's own source or the
// package's own files.
func (is Issue) reproduces(x *tagIndex, defsDir, tag string, src []byte) (outcome, error) {
	ps, w, err := x.at(tag)
	if err != nil {
		return outcome{}, err
	}
	if is.Definition != "" {
		def, err := x.kv.show(tag, path.Join(defsDir, is.Definition+".cue"))
		if err != nil {
			return outcome{}, nil //nolint:nilerr // the definition isn't in this patch
		}
		// A repro is checked where the issue says; the definition's own source where its type renders.
		if src == nil {
			return outcome{true, exampleFits(def, contextOf(is.Definition), w, ps.Functions, ps.Types)}, nil
		}
		return outcome{true, exampleFits(src, is.Context, w, ps.Functions, ps.Types)}, nil
	}
	refs, undeclared := ps.Undeclared[is.Package]
	present := undeclared
	for k := range ps.Functions {
		if strings.HasPrefix(k, is.Package+".") {
			present = true
			break
		}
	}
	switch {
	case !present:
		return outcome{}, nil
	case src != nil:
		return outcome{true, exampleFits(src, is.Context, w, ps.Functions, ps.Types)}, nil
	case undeclared:
		return outcome{true, fmt.Errorf("%s refers to %s, which it doesn't declare", is.Package, strings.Join(refs, ", "))}, nil
	}
	return outcome{Present: true}, nil
}

// verifyIssues checks each verified issue's claim at every tag: the repro fails on each affected patch and passes
// from the fix on, and a workaround passes on each affected patch. It returns one line per claim that doesn't hold.
func verifyIssues(x *tagIndex, defsDir string, tags []string, issues []Issue) ([]string, error) {
	var out []string
	for _, is := range issues {
		if is.Unverified {
			continue
		}
		var notShown, notFixed, workaround []string
		for _, t := range tags {
			affected, fixed := is.expect(t)
			if !affected && !fixed {
				continue
			}
			o, err := is.reproduces(x, defsDir, t, is.Repro)
			if err != nil {
				return nil, err
			}
			got := o.Shown
			if !o.Present {
				if affected {
					notShown = append(notShown, t+" (not in this patch)")
				}
				continue
			}
			if affected && got == nil {
				notShown = append(notShown, t)
			}
			if fixed && got != nil {
				notFixed = append(notFixed, t+": "+got.Error())
			}
			if affected && is.Workaround != nil {
				wo, err := is.reproduces(x, defsDir, t, is.Workaround)
				if err != nil {
					return nil, err
				}
				if wo.Shown != nil {
					workaround = append(workaround, t+": "+wo.Shown.Error())
				}
			}
		}
		for _, c := range []struct {
			what string
			tags []string
		}{
			{"doesn't show on", notShown},
			{"still shows after the fix on", notFixed},
			{"workaround fails on", workaround},
		} {
			if len(c.tags) > 0 {
				out = append(out, fmt.Sprintf("%s: %s %s", is.Slug, c.what, strings.Join(c.tags, "; ")))
			}
		}
	}
	return out, nil
}

// draftFolders writes each drafted issue no folder covers yet as known-issues/<slug>/issue.yaml, marked unverified,
// and returns how many it wrote.
func draftFolders(dir string, drafts []KnownIssue, existing []Issue) (int, error) {
	covered := map[string]bool{}
	for _, is := range existing {
		for _, f := range is.Fixed {
			covered[is.Definition+"@"+f] = true
		}
	}
	sort.Slice(drafts, func(i, j int) bool {
		return drafts[i].Definition+drafts[i].FixedIn < drafts[j].Definition+drafts[j].FixedIn
	})
	n := 0
	for _, d := range drafts {
		if covered[d.Definition+"@"+d.FixedIn] {
			continue
		}
		slug := strings.ReplaceAll(d.Definition, "/", "-") + "-" + strings.ReplaceAll(strings.TrimPrefix(d.FixedIn, "v"), ".", "-")
		is := Issue{
			Title:       d.Draft,
			Definition:  d.Definition,
			Affected:    []VersionRange{d.Affected},
			Fixed:       []string{d.FixedIn},
			PRs:         d.PRs,
			Unverified:  true,
			Description: "Drafted from the fixing commit: describe what went wrong, and add a repro.cue or confirm the definition's own source shows it.",
		}
		b, err := yaml.Marshal(is)
		if err != nil {
			return n, err
		}
		if err := os.MkdirAll(filepath.Join(dir, slug), 0o750); err != nil {
			return n, err
		}
		if err := os.WriteFile(filepath.Join(dir, slug, "issue.yaml"), b, 0o600); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}
