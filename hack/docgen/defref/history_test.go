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
	"reflect"
	"testing"
)

func TestLines(t *testing.T) {
	got := lines([]string{"v1.10.1", "v1.9.0", "v1.10.0", "v1.10.10", "v1.10.2", "v1.12.0-alpha.1", "v1.8.3", "v1.9.1", "latest"}, "v1.9")
	want := []Line{
		{Minor: "v1.9", Tags: []string{"v1.9.0", "v1.9.1"}},
		{Minor: "v1.10", Tags: []string{"v1.10.0", "v1.10.1", "v1.10.2", "v1.10.10"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("lines:\n got %v\nwant %v", got, want)
	}
}

func TestRanges(t *testing.T) {
	tags := []string{"v1.10.0", "v1.10.1", "v1.10.2", "v1.10.3", "v1.10.4"}
	cases := map[string]struct {
		hashes map[string]string
		want   []Range
	}{
		"unchanged across the line is one range": {
			hashes: map[string]string{"v1.10.0": "a", "v1.10.1": "a", "v1.10.2": "a", "v1.10.3": "a", "v1.10.4": "a"},
			want:   []Range{{From: "v1.10.0", To: "v1.10.4", Hash: "a"}},
		},
		"a change cuts a range": {
			hashes: map[string]string{"v1.10.0": "a", "v1.10.1": "a", "v1.10.2": "a", "v1.10.3": "b", "v1.10.4": "b"},
			want:   []Range{{From: "v1.10.0", To: "v1.10.2", Hash: "a"}, {From: "v1.10.3", To: "v1.10.4", Hash: "b"}},
		},
		"a revert is a range of its own, not merged with the earlier one": {
			hashes: map[string]string{"v1.10.0": "a", "v1.10.1": "b", "v1.10.2": "a", "v1.10.3": "a", "v1.10.4": "a"},
			want: []Range{
				{From: "v1.10.0", To: "v1.10.0", Hash: "a"},
				{From: "v1.10.1", To: "v1.10.1", Hash: "b"},
				{From: "v1.10.2", To: "v1.10.4", Hash: "a"},
			},
		},
		"added in a patch starts there": {
			hashes: map[string]string{"v1.10.3": "a", "v1.10.4": "a"},
			want:   []Range{{From: "v1.10.3", To: "v1.10.4", Hash: "a"}},
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			if got := ranges(tags, c.hashes); !reflect.DeepEqual(got, c.want) {
				t.Fatalf("ranges:\n got %v\nwant %v", got, c.want)
			}
		})
	}
}

func TestDraftIssues(t *testing.T) {
	rs := []Range{{From: "v1.10.0", To: "v1.10.2", Hash: "a"}, {From: "v1.10.3", To: "v1.10.10", Hash: "b"}}
	log := func(from, to string) []Commit {
		if from != "v1.10.2" || to != "v1.10.3" {
			t.Fatalf("log asked for %s..%s", from, to)
		}
		return []Commit{
			{SHA: "abc", Subject: "Fix(CUE): remove duplicate tcpSocket in startup-probe (#6528)"},
			{SHA: "def", Subject: "Feat: add a parameter (#6600)"},
		}
	}
	got := draftIssues("trait/startup-probe", rs, log)
	want := []KnownIssue{{
		Definition: "trait/startup-probe",
		Affected:   VersionRange{From: "v1.10.0", To: "v1.10.2"},
		FixedIn:    "v1.10.3",
		PRs:        []int{6528},
		Draft:      "Fix(CUE): remove duplicate tcpSocket in startup-probe (#6528)",
	}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("draftIssues:\n got %+v\nwant %+v", got, want)
	}
}

func TestDraftIssuesSkipsChangesWithoutAFix(t *testing.T) {
	rs := []Range{{From: "v1.9.0", To: "v1.9.4", Hash: "a"}, {From: "v1.9.5", To: "v1.9.5", Hash: "b"}}
	got := draftIssues("workflowstep/apply-component", rs, func(string, string) []Commit {
		return []Commit{{SHA: "x", Subject: "Feat: apply-component supports namespace (#6228)"}}
	})
	if len(got) != 0 {
		t.Fatalf("a feature is not a known issue, got %+v", got)
	}
}
