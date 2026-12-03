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
	"fmt"
	"sort"
)

// AllLines is the key of an installer's line selection that names every
// line the selection does not name itself.
const AllLines = "*"

// SelectLines is the line selection an installer's onlyLines (an allow-list)
// or skipLines (a deny-list) asks for, nil when neither is set. Neither turns
// on a line the crate leaves out.
func SelectLines(onlyLines, skipLines []string) (map[string]bool, error) {
	if onlyLines != nil && skipLines != nil {
		return nil, fmt.Errorf("onlyLines and skipLines cannot be set together; list the lines to install, or the lines to leave out")
	}
	for field, lines := range map[string][]string{"onlyLines": onlyLines, "skipLines": skipLines} {
		for _, v := range lines {
			if !IsValidAPIVersion(v) {
				return nil, fmt.Errorf("%s names %q, which is not a line; it must match %s", field, v, APIVersionPattern())
			}
		}
	}
	switch {
	case onlyLines != nil:
		sel := map[string]bool{AllLines: false}
		for _, v := range onlyLines {
			sel[v] = true
		}
		return sel, nil
	case skipLines != nil:
		sel := map[string]bool{}
		for _, v := range skipLines {
			sel[v] = false
		}
		return sel, nil
	}
	return nil, nil
}

// SkippedLines are the lines sel turns off, sorted: the skipLines that ask
// for what a selection without "*" asks for.
func SkippedLines(sel map[string]bool) []string {
	var out []string
	for v, on := range sel {
		if !on && v != AllLines {
			out = append(out, v)
		}
	}
	sort.Strings(out)
	return out
}
