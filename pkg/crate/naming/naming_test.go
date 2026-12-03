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

import "testing"

func TestDefinitionNameOf(t *testing.T) {
	for ref, want := range map[string]string{
		"kit/v1/note":      "kit-v1-note",
		"kit/v2beta1/note": "kit-v2beta1-note",
		"note":             "note",
		"note@v2":          "note@v2",
		"kit/latest/note":  "kit/latest/note",
		"v1/note":          "v1/note",
		"a/v1/b/c":         "a/v1/b/c",
		"/v1/note":         "/v1/note",
		"kit/v1/":          "kit/v1/",
	} {
		if got := DefinitionNameOf(ref); got != want {
			t.Errorf("DefinitionNameOf(%q) = %q, want %q", ref, got, want)
		}
	}
}
