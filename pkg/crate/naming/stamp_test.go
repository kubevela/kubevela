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

package naming

import (
	"strings"
	"testing"
)

func stampFor(crate, apiVersion, name string) Stamp {
	return Stamp{
		Crate:           crate,
		APIVersion:      apiVersion,
		ObjectName:      DefinitionName(crate, apiVersion, name),
		FullName:        crate + "-" + apiVersion + "-" + name,
		LabelCrate:      crate,
		LabelAPIVersion: apiVersion,
		LabelName:       TruncateWithHash(name, MaxLabelValueLen),
	}
}

func TestCheckStamp(t *testing.T) {
	long := strings.Repeat("a", 300)
	cases := map[string]struct {
		stamp     Stamp
		wantShort string
		wantErr   string
	}{
		"a full stamp gives the short name":     {stamp: stampFor("s3", "v1", "bucket"), wantShort: "bucket"},
		"a hyphenated short name is kept whole": {stamp: stampFor("a", "v1", "b-v1-c"), wantShort: "b-v1-c"},
		"a long name is checked against its truncated forms": {
			stamp: stampFor("s3", "v1", long), wantShort: long,
		},
		"missing full-name annotation": {
			stamp:   func() Stamp { s := stampFor("s3", "v1", "bucket"); s.FullName = ""; return s }(),
			wantErr: "annotation definition.oam.dev/crate-full-name is missing",
		},
		"full name of another crate": {
			// a/v1/b-v1-c and a-v1-b/v1/c share the object name and the full name;
			// the crate label, stamped from the real spec.crate, tells them apart.
			stamp: func() Stamp {
				s := stampFor("a-v1-b", "v1", "c")
				s.Crate = "a"
				return s
			}(),
			wantErr: `label definition.oam.dev/crate is "a-v1-b", must be "a"`,
		},
		"object name that does not follow the full name": {
			stamp:   func() Stamp { s := stampFor("s3", "v1", "bucket"); s.ObjectName = "bucket"; return s }(),
			wantErr: `metadata.name "bucket" must be "s3-v1-bucket"`,
		},
		"crate label disagrees": {
			stamp:   func() Stamp { s := stampFor("s3", "v1", "bucket"); s.LabelCrate = "gcs"; return s }(),
			wantErr: `label definition.oam.dev/crate is "gcs", must be "s3"`,
		},
		"api version label missing": {
			stamp:   func() Stamp { s := stampFor("s3", "v1", "bucket"); s.LabelAPIVersion = ""; return s }(),
			wantErr: `label definition.oam.dev/crate-api-version is "", must be "v1"`,
		},
		"name label disagrees": {
			stamp:   func() Stamp { s := stampFor("s3", "v1", "bucket"); s.LabelName = "pail"; return s }(),
			wantErr: `label definition.oam.dev/name is "pail", must be "bucket"`,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			short, err := CheckStamp(tc.stamp)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("want error containing %q, got %v", tc.wantErr, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if short != tc.wantShort {
				t.Fatalf("short name: want %q, got %q", tc.wantShort, short)
			}
		})
	}
}

func TestDefinitionName(t *testing.T) {
	if got := DefinitionName("s3", "v1", "bucket"); got != "s3-v1-bucket" {
		t.Fatalf("got %q", got)
	}
	long := DefinitionName(strings.Repeat("m", 100), strings.Repeat("a", 100), strings.Repeat("n", 100))
	if len(long) > MaxObjectNameLen || long[len(long)-9] != '-' {
		t.Fatalf("a long name must be cut to %d with a hash suffix, got %q", MaxObjectNameLen, long)
	}
	if DefinitionName(strings.Repeat("x", 250), "v1", "alpha") == DefinitionName(strings.Repeat("x", 250), "v1", "beta") {
		t.Fatal("two long names sharing a prefix must stay distinct")
	}
}
