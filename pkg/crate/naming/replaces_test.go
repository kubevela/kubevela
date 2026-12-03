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
	"reflect"
	"regexp"
	"strings"
	"testing"
)

var testLabelName = regexp.MustCompile(`^([A-Za-z0-9][-A-Za-z0-9_.]*)?[A-Za-z0-9]$`)

func TestReplacesLabel(t *testing.T) {
	long := strings.Repeat("a", 64)
	cases := map[string]struct {
		old       string
		want      string
		wantHash  bool
		wantStart string
	}{
		"a bare name that is a label name is the key": {old: "kserve-inference", want: LabelReplacesPrefix + "kserve-inference"},
		"63 characters is still the name":             {old: strings.Repeat("a", 63), want: LabelReplacesPrefix + strings.Repeat("a", 63)},
		"a long bare name is hashed":                  {old: long, wantHash: true, wantStart: LabelReplacesPrefix + strings.Repeat("a", 54) + "-"},
		"a crate reference is hashed":                 {old: "kit/v1/web", wantHash: true, wantStart: LabelReplacesPrefix + "kit.v1.web-"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := ReplacesLabel(tc.old)
			if tc.want != "" && got != tc.want {
				t.Fatalf("ReplacesLabel(%q) = %q, want %q", tc.old, got, tc.want)
			}
			if tc.wantHash && !strings.HasPrefix(got, tc.wantStart) {
				t.Fatalf("ReplacesLabel(%q) = %q, want a key starting %q", tc.old, got, tc.wantStart)
			}
			key := strings.TrimPrefix(got, LabelReplacesPrefix)
			if len(key) > MaxLabelValueLen || !testLabelName.MatchString(key) {
				t.Fatalf("ReplacesLabel(%q) = %q is not a valid label name", tc.old, got)
			}
			if again := ReplacesLabel(tc.old); again != got {
				t.Fatalf("ReplacesLabel(%q) is not deterministic: %q then %q", tc.old, got, again)
			}
		})
	}
	if ReplacesLabel("kit/v1/web") == ReplacesLabel("kit/v1/web2") {
		t.Fatal("two references share a key")
	}
}

func TestCheckReplacedName(t *testing.T) {
	cases := map[string]string{
		"kserve-inference":                  "",
		"kit/v1/web":                        "",
		"kit/v2beta1/web":                   "",
		"webservice@v2":                     `"webservice@v2" is pinned to a revision`,
		"kit/v1/web@v3":                     `"kit/v1/web@v3" is pinned to a revision`,
		"":                                  "an empty name",
		"v1/web":                            `"v1/web" has two segments`,
		"kit/latest/web":                    `"kit/latest/web" is not a definition name or <crate>/<line>/<name>`,
		"Web":                               `"Web" is not a definition name or <crate>/<line>/<name>`,
		"a/b/c/d":                           `"a/b/c/d" is not a definition name or <crate>/<line>/<name>`,
		"has,comma":                         `"has,comma" is not a definition name or <crate>/<line>/<name>`,
		strings.Repeat("a", 254):            "is not a definition name",
		"kit/v1/" + strings.Repeat("a", 63): "",
		"kit/v1/" + strings.Repeat("a", 64): "is not a definition name",
		strings.Repeat("k", 64) + "/v1/web": "is not a definition name",
	}
	for old, want := range cases {
		t.Run(old, func(t *testing.T) {
			err := CheckReplacedName(old)
			if want == "" {
				if err != nil {
					t.Fatalf("CheckReplacedName(%q) = %v, want nil", old, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("CheckReplacedName(%q) = %v, want an error containing %q", old, err, want)
			}
		})
	}
}

func TestReplacesStamp(t *testing.T) {
	labels, anno, err := ReplacesStamp([]string{"kserve-inference", "kit/v1/web"})
	if err != nil {
		t.Fatal(err)
	}
	if anno != "kit/v1/web,kserve-inference" {
		t.Fatalf("annotation = %q, want the names sorted and comma-separated", anno)
	}
	want := map[string]string{ReplacesLabel("kserve-inference"): "true", ReplacesLabel("kit/v1/web"): "true"}
	if !reflect.DeepEqual(labels, want) {
		t.Fatalf("labels = %v, want %v", labels, want)
	}

	if _, _, err := ReplacesStamp([]string{"a", "a"}); err == nil || !strings.Contains(err.Error(), `"a" is listed twice`) {
		t.Fatalf("a duplicate: %v", err)
	}
	if _, _, err := ReplacesStamp([]string{"web@v2"}); err == nil || !strings.Contains(err.Error(), "pinned") {
		t.Fatalf("a pinned name: %v", err)
	}
	labels, anno, err = ReplacesStamp(nil)
	if err != nil || labels != nil || anno != "" {
		t.Fatalf("nothing replaced: %v %q %v", labels, anno, err)
	}
}

func TestReplacesOf(t *testing.T) {
	stamped := func(olds ...string) (map[string]string, map[string]string) {
		l, a, err := ReplacesStamp(olds)
		if err != nil {
			t.Fatal(err)
		}
		return l, map[string]string{AnnoReplacesKey: a}
	}
	t.Run("a consistent stamp gives the names", func(t *testing.T) {
		l, a := stamped("kserve-inference", "kit/v1/web")
		l["other"] = "x"
		got, err := ReplacesOf(l, a)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, []string{"kit/v1/web", "kserve-inference"}) {
			t.Fatalf("got %v", got)
		}
	})
	t.Run("nothing replaced", func(t *testing.T) {
		got, err := ReplacesOf(map[string]string{"a": "b"}, nil)
		if err != nil || got != nil {
			t.Fatalf("got %v, %v", got, err)
		}
	})
	cases := map[string]struct {
		mutate func(l, a map[string]string)
		want   string
	}{
		"a label with no annotation entry": {
			mutate: func(l, _ map[string]string) { l[ReplacesLabel("extra")] = "true" },
			want:   "label " + LabelReplacesPrefix + "extra matches no name in annotation " + AnnoReplacesKey,
		},
		"an annotation entry with no label": {
			mutate: func(l, _ map[string]string) { delete(l, ReplacesLabel("kit/v1/web")) },
			want:   `annotation ` + AnnoReplacesKey + ` names "kit/v1/web" but label ` + ReplacesLabel("kit/v1/web") + ` is missing`,
		},
		"a label not set to true": {
			mutate: func(l, _ map[string]string) { l[ReplacesLabel("kserve-inference")] = "yes" },
			want:   `label ` + LabelReplacesPrefix + `kserve-inference is "yes", must be "true"`,
		},
		"labels with no annotation": {
			mutate: func(_, a map[string]string) { delete(a, AnnoReplacesKey) },
			want:   "annotation " + AnnoReplacesKey + " is missing",
		},
		"an invalid name in the annotation": {
			mutate: func(_, a map[string]string) { a[AnnoReplacesKey] = "kit/v1/web,kserve-inference,web@v1" },
			want:   `"web@v1" is pinned to a revision`,
		},
		"a name listed twice": {
			mutate: func(_, a map[string]string) { a[AnnoReplacesKey] = "kit/v1/web,kserve-inference,kserve-inference" },
			want:   `"kserve-inference" is listed twice`,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			l, a := stamped("kserve-inference", "kit/v1/web")
			tc.mutate(l, a)
			_, err := ReplacesOf(l, a)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("ReplacesOf = %v, want an error containing %q", err, tc.want)
			}
		})
	}
}

func TestIsReplacesKey(t *testing.T) {
	for key, want := range map[string]bool{
		AnnoReplacesKey:                    true,
		LabelReplacesPrefix + "x":          true,
		"definition.oam.dev/name":          false,
		"custom.definition.oam.dev/x":      false,
		"replaces.definition.oam.dev.evil": false,
	} {
		if got := IsReplacesKey(key); got != want {
			t.Errorf("IsReplacesKey(%q) = %v, want %v", key, got, want)
		}
	}
}
