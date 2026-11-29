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
	"regexp"
	"sort"
	"strconv"

	"golang.org/x/mod/semver"
)

// Line is one minor release and its patch tags, oldest first.
type Line struct {
	Minor string
	Tags  []string
}

// Range is a run of consecutive patches in which a definition's source is the same.
type Range struct {
	From string `json:"from"`
	To   string `json:"to"`
	Hash string `json:"hash"`
}

// VersionRange is the patches a known issue affects, both ends included.
type VersionRange struct {
	From string `json:"from" yaml:"from"`
	To   string `json:"to" yaml:"to"`
}

// KnownIssue is a problem in a definition as it shipped, and the release that fixed it.
type KnownIssue struct {
	Definition  string       `json:"definition" yaml:"definition"`
	Affected    VersionRange `json:"affected" yaml:"affected"`
	FixedIn     string       `json:"fixedIn,omitempty" yaml:"fixedIn,omitempty"`
	Description string       `json:"description,omitempty" yaml:"description,omitempty"`
	PRs         []int        `json:"prs,omitempty" yaml:"prs,omitempty"`
	// Draft is the fixing commit's subject, for a person to rewrite as the description.
	Draft string `json:"-" yaml:"draft,omitempty"`
}

// Commit is one commit between two tags.
type Commit struct {
	SHA     string
	Subject string
}

// lines groups the stable release tags (no pre-releases) from the oldest minor on into lines.
func lines(tags []string, oldest string) []Line {
	byMinor := map[string][]string{}
	for _, t := range tags {
		if !semver.IsValid(t) || semver.Prerelease(t) != "" || semver.Compare(semver.MajorMinor(t), oldest) < 0 {
			continue
		}
		m := semver.MajorMinor(t)
		byMinor[m] = append(byMinor[m], t)
	}
	var out []Line
	for m, ts := range byMinor {
		sort.Slice(ts, func(i, j int) bool { return semver.Compare(ts[i], ts[j]) < 0 })
		out = append(out, Line{Minor: m, Tags: ts})
	}
	sort.Slice(out, func(i, j int) bool { return semver.Compare(out[i].Minor, out[j].Minor) < 0 })
	return out
}

// ranges cuts a line's tags into runs where the definition's hash is the same. A tag the definition is missing from
// ends a run; a hash that comes back after a change starts a new run rather than rejoining the old one.
func ranges(tags []string, hashes map[string]string) []Range {
	var out []Range
	for _, t := range tags {
		h, ok := hashes[t]
		switch {
		case !ok:
			continue
		case len(out) > 0 && out[len(out)-1].Hash == h && out[len(out)-1].To == previous(tags, t):
			out[len(out)-1].To = t
		default:
			out = append(out, Range{From: t, To: t, Hash: h})
		}
	}
	return out
}

// previous is the tag before t in the line, or "" for the first.
func previous(tags []string, t string) string {
	for i, x := range tags {
		if x == t && i > 0 {
			return tags[i-1]
		}
	}
	return ""
}

var (
	fixSubject = regexp.MustCompile(`(?i)\b(fix|fixes|fixed|bug|broken|wrong|correct)`)
	prNumber   = regexp.MustCompile(`\(#(\d+)\)`)
)

// draftIssues proposes a known issue for each change between ranges that a fix commit made: the earlier range is
// affected, the later one's first patch fixed it. A change made only by features is not an issue.
func draftIssues(def string, rs []Range, log func(from, to string) []Commit) []KnownIssue {
	var out []KnownIssue
	for i := 1; i < len(rs); i++ {
		var fixes []Commit
		for _, c := range log(rs[i-1].To, rs[i].From) {
			if fixSubject.MatchString(c.Subject) {
				fixes = append(fixes, c)
			}
		}
		if len(fixes) == 0 {
			continue
		}
		issue := KnownIssue{Definition: def, Affected: VersionRange{From: rs[i-1].From, To: rs[i-1].To}, FixedIn: rs[i].From}
		for j, c := range fixes {
			if m := prNumber.FindStringSubmatch(c.Subject); m != nil {
				n, _ := strconv.Atoi(m[1])
				issue.PRs = append(issue.PRs, n)
			}
			if j > 0 {
				issue.Draft += "; "
			}
			issue.Draft += c.Subject
		}
		out = append(out, issue)
	}
	return out
}
