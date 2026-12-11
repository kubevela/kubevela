/*
 Copyright 2026. The KubeVela Authors.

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

package nesting

import (
	"fmt"
	"strings"
)

// CheckField refuses src, CUE that an object supplies in the named field (a path, a key or a
// condition), when it nests deeper than MaxDepth. Code that parses such a string calls it first,
// so that a string the admission check never saw cannot overflow the parser's stack.
func CheckField(field, src string) error {
	if err := Check(src, MaxDepth); err != nil {
		return fmt.Errorf("%s: %w", field, err)
	}
	return nil
}

// PathBound bounds the nesting and the chain Check can measure for a path joined from segments
// with dots, without joining it: every level needs a byte of recursive or a colon, every
// operation in a chain an operator byte, a period, a bracket or a quo, rem, div or mod. A caller
// that walks many paths sharing long prefixes checks only those whose bound passes the limit.
type PathBound struct {
	depth, chain int
	joined       bool
}

// Join returns the bound of the path extended by segment.
func (b PathBound) Join(segment string) PathBound {
	if b.joined {
		b.chain++ // the dot
	}
	b.joined = true
	for i := 0; i < len(segment); i++ {
		c := segment[i]
		if c == ':' || strings.IndexByte(recursive, c) >= 0 {
			b.depth++
		}
		if strings.IndexByte(chained, c) >= 0 {
			b.chain++
		}
	}
	for _, word := range [...]string{"quo", "rem", "div", "mod"} {
		b.chain += strings.Count(segment, word)
	}
	return b
}

// Within reports whether Check accepts any path within this bound.
func (b PathBound) Within(max int) bool {
	return b.depth <= max && b.chain <= max*chainFactor
}
